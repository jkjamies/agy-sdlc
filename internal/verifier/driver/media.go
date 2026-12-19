package driver

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	defaultRecordingFile    = "recording.mp4"
	androidRemoteVideoBase  = "/sdcard/agy-verify-recording"
	androidMaxSegmentSec    = 180
	maxAndroidVideoSegments = 6
	maxMaestroYAMLBytes     = 1 << 20
	recordingStopGrace      = 5 * time.Second
)

type iosRecording struct {
	proc RunningProc
}

func (r *iosRecording) Stop(ctx context.Context) error {
	if r.proc == nil {
		return nil
	}
	_ = r.proc.Signal(os.Interrupt)
	done := make(chan error, 1)
	go func() { done <- r.proc.Wait() }()
	select {
	case <-done:
	case <-time.After(recordingStopGrace):
		_ = r.proc.Kill()
		<-done
	case <-ctx.Done():
		_ = r.proc.Kill()
		<-done
	}
	return nil
}

type androidRecording struct {
	cfg          SessionConfig
	dev          DeviceInfo
	startMu      sync.Mutex // serializes Android segment rollover against Stop
	mu           sync.Mutex
	proc         RunningProc
	localPath    string
	remotePaths  []string
	stopping     bool
	monitorDone  chan struct{}
	cancelSegCtx context.CancelFunc
}

// StartRecording starts a harness-owned MP4 screen recording of the target
// platform writing to <verifyDir>/recording.mp4. Platforms without a visual
// recorder return ErrUnsupported.
func (s *Session) StartRecording(ctx context.Context, verifyDir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("session is closed")
	}
	if s.recording != nil {
		return errors.New("recording already active")
	}
	plat := s.platformOrNil()
	if plat == nil {
		return ErrUnsupported
	}
	if err := os.MkdirAll(verifyDir, layout.DirMode); err != nil {
		return fmt.Errorf("prepare recording dir: %w", err)
	}
	localPath := filepath.Join(verifyDir, defaultRecordingFile)
	_ = os.Remove(localPath)

	rec, err := plat.StartRecording(ctx, s.cfg, s.device, verifyDir, localPath)
	if err != nil {
		return err
	}
	s.recording = rec
	s.harnessRecorded = true
	return nil
}

func (s *Session) hasHarnessRecording() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.harnessRecorded || s.recording != nil
}

func (iosPlatform) StartRecording(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, localPath string) (Recording, error) {
	argv := []string{"xcrun", "simctl", "io", dev.ID, "recordVideo", "--codec=h264", "--force", localPath}
	proc, err := cfg.Start(ctx, verifyDir, nil, argv)
	if err != nil {
		return nil, fmt.Errorf("start %s screen recording: %w", dev.Platform, err)
	}
	return &iosRecording{proc: proc}, nil
}

func (androidPlatform) StartRecording(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, localPath string) (Recording, error) {
	segCtx, cancelSeg := context.WithCancel(ctx)
	firstRemote := androidSegmentRemotePath(1)
	proc, err := startAndroidSegment(segCtx, cfg, dev, verifyDir, firstRemote)
	if err != nil {
		cancelSeg()
		return nil, fmt.Errorf("start %s screen recording: %w", dev.Platform, err)
	}
	rec := &androidRecording{
		cfg:          cfg,
		dev:          dev,
		proc:         proc,
		localPath:    localPath,
		remotePaths:  []string{firstRemote},
		monitorDone:  make(chan struct{}),
		cancelSegCtx: cancelSeg,
	}
	go rec.monitor(segCtx, verifyDir)
	return rec, nil
}

func androidSegmentRemotePath(index int) string {
	if index <= 1 {
		return androidRemoteVideoBase + ".mp4"
	}
	return fmt.Sprintf("%s-%d.mp4", androidRemoteVideoBase, index)
}

func startAndroidSegment(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, remotePath string) (RunningProc, error) {
	_, _, _, defTimeout := cfg.Limits.EffectiveLimits()
	limitSec := max(int(defTimeout.Seconds()), 60)
	if limitSec > androidMaxSegmentSec {
		limitSec = androidMaxSegmentSec
	}
	argv := []string{"adb", "-s", dev.ID, "shell", "screenrecord", "--time-limit", strconv.Itoa(limitSec), remotePath}
	return cfg.Start(ctx, verifyDir, nil, argv)
}

func (r *androidRecording) monitor(ctx context.Context, verifyDir string) {
	defer close(r.monitorDone)
	for {
		r.mu.Lock()
		proc := r.proc
		r.mu.Unlock()
		if proc == nil {
			return
		}
		err := proc.Wait()

		r.startMu.Lock()
		r.mu.Lock()
		stopping := r.stopping
		nextIdx := len(r.remotePaths) + 1
		r.mu.Unlock()
		if stopping || err != nil || ctx.Err() != nil || nextIdx > maxAndroidVideoSegments {
			r.startMu.Unlock()
			return
		}
		nextRemote := androidSegmentRemotePath(nextIdx)
		nextProc, startErr := startAndroidSegment(ctx, r.cfg, r.dev, verifyDir, nextRemote)
		if startErr != nil {
			r.startMu.Unlock()
			return
		}
		r.mu.Lock()
		r.proc = nextProc
		r.remotePaths = append(r.remotePaths, nextRemote)
		r.mu.Unlock()
		r.startMu.Unlock()
	}
}

// StopRecording flushes and finalizes the active harness recording. Safe to
// call when no recording is active.
func (s *Session) StopRecording(ctx context.Context) error {
	s.mu.Lock()
	rec := s.recording
	s.recording = nil
	s.mu.Unlock()
	if rec == nil {
		return nil
	}
	return rec.Stop(ctx)
}

func (r *androidRecording) Stop(ctx context.Context) error {
	r.startMu.Lock()
	r.mu.Lock()
	r.stopping = true
	proc := r.proc
	r.mu.Unlock()
	r.startMu.Unlock()

	// Forward SIGINT inside the Android device so screenrecord flushes its
	// MP4 moov atom cleanly before adb exits; killing only the local adb client
	// leaves an unplayable truncated MP4 on runs shorter than 180s.
	_, _, _ = r.cfg.Exec(ctx, "", nil, []string{"adb", "-s", r.dev.ID, "shell", "pkill", "-2", "screenrecord"})

	if r.monitorDone != nil {
		select {
		case <-r.monitorDone:
		case <-time.After(recordingStopGrace):
			if proc != nil {
				_ = proc.Signal(os.Interrupt)
			}
			select {
			case <-r.monitorDone:
			case <-time.After(time.Second):
				if proc != nil {
					_ = proc.Kill()
				}
				<-r.monitorDone
			}
		case <-ctx.Done():
			if proc != nil {
				_ = proc.Kill()
			}
			<-r.monitorDone
		}
	}
	if r.cancelSegCtx != nil {
		r.cancelSegCtx()
	}

	r.mu.Lock()
	remotes := append([]string(nil), r.remotePaths...)
	r.mu.Unlock()
	if len(remotes) == 0 {
		return nil
	}
	defer func() {
		rmArgv := append([]string{"adb", "-s", r.dev.ID, "shell", "rm", "-f"}, remotes...)
		_, _, _ = r.cfg.Exec(ctx, "", nil, rmArgv)
	}()

	if len(remotes) == 1 {
		_, stderr, err := r.cfg.Exec(ctx, "", nil, []string{"adb", "-s", r.dev.ID, "pull", remotes[0], r.localPath})
		if err != nil {
			return fmt.Errorf("pull Android screen recording (%s): %w", strings.TrimSpace(string(stderr)), err)
		}
		return nil
	}

	tmpDir, err := os.MkdirTemp("", "agy-verify-video-*")
	if err != nil {
		return fmt.Errorf("prepare video concat dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	var localParts []string
	for i, remote := range remotes {
		part := filepath.Join(tmpDir, fmt.Sprintf("part-%d.mp4", i+1))
		if _, _, pullErr := r.cfg.Exec(ctx, "", nil, []string{"adb", "-s", r.dev.ID, "pull", remote, part}); pullErr == nil {
			if info, statErr := os.Stat(part); statErr == nil && info.Size() >= 12 {
				localParts = append(localParts, part)
			}
		}
	}
	if len(localParts) == 0 {
		return errors.New("pull Android screen recording: no valid video segments retrieved")
	}
	if len(localParts) == 1 {
		return copyFile(localParts[0], r.localPath)
	}
	var listBuf bytes.Buffer
	for _, p := range localParts {
		fmt.Fprintf(&listBuf, "file '%s'\n", strings.ReplaceAll(p, "'", `'\''`))
	}
	listPath := filepath.Join(tmpDir, "concat.txt")
	if err := os.WriteFile(listPath, listBuf.Bytes(), layout.FileMode); err != nil {
		if cpErr := copyFile(localParts[0], r.localPath); cpErr != nil {
			return fmt.Errorf("write video concat list (%v) and fallback copy first segment: %w", err, cpErr)
		}
		return fmt.Errorf("write video concat list (kept first of %d segments): %w", len(localParts), err)
	}
	if _, stderr, ffErr := r.cfg.Exec(ctx, tmpDir, nil, []string{"ffmpeg", "-y", "-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", r.localPath}); ffErr != nil {
		if cpErr := copyFile(localParts[0], r.localPath); cpErr != nil {
			return fmt.Errorf("ffmpeg concat %d segments (%s: %v) and fallback copy first segment: %w", len(localParts), strings.TrimSpace(string(stderr)), ffErr, cpErr)
		}
		return fmt.Errorf("ffmpeg concat %d segments failed (%s; kept first segment only): %w", len(localParts), strings.TrimSpace(string(stderr)), ffErr)
	}
	return nil
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, layout.FileMode)
}

// CaptureScreenshot takes a harness-owned PNG screenshot directly from the
// target platform and writes it to <verifyDir>/<relPath>. Platforms without a
// visual screen return ErrUnsupported.
func (s *Session) CaptureScreenshot(ctx context.Context, verifyDir, relPath string) error {
	if !uiverify.ValidArtifactRelPath(relPath) || !strings.HasSuffix(strings.ToLower(relPath), ".png") {
		return fmt.Errorf("invalid screenshot path %q", relPath)
	}
	plat := s.platformOrNil()
	if plat == nil {
		return ErrUnsupported
	}
	dst := filepath.Join(verifyDir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(dst), layout.DirMode); err != nil {
		return fmt.Errorf("prepare screenshot dir: %w", err)
	}
	return plat.CaptureScreenshot(ctx, s.cfg, s.device, verifyDir, dst)
}

func (iosPlatform) CaptureScreenshot(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, dst string) error {
	_, stderr, err := cfg.Exec(ctx, verifyDir, nil, []string{"xcrun", "simctl", "io", dev.ID, "screenshot", dst})
	if err != nil {
		return fmt.Errorf("capture iOS screenshot (%s): %w", strings.TrimSpace(string(stderr)), err)
	}
	return nil
}

func (androidPlatform) CaptureScreenshot(ctx context.Context, cfg SessionConfig, dev DeviceInfo, verifyDir, dst string) error {
	stdout, stderr, err := cfg.Exec(ctx, verifyDir, nil, []string{"adb", "-s", dev.ID, "exec-out", "screencap", "-p"})
	if err != nil {
		return fmt.Errorf("capture Android screenshot (%s): %w", strings.TrimSpace(string(stderr)), err)
	}
	if !hasImageMagic(stdout, ".png") {
		return errors.New("android screencap output is not a valid PNG")
	}
	if err := os.WriteFile(dst, stdout, layout.FileMode); err != nil {
		return fmt.Errorf("write Android screenshot: %w", err)
	}
	return nil
}

// CollectArtifacts walks verifyDir inside a confined os.OpenRoot using the
// default Maestro provider's flow validation and attribution.
func CollectArtifacts(verifyDir string, limits uiverify.Limits, allowRunScript bool) (uiverify.ArtifactManifest, []string, error) {
	return CollectArtifactsWithProvider(verifyDir, limits, allowRunScript, maestroProvider{})
}

// CollectArtifactsWithProvider walks verifyDir inside a confined os.OpenRoot,
// validates magic bytes, size caps, count caps, and provider-specific flow
// safety, and returns the verified ArtifactManifest alongside any non-fatal
// warnings for skipped files.
func CollectArtifactsWithProvider(verifyDir string, limits uiverify.Limits, allowRunScript bool, prov Provider) (uiverify.ArtifactManifest, []string, error) {
	if prov == nil {
		prov = maestroProvider{}
	}
	maxVideoBytes, maxShotBytes, maxShots, _ := limits.EffectiveLimits()
	root, err := os.OpenRoot(verifyDir)
	if err != nil {
		return uiverify.ArtifactManifest{}, nil, fmt.Errorf("open verify dir: %w", err)
	}
	defer root.Close()

	var relPaths []string
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == "." || d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		relPaths = append(relPaths, p)
		return nil
	})
	if err != nil {
		return uiverify.ArtifactManifest{}, nil, fmt.Errorf("walk verify dir: %w", err)
	}
	sort.Strings(relPaths)

	flowExts := normalizeFlowExts(prov.FlowExtensions())
	capturedByProvider := prov.Name()
	if capturedByProvider == "" {
		capturedByProvider = uiverify.ProviderMaestro
	}

	var manifest uiverify.ArtifactManifest
	var warnings []string
	for _, rel := range relPaths {
		if !uiverify.ValidArtifactRelPath(rel) {
			warnings = append(warnings, fmt.Sprintf("skipped invalid artifact path %q", rel))
			continue
		}
		ext := strings.ToLower(filepath.Ext(rel))
		switch {
		case ext == ".png" || ext == ".jpg" || ext == ".jpeg":
			if len(manifest.Screenshots) >= maxShots {
				warnings = append(warnings, fmt.Sprintf("skipped %s: max screenshots (%d) reached", rel, maxShots))
				continue
			}
			if size, ok, warn := validateImageFile(root, rel, ext, maxShotBytes); ok {
				capturedBy := capturedByProvider
				if rel == "before.png" || rel == "after.png" {
					capturedBy = "harness"
				}
				manifest.Screenshots = append(manifest.Screenshots, uiverify.ScreenshotMeta{
					Path:       rel,
					CapturedBy: capturedBy,
					SizeBytes:  size,
				})
			} else if warn != "" {
				warnings = append(warnings, warn)
			}
		case ext == ".mp4" || ext == ".webm":
			isPreferred := rel == defaultRecordingFile || rel == "recording.webm"
			if manifest.Video != "" && !isPreferred {
				continue
			}
			if size, ok, warn := validateVideoFile(root, rel, ext, maxVideoBytes); ok {
				manifest.Video = rel
				manifest.VideoBytes = size
			} else if warn != "" {
				warnings = append(warnings, warn)
			}
		case matchesFlowExt(rel, flowExts):
			if ok, warn := validateFlowFile(root, rel, allowRunScript, prov); ok {
				manifest.Flows = append(manifest.Flows, rel)
			} else if warn != "" {
				warnings = append(warnings, warn)
			}
		}
	}
	return manifest, warnings, nil
}

func normalizeFlowExts(exts []string) []string {
	out := make([]string, 0, len(exts))
	for _, ext := range exts {
		if clean := strings.ToLower(strings.TrimSpace(ext)); clean != "" {
			if !strings.HasPrefix(clean, ".") {
				clean = "." + clean
			}
			out = append(out, clean)
		}
	}
	return out
}

func matchesFlowExt(rel string, flowExts []string) bool {
	base := strings.ToLower(filepath.Base(filepath.FromSlash(rel)))
	for _, ext := range flowExts {
		if len(base) > len(ext) && strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

func validateImageFile(root *os.Root, rel, ext string, maxBytes int64) (int64, bool, string) {
	info, err := root.Stat(rel)
	if err != nil {
		return 0, false, fmt.Sprintf("skipped %s: %v", rel, err)
	}
	if info.Size() == 0 || info.Size() > maxBytes {
		return 0, false, fmt.Sprintf("skipped %s: size %d outside 1..%d bytes", rel, info.Size(), maxBytes)
	}
	header, err := readPrefix(root, rel, 16)
	if err != nil {
		return 0, false, fmt.Sprintf("skipped %s: %v", rel, err)
	}
	if !hasImageMagic(header, ext) {
		return 0, false, fmt.Sprintf("skipped %s: invalid %s header", rel, ext)
	}
	return info.Size(), true, ""
}

func validateVideoFile(root *os.Root, rel, ext string, maxBytes int64) (int64, bool, string) {
	info, err := root.Stat(rel)
	if err != nil {
		return 0, false, fmt.Sprintf("skipped %s: %v", rel, err)
	}
	if info.Size() < 12 || info.Size() > maxBytes {
		return 0, false, fmt.Sprintf("skipped %s: size %d outside 12..%d bytes", rel, info.Size(), maxBytes)
	}
	header, err := readPrefix(root, rel, 16)
	if err != nil {
		return 0, false, fmt.Sprintf("skipped %s: %v", rel, err)
	}
	if !hasVideoMagic(header, ext) {
		return 0, false, fmt.Sprintf("skipped %s: invalid %s header", rel, strings.TrimPrefix(ext, "."))
	}
	return info.Size(), true, ""
}

func hasVideoMagic(data []byte, ext string) bool {
	switch ext {
	case ".mp4":
		return len(data) >= 8 && bytes.Equal(data[4:8], []byte("ftyp"))
	case ".webm":
		return len(data) >= 4 && data[0] == 0x1a && data[1] == 0x45 && data[2] == 0xdf && data[3] == 0xa3
	default:
		return false
	}
}

func validateFlowFile(root *os.Root, rel string, allowRunScript bool, prov Provider) (bool, string) {
	info, err := root.Stat(rel)
	if err != nil {
		return false, fmt.Sprintf("skipped %s: %v", rel, err)
	}
	if info.Size() == 0 || info.Size() > maxMaestroYAMLBytes {
		return false, fmt.Sprintf("skipped %s: flow size %d outside 1..%d bytes", rel, info.Size(), maxMaestroYAMLBytes)
	}
	data, err := root.ReadFile(rel)
	if err != nil {
		return false, fmt.Sprintf("skipped %s: %v", rel, err)
	}
	if err := prov.ValidateFlow(string(data), allowRunScript); err != nil {
		return false, fmt.Sprintf("skipped %s: %v", rel, err)
	}
	return true, ""
}

func readPrefix(root *os.Root, rel string, n int) ([]byte, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	k, err := f.Read(buf)
	if err != nil && k == 0 {
		return nil, err
	}
	return buf[:k], nil
}

func hasImageMagic(data []byte, ext string) bool {
	if ext == ".png" {
		return len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	}
	return len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff
}
