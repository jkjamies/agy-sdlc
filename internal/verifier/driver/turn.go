package driver

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	defaultTurnInactivity = 5 * time.Minute
	defaultTurnMaxDur     = 15 * time.Minute
	defaultWarmupTimeout  = 60 * time.Second
)

// WarmupDriver pre-warms the active provider's target driver (such as
// Maestro's Android driver APKs or iOS XCTest runner) once per session so cold
// driver installation happens before screen recording starts.
func (s *Session) WarmupDriver(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("session is closed")
	}
	if s.warmed {
		s.mu.Unlock()
		return nil
	}
	prov := s.providerOrDefault()
	s.mu.Unlock()

	if err := prov.Warmup(ctx, s.cfg, s.device); err != nil && !errors.Is(err, ErrUnsupported) {
		return err
	}
	s.mu.Lock()
	s.warmed = true
	s.mu.Unlock()
	return nil
}

// RunMCPTurn runs one fresh, blind headless agy turn using
// agy.VerifySettingsWithDirs (exact MCP tool allowlist; write_file, command,
// and URL built-ins denied). When req.AllowReadWorkDir is true, the turn runs
// in an ephemeral 0700 directory outside state/work roots so the verifier can
// visually inspect screenshots it captures via read_file without ever reading
// state, work, or repository files; validated artifacts are then copied back
// into req.VerifyDir.
func (s *Session) RunMCPTurn(ctx context.Context, req TurnRequest) (TurnResult, error) {
	if strings.TrimSpace(req.VerifyDir) == "" {
		return TurnResult{}, errors.New("verify directory is required")
	}
	if err := os.MkdirAll(req.VerifyDir, layout.DirMode); err != nil {
		return TurnResult{}, fmt.Errorf("prepare verify directory: %w", err)
	}

	turnDir := req.VerifyDir
	readOnlyDirs := slices.Clone(req.ReadOnlyDirs)
	var ephemeralDir string
	if req.AllowReadWorkDir {
		var err error
		ephemeralDir, err = createIsolatedTempDir(req.StateRoot, req.WorkRoot)
		if err != nil {
			return TurnResult{}, fmt.Errorf("create verifier work dir: %w", err)
		}
		if err := os.Chmod(ephemeralDir, layout.DirMode); err != nil {
			_ = os.RemoveAll(ephemeralDir)
			return TurnResult{}, fmt.Errorf("chmod verifier work dir: %w", err)
		}
		defer os.RemoveAll(ephemeralDir)
		turnDir = ephemeralDir
		readOnlyDirs = append(readOnlyDirs, ephemeralDir)
	}

	execURLs, err := webAllowedExecuteURLs(s.cfg, s.device)
	if err != nil {
		return TurnResult{}, fmt.Errorf("resolve allowed web origins: %w", err)
	}
	settings, err := agy.VerifySettingsWithOptions(req.AllowedTools, agy.VerifyOptions{
		StateRoot:          req.StateRoot,
		WorkRoot:           req.WorkRoot,
		ReadOnlyDirs:       readOnlyDirs,
		AllowedExecuteURLs: execURLs,
	})
	if err != nil {
		return TurnResult{}, fmt.Errorf("build verifier settings: %w", err)
	}

	var schemaPath string
	if strings.TrimSpace(req.SchemaJSON) != "" {
		f, err := os.CreateTemp("", "agy-verify-schema-*.json")
		if err != nil {
			return TurnResult{}, fmt.Errorf("create schema file: %w", err)
		}
		schemaPath = f.Name()
		defer os.Remove(schemaPath)
		if err := f.Chmod(layout.FileMode); err != nil {
			f.Close()
			return TurnResult{}, fmt.Errorf("chmod schema file: %w", err)
		}
		if _, err := f.WriteString(req.SchemaJSON); err != nil {
			f.Close()
			return TurnResult{}, fmt.Errorf("write schema file: %w", err)
		}
		if err := f.Close(); err != nil {
			return TurnResult{}, fmt.Errorf("close schema file: %w", err)
		}
	}

	maxDur := req.MaxDuration
	if maxDur <= 0 {
		_, _, _, maxDur = s.cfg.Limits.EffectiveLimits()
	}
	if maxDur <= 0 {
		maxDur = defaultTurnMaxDur
	}
	timeout := req.Timeout
	if timeout <= 0 || timeout > maxDur {
		timeout = min(defaultTurnInactivity, maxDur)
	}

	runner := agy.Runner{
		Bin:         s.cfg.AgyBin,
		Model:       strings.TrimSpace(req.Model),
		Timeout:     timeout,
		MaxDuration: maxDur,
		SchemaPath:  schemaPath,
		Settings:    settings,
		Sandbox:     s.cfg.Sandbox,
		Env:         req.Env,
		Steps:       req.Steps,
		Sleep:       s.cfg.Sleep,
	}

	start := s.cfg.Now()
	var run agy.Run
	if s.cfg.RunAgy != nil {
		if req.OnProgress != nil {
			toolName := "maestro/run"
			if s.Provider() == uiverify.ProviderPlaywright {
				toolName = "playwright/browser_navigate"
			}
			req.OnProgress(agy.TurnProgress{ToolName: toolName, StepState: "active"})
		}
		run, err = s.cfg.RunAgy(ctx, runner, turnDir, req.Prompt)
	} else {
		run, err = runner.RunTurnOpts(ctx, turnDir, req.Prompt, req.ConversationID, agy.TurnOpts{
			MaxDuration: maxDur,
			Steps:       req.Steps,
			OnProgress:  req.OnProgress,
		})
	}
	var syncWarnings []string
	if ephemeralDir != "" {
		syncVideo := req.SyncVideo && !s.hasHarnessRecording()
		syncWarnings = syncEphemeralArtifactsWithVideo(ephemeralDir, req.VerifyDir, s.cfg.Limits, req.AllowRunScript, syncVideo, s.providerOrDefault())
	}
	elapsed := s.cfg.Now().Sub(start)
	if elapsed < 0 {
		elapsed = 0
	}
	return TurnResult{Run: run, Elapsed: elapsed, Settings: settings, SyncWarnings: syncWarnings}, err
}

// createIsolatedTempDir creates an ephemeral turn working directory strictly
// outside stateRoot and workRoot (after symlink resolution), falling back from
// os.TempDir() to /tmp when TMPDIR points inside a protected root.
func createIsolatedTempDir(stateRoot, workRoot string) (string, error) {
	var protected []string
	for _, raw := range []string{stateRoot, workRoot} {
		if c := canonicalPath(raw); c != "" {
			protected = append(protected, c)
		}
	}
	candidates := []string{os.TempDir()}
	if tmp := "/tmp"; tmp != os.TempDir() {
		candidates = append(candidates, tmp)
	}
	var lastErr error
	for _, base := range candidates {
		cBase := canonicalPath(base)
		if cBase == "" {
			continue
		}
		insideProtected := false
		for _, root := range protected {
			if isPathWithin(cBase, root) {
				insideProtected = true
				break
			}
		}
		if insideProtected {
			continue
		}
		dir, err := os.MkdirTemp(base, "agy-verify-run-*")
		if err != nil {
			lastErr = err
			continue
		}
		cDir := canonicalPath(dir)
		overlaps := false
		for _, root := range protected {
			if isPathWithin(cDir, root) || isPathWithin(root, cDir) {
				overlaps = true
				break
			}
		}
		if overlaps {
			_ = os.RemoveAll(dir)
			continue
		}
		return dir, nil
	}
	if lastErr != nil {
		return "", lastErr
	}
	return "", errors.New("no temp directory outside state/work roots")
}

func canonicalPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	// Walk up to nearest existing ancestor so symlinked prefixes like /var -> /private/var resolve.
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(tail)
			return filepath.Clean(filepath.Join(append([]string{resolved}, tail...)...))
		}
	}
}

func isPathWithin(child, parent string) bool {
	if child == "" || parent == "" {
		return false
	}
	if child == parent {
		return true
	}
	if parent == string(filepath.Separator) {
		return strings.HasPrefix(child, parent)
	}
	return strings.HasPrefix(child, parent+string(filepath.Separator))
}

func isReservedHarnessArtifact(rel, defaultReproFlow string) bool {
	lower := strings.ToLower(rel)
	if defaultReproFlow != "" && lower == strings.ToLower(defaultReproFlow) {
		return true
	}
	switch lower {
	case "repro.yaml", "repro.pw.json", "before.png", "after.png", "recording.mp4", "recording.webm", "verification.json", "repro.json":
		return true
	default:
		return false
	}
}

// syncEphemeralArtifacts safely copies validated regular screenshot and
// provider flow files written inside an ephemeral verifier turn directory into
// verifyDir via confined os.OpenRoot handles, publishing atomically while
// rejecting symlinks, path traversal, oversized files, unsafe flows, and
// reserved harness filenames.
func syncEphemeralArtifacts(srcDir, dstDir string, limits uiverify.Limits, allowRunScript bool, prov Provider) []string {
	return syncEphemeralArtifactsWithVideo(srcDir, dstDir, limits, allowRunScript, false, prov)
}

func syncEphemeralArtifactsWithVideo(srcDir, dstDir string, limits uiverify.Limits, allowRunScript, syncVideo bool, prov Provider) []string {
	if prov == nil {
		prov = maestroProvider{}
	}
	maxVideoBytes, maxShotBytes, _, _ := limits.EffectiveLimits()
	srcRoot, err := os.OpenRoot(srcDir)
	if err != nil {
		return []string{fmt.Sprintf("open ephemeral verifier dir: %v", err)}
	}
	defer srcRoot.Close()
	dstRoot, err := os.OpenRoot(dstDir)
	if err != nil {
		return []string{fmt.Sprintf("open destination verify dir: %v", err)}
	}
	defer dstRoot.Close()

	flowExts := normalizeFlowExts(prov.FlowExtensions())
	defaultReproFlow := prov.DefaultReproFlowFile()

	var warnings []string
	var videoCandidates []string
	_ = fs.WalkDir(srcRoot.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || p == "." || d.IsDir() || !d.Type().IsRegular() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !uiverify.ValidArtifactRelPath(p) {
			warnings = append(warnings, fmt.Sprintf("skipped syncing invalid artifact path %q", p))
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		isVideo := ext == ".webm" || ext == ".mp4"
		if syncVideo && isVideo {
			videoCandidates = append(videoCandidates, p)
			return nil
		}
		if isReservedHarnessArtifact(p, defaultReproFlow) {
			warnings = append(warnings, fmt.Sprintf("skipped syncing %s: reserved harness artifact", p))
			return nil
		}
		isImg := ext == ".png" || ext == ".jpg" || ext == ".jpeg"
		isFlow := matchesFlowExt(p, flowExts)
		var maxBytes int64
		switch {
		case isImg:
			maxBytes = maxShotBytes
		case isFlow:
			maxBytes = maxMaestroYAMLBytes
		default:
			return nil
		}
		info, err := srcRoot.Stat(p)
		if err != nil || info.Size() == 0 || info.Size() > maxBytes {
			return nil
		}
		data, err := srcRoot.ReadFile(p)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("read ephemeral artifact %s: %v", p, err))
			return nil
		}
		if isImg {
			if !hasImageMagic(data, ext) {
				warnings = append(warnings, fmt.Sprintf("skipped syncing %s: invalid %s header", p, ext))
				return nil
			}
		} else if isFlow {
			if err := prov.ValidateFlow(string(data), allowRunScript); err != nil {
				warnings = append(warnings, fmt.Sprintf("skipped syncing %s: %v", p, err))
				return nil
			}
		}
		parent := path.Dir(p)
		if parent != "." {
			if err := dstRoot.MkdirAll(parent, layout.DirMode); err != nil {
				warnings = append(warnings, fmt.Sprintf("create artifact dir for %s: %v", p, err))
				return nil
			}
		}
		if err := writeFileAtomicRoot(dstRoot, p, data); err != nil {
			warnings = append(warnings, fmt.Sprintf("sync artifact %s: %v", p, err))
		}
		return nil
	})

	if syncVideo && len(videoCandidates) > 0 {
		warnings = append(warnings, syncEphemeralVideo(srcRoot, dstRoot, videoCandidates, maxVideoBytes)...)
	}
	return warnings
}

func syncEphemeralVideo(srcRoot, dstRoot *os.Root, candidates []string, maxVideoBytes int64) []string {
	slices.SortFunc(candidates, func(a, b string) int {
		pa := isPreferredRecordingName(a)
		pb := isPreferredRecordingName(b)
		if pa != pb {
			if pa {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	var warnings []string
	for _, rel := range candidates {
		ext := strings.ToLower(filepath.Ext(rel))
		dstRel := "recording" + ext
		if err := streamCopyVideoAtomicRoot(srcRoot, dstRoot, rel, dstRel, ext, maxVideoBytes); err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped syncing video %s: %v", rel, err))
			continue
		}
		peer := "recording.mp4"
		if dstRel == "recording.mp4" {
			peer = "recording.webm"
		}
		_ = dstRoot.Remove(peer)
		return warnings
	}
	return warnings
}

func isPreferredRecordingName(rel string) bool {
	lower := strings.ToLower(rel)
	return lower == "recording.webm" || lower == "recording.mp4"
}

func streamCopyVideoAtomicRoot(srcRoot, dstRoot *os.Root, srcRel, dstRel, ext string, maxBytes int64) (retErr error) {
	info, err := srcRoot.Stat(srcRel)
	if err != nil {
		return err
	}
	if info.Size() < 12 || info.Size() > maxBytes {
		return fmt.Errorf("size %d outside 12..%d bytes", info.Size(), maxBytes)
	}
	src, err := srcRoot.Open(srcRel)
	if err != nil {
		return err
	}
	defer src.Close()

	head := make([]byte, 16)
	n, rerr := io.ReadFull(src, head)
	if rerr != nil && !errors.Is(rerr, io.ErrUnexpectedEOF) && !errors.Is(rerr, io.EOF) {
		return rerr
	}
	if !hasVideoMagic(head[:n], ext) {
		return fmt.Errorf("invalid %s header", strings.TrimPrefix(ext, "."))
	}

	tmpRel := ".agy-sync-vid-" + strings.ToLower(rand.Text()) + ".tmp"
	dst, err := dstRoot.OpenFile(tmpRel, os.O_CREATE|os.O_WRONLY|os.O_EXCL, layout.FileMode)
	if err != nil {
		return err
	}
	defer func() {
		if retErr != nil {
			_ = dst.Close()
			_ = dstRoot.Remove(tmpRel)
		}
	}()
	if _, err := dst.Write(head[:n]); err != nil {
		return err
	}
	copied, err := io.Copy(dst, io.LimitReader(src, maxBytes-int64(n)+1))
	if err != nil {
		return err
	}
	if total := int64(n) + copied; total < 12 || total > maxBytes {
		return fmt.Errorf("size %d outside 12..%d bytes", total, maxBytes)
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return dstRoot.Rename(tmpRel, dstRel)
}

func writeFileAtomicRoot(root *os.Root, rel string, data []byte) error {
	parent := path.Dir(rel)
	tmpName := ".agy-sync-" + strings.ToLower(rand.Text()) + ".tmp"
	tmpRel := tmpName
	if parent != "." {
		tmpRel = path.Join(parent, tmpName)
	}
	if err := root.WriteFile(tmpRel, data, layout.FileMode); err != nil {
		_ = root.Remove(tmpRel)
		return err
	}
	if err := root.Rename(tmpRel, rel); err != nil {
		_ = root.Remove(tmpRel)
		return err
	}
	return nil
}

// ReplayFlow validates and replays flowRelPath inside verifyDir using the
// active provider's deterministic replay runner.
func (s *Session) ReplayFlow(ctx context.Context, verifyDir, flowRelPath string, allowRunScript bool) ([]byte, error) {
	return s.providerOrDefault().ReplayFlow(ctx, s.cfg, s.device, verifyDir, flowRelPath, allowRunScript)
}

func webAllowedExecuteURLs(cfg SessionConfig, dev DeviceInfo) ([]string, error) {
	if dev.Platform != uiverify.PlatformWeb && cfg.Platform != uiverify.PlatformWeb {
		return nil, nil
	}
	targetURL := resolvedTargetURL(dev, cfg.URL)
	if targetURL == "" {
		return nil, nil
	}
	origins, err := uiverify.EffectiveAllowedOrigins(targetURL, cfg.AllowedOrigins)
	if err != nil {
		return nil, err
	}
	hosts := make([]string, 0, len(origins))
	for _, origin := range origins {
		if u, err := url.Parse(origin); err == nil && u.Host != "" && !slices.Contains(hosts, u.Host) {
			hosts = append(hosts, u.Host)
		}
	}
	return hosts, nil
}
