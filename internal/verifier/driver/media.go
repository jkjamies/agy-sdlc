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
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	defaultRecordingFile   = "recording.mp4"
	androidRemoteVideoPath = "/sdcard/agy-verify-recording.mp4"
	maxMaestroYAMLBytes    = 1 << 20
	recordingStopGrace     = 5 * time.Second
)

type activeRecording struct {
	proc       RunningProc
	localPath  string
	remotePath string
	platform   string
}

// StartRecording starts a harness-owned MP4 screen recording of the target
// simulator/emulator writing to <verifyDir>/recording.mp4.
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

	var argv []string
	var remotePath string
	if s.device.Platform == uiverify.PlatformIOS {
		argv = []string{"xcrun", "simctl", "io", s.device.ID, "recordVideo", "--codec=h264", "--force", localPath}
	} else {
		remotePath = androidRemoteVideoPath
		_, _, _, defTimeout := s.cfg.Limits.EffectiveLimits()
		limitSec := max(int(defTimeout.Seconds()), 60)
		if limitSec > 180 {
			limitSec = 180
		}
		argv = []string{"adb", "-s", s.device.ID, "shell", "screenrecord", "--time-limit", strconv.Itoa(limitSec), remotePath}
	}

	proc, err := s.cfg.Start(ctx, verifyDir, nil, argv)
	if err != nil {
		return fmt.Errorf("start %s screen recording: %w", s.device.Platform, err)
	}
	s.recording = &activeRecording{
		proc:       proc,
		localPath:  localPath,
		remotePath: remotePath,
		platform:   s.device.Platform,
	}
	return nil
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
	if rec.platform == uiverify.PlatformAndroid && rec.remotePath != "" {
		_, stderr, err := s.cfg.Exec(ctx, "", nil, []string{"adb", "-s", s.device.ID, "pull", rec.remotePath, rec.localPath})
		_, _, _ = s.cfg.Exec(ctx, "", nil, []string{"adb", "-s", s.device.ID, "shell", "rm", "-f", rec.remotePath})
		if err != nil {
			return fmt.Errorf("pull Android screen recording (%s): %w", strings.TrimSpace(string(stderr)), err)
		}
	}
	return nil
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
