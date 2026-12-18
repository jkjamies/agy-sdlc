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

type activeRecording struct {
	startMu      sync.Mutex // serializes Android segment rollover against StopRecording
	mu           sync.Mutex
	proc         RunningProc
	localPath    string
	remotePaths  []string
	platform     string
	stopping     bool
	monitorDone  chan struct{}
	cancelSegCtx context.CancelFunc
}

// StartRecording starts a harness-owned MP4 screen recording of the target
// simulator/emulator writing to <verifyDir>/recording.mp4. On Android, segments
// are chained transparently across screenrecord's 180-second limit.
func (s *Session) StartRecording(ctx context.Context, verifyDir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("session is closed")
	}
	if s.recording != nil {
		return errors.New("recording already active")
	}
	if err := os.MkdirAll(verifyDir, layout.DirMode); err != nil {
		return fmt.Errorf("prepare recording dir: %w", err)
	}
	localPath := filepath.Join(verifyDir, defaultRecordingFile)
	_ = os.Remove(localPath)

	if s.device.Platform == uiverify.PlatformIOS {
		argv := []string{"xcrun", "simctl", "io", s.device.ID, "recordVideo", "--codec=h264", "--force", localPath}
		proc, err := s.cfg.Start(ctx, verifyDir, nil, argv)
		if err != nil {
			return fmt.Errorf("start %s screen recording: %w", s.device.Platform, err)
		}
		s.recording = &activeRecording{
			proc:      proc,
			localPath: localPath,
			platform:  s.device.Platform,
		}
		return nil
	}

	segCtx, cancelSeg := context.WithCancel(ctx)
	firstRemote := androidSegmentRemotePath(1)
	proc, err := s.startAndroidSegment(segCtx, verifyDir, firstRemote)
	if err != nil {
		cancelSeg()
		return fmt.Errorf("start %s screen recording: %w", s.device.Platform, err)
	}
	rec := &activeRecording{
		proc:         proc,
		localPath:    localPath,
		remotePaths:  []string{firstRemote},
		platform:     s.device.Platform,
		monitorDone:  make(chan struct{}),
		cancelSegCtx: cancelSeg,
	}
	s.recording = rec
	go s.monitorAndroidRecording(segCtx, verifyDir, rec)
	return nil
}

func androidSegmentRemotePath(index int) string {
	if index <= 1 {
		return androidRemoteVideoBase + ".mp4"
	}
	return fmt.Sprintf("%s-%d.mp4", androidRemoteVideoBase, index)
}

func (s *Session) startAndroidSegment(ctx context.Context, verifyDir, remotePath string) (RunningProc, error) {
	_, _, _, defTimeout := s.cfg.Limits.EffectiveLimits()
	limitSec := max(int(defTimeout.Seconds()), 60)
	if limitSec > androidMaxSegmentSec {
		limitSec = androidMaxSegmentSec
	}
	argv := []string{"adb", "-s", s.device.ID, "shell", "screenrecord", "--time-limit", strconv.Itoa(limitSec), remotePath}
	return s.cfg.Start(ctx, verifyDir, nil, argv)
}

func (s *Session) monitorAndroidRecording(ctx context.Context, verifyDir string, rec *activeRecording) {
	defer close(rec.monitorDone)
	for {
		rec.mu.Lock()
		proc := rec.proc
		rec.mu.Unlock()
		if proc == nil {
			return
		}
		err := proc.Wait()

		rec.startMu.Lock()
		rec.mu.Lock()
		stopping := rec.stopping
		nextIdx := len(rec.remotePaths) + 1
		rec.mu.Unlock()
		if stopping || err != nil || ctx.Err() != nil || nextIdx > maxAndroidVideoSegments {
			rec.startMu.Unlock()
			return
		}
		nextRemote := androidSegmentRemotePath(nextIdx)
		nextProc, startErr := s.startAndroidSegment(ctx, verifyDir, nextRemote)
		if startErr != nil {
			rec.startMu.Unlock()
			return
		}
		rec.mu.Lock()
		rec.proc = nextProc
		rec.remotePaths = append(rec.remotePaths, nextRemote)
		rec.mu.Unlock()
		rec.startMu.Unlock()
	}
}

// StopRecording flushes and finalizes the active harness MP4 recording. Safe to
// call when no recording is active.
func (s *Session) StopRecording(ctx context.Context) error {
	s.mu.Lock()
	rec := s.recording
	s.recording = nil
	s.mu.Unlock()
	if rec == nil {
		return nil
	}
	return s.finishRecording(ctx, rec)
}

func (s *Session) finishRecording(ctx context.Context, rec *activeRecording) error {
	if rec.platform == uiverify.PlatformAndroid {
		return s.finishAndroidRecording(ctx, rec)
	}
	if rec.proc != nil {
		_ = rec.proc.Signal(os.Interrupt)
		done := make(chan error, 1)
		go func() { done <- rec.proc.Wait() }()
		select {
		case <-done:
		case <-time.After(recordingStopGrace):
			_ = rec.proc.Kill()
			<-done
		case <-ctx.Done():
			_ = rec.proc.Kill()
			<-done
		}
	}
	return nil
}

func (s *Session) finishAndroidRecording(ctx context.Context, rec *activeRecording) error {
	rec.startMu.Lock()
	rec.mu.Lock()
	rec.stopping = true
	proc := rec.proc
	rec.mu.Unlock()
	rec.startMu.Unlock()

	// Forward SIGINT inside the Android device so screenrecord flushes its
	// MP4 moov atom cleanly before adb exits; killing only the local adb client
	// leaves an unplayable truncated MP4 on runs shorter than 180s.
	_, _, _ = s.cfg.Exec(ctx, "", nil, []string{"adb", "-s", s.device.ID, "shell", "pkill", "-2", "screenrecord"})

	if rec.monitorDone != nil {
		select {
		case <-rec.monitorDone:
		case <-time.After(recordingStopGrace):
			if proc != nil {
				_ = proc.Signal(os.Interrupt)
			}
			select {
			case <-rec.monitorDone:
			case <-time.After(time.Second):
				if proc != nil {
					_ = proc.Kill()
				}
				<-rec.monitorDone
			}
		case <-ctx.Done():
			if proc != nil {
				_ = proc.Kill()
			}
			<-rec.monitorDone
		}
	}
	if rec.cancelSegCtx != nil {
		rec.cancelSegCtx()
	}

	rec.mu.Lock()
	remotes := append([]string(nil), rec.remotePaths...)
	rec.mu.Unlock()
	if len(remotes) == 0 {
		return nil
	}
	defer func() {
		rmArgv := append([]string{"adb", "-s", s.device.ID, "shell", "rm", "-f"}, remotes...)
		_, _, _ = s.cfg.Exec(ctx, "", nil, rmArgv)
	}()

	if len(remotes) == 1 {
		_, stderr, err := s.cfg.Exec(ctx, "", nil, []string{"adb", "-s", s.device.ID, "pull", remotes[0], rec.localPath})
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
		if _, _, pullErr := s.cfg.Exec(ctx, "", nil, []string{"adb", "-s", s.device.ID, "pull", remote, part}); pullErr == nil {
			if info, statErr := os.Stat(part); statErr == nil && info.Size() >= 12 {
				localParts = append(localParts, part)
			}
		}
	}
	if len(localParts) == 0 {
		return errors.New("pull Android screen recording: no valid video segments retrieved")
	}
	if len(localParts) == 1 {
		return copyFile(localParts[0], rec.localPath)
	}
	var listBuf bytes.Buffer
	for _, p := range localParts {
		fmt.Fprintf(&listBuf, "file '%s'\n", strings.ReplaceAll(p, "'", `'\''`))
	}
	listPath := filepath.Join(tmpDir, "concat.txt")
	if err := os.WriteFile(listPath, listBuf.Bytes(), layout.FileMode); err != nil {
		if cpErr := copyFile(localParts[0], rec.localPath); cpErr != nil {
			return fmt.Errorf("write video concat list (%v) and fallback copy first segment: %w", err, cpErr)
		}
		return fmt.Errorf("write video concat list (kept first of %d segments): %w", len(localParts), err)
	}
	if _, stderr, ffErr := s.cfg.Exec(ctx, tmpDir, nil, []string{"ffmpeg", "-y", "-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", rec.localPath}); ffErr != nil {
		if cpErr := copyFile(localParts[0], rec.localPath); cpErr != nil {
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
// target simulator/emulator and writes it to <verifyDir>/<relPath>.
func (s *Session) CaptureScreenshot(ctx context.Context, verifyDir, relPath string) error {
	if !uiverify.ValidArtifactRelPath(relPath) || !strings.HasSuffix(strings.ToLower(relPath), ".png") {
		return fmt.Errorf("invalid screenshot path %q", relPath)
	}
	dst := filepath.Join(verifyDir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(dst), layout.DirMode); err != nil {
		return fmt.Errorf("prepare screenshot dir: %w", err)
	}
	if s.device.Platform == uiverify.PlatformIOS {
		_, stderr, err := s.cfg.Exec(ctx, verifyDir, nil, []string{"xcrun", "simctl", "io", s.device.ID, "screenshot", dst})
		if err != nil {
			return fmt.Errorf("capture iOS screenshot (%s): %w", strings.TrimSpace(string(stderr)), err)
		}
		return nil
	}
	stdout, stderr, err := s.cfg.Exec(ctx, verifyDir, nil, []string{"adb", "-s", s.device.ID, "exec-out", "screencap", "-p"})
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

// CollectArtifacts walks verifyDir inside a confined os.OpenRoot, validates
// magic bytes, size caps, count caps, and Maestro YAML safety, and returns the
// verified ArtifactManifest alongside any non-fatal warnings for skipped files.
func CollectArtifacts(verifyDir string, limits uiverify.Limits, allowRunScript bool) (uiverify.ArtifactManifest, []string, error) {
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

	var manifest uiverify.ArtifactManifest
	var warnings []string
	for _, rel := range relPaths {
		if !uiverify.ValidArtifactRelPath(rel) {
			warnings = append(warnings, fmt.Sprintf("skipped invalid artifact path %q", rel))
			continue
		}
		ext := strings.ToLower(filepath.Ext(rel))
		switch ext {
		case ".png", ".jpg", ".jpeg":
			if len(manifest.Screenshots) >= maxShots {
				warnings = append(warnings, fmt.Sprintf("skipped %s: max screenshots (%d) reached", rel, maxShots))
				continue
			}
			if size, ok, warn := validateImageFile(root, rel, ext, maxShotBytes); ok {
				capturedBy := "maestro"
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
		case ".mp4":
			if manifest.Video != "" {
				continue
			}
			if size, ok, warn := validateVideoFile(root, rel, maxVideoBytes); ok {
				manifest.Video = rel
				manifest.VideoBytes = size
			} else if warn != "" {
				warnings = append(warnings, warn)
			}
		case ".yaml", ".yml":
			if ok, warn := validateFlowFile(root, rel, allowRunScript); ok {
				manifest.Flows = append(manifest.Flows, rel)
			} else if warn != "" {
				warnings = append(warnings, warn)
			}
		}
	}
	return manifest, warnings, nil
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

func validateVideoFile(root *os.Root, rel string, maxBytes int64) (int64, bool, string) {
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
	if len(header) < 8 || !bytes.Equal(header[4:8], []byte("ftyp")) {
		return 0, false, fmt.Sprintf("skipped %s: invalid mp4 header", rel)
	}
	return info.Size(), true, ""
}

func validateFlowFile(root *os.Root, rel string, allowRunScript bool) (bool, string) {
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
	if err := uiverify.ValidateMaestroYAML(string(data), allowRunScript); err != nil {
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
