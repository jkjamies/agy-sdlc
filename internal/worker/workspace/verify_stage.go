package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/uiverify"
)

const (
	maxStagedVerifyScreenshots = 6
	maxStagedVerifyShotBytes   = 10 << 20 // 10 MiB
)

// MakeVerifyDir creates a task-scoped directory under /tmp (falling back to the
// OS temp directory) with resolved symlinks and 0700 permissions for staging
// read-only UI verification failure screenshots for coding fix turns.
func MakeVerifyDir() (string, error) {
	return makeScopedDir("agy-verify-*")
}

// StageVerifyScreenshots copies verified failure screenshots from verifyOutDir
// into stageDir as 0400 read-only files (up to maxStagedVerifyScreenshots) so a
// coding fix turn can inspect them via read_file without write access to out/.
func StageVerifyScreenshots(verifyOutDir, stageDir string, res uiverify.Result) []string {
	if verifyOutDir == "" || stageDir == "" {
		return nil
	}
	root, err := os.OpenRoot(verifyOutDir)
	if err != nil {
		return nil
	}
	defer root.Close()

	// Prefer screenshots explicitly attached to failing/unverifiable criteria,
	// falling back to after.png / any collected screenshots.
	var candidates []string
	seen := map[string]bool{}
	add := func(rel string) {
		if !uiverify.ValidArtifactRelPath(rel) || seen[rel] {
			return
		}
		seen[rel] = true
		candidates = append(candidates, rel)
	}
	for _, c := range res.Criteria {
		if c.Status == uiverify.StatusFailed || c.Status == uiverify.StatusUnverifiable {
			for _, f := range c.EvidenceFiles {
				add(f)
			}
		}
	}
	for _, s := range res.Artifacts.Screenshots {
		if s.Path == "after.png" {
			add(s.Path)
		}
	}
	for _, s := range res.Artifacts.Screenshots {
		add(s.Path)
	}

	var staged []string
	for i, rel := range candidates {
		if len(staged) >= maxStagedVerifyScreenshots {
			break
		}
		data, cut, err := readRootRegular(root, rel, maxStagedVerifyShotBytes, false)
		if err != nil || cut || len(data) == 0 {
			continue
		}
		ext := filepath.Ext(rel)
		if !slices.Contains([]string{".png", ".jpg", ".jpeg"}, ext) {
			continue
		}
		dstName := fmt.Sprintf("fail-%02d-%s", i+1, filepath.Base(rel))
		dstPath := filepath.Join(stageDir, dstName)
		_ = os.Remove(dstPath)
		if err := os.WriteFile(dstPath, data, 0o400); err != nil {
			continue
		}
		staged = append(staged, dstPath)
	}
	return staged
}

// ArchiveVerifyDir copies regular verification artifacts from srcVerifyDir into
// dstVerifyDir via os.OpenRoot so attempt archives preserve verification media.
func ArchiveVerifyDir(srcVerifyDir, dstVerifyDir string) {
	root, err := os.OpenRoot(srcVerifyDir)
	if err != nil {
		return
	}
	defer root.Close()
	entries, err := os.ReadDir(srcVerifyDir)
	if err != nil || len(entries) == 0 {
		return
	}
	if err := os.MkdirAll(dstVerifyDir, layout.DirMode); err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 || !e.Type().IsRegular() {
			continue
		}
		name := e.Name()
		if !uiverify.ValidArtifactRelPath(name) {
			continue
		}
		data, cut, err := readRootRegular(root, name, uiverify.DefaultMaxVideoBytes, false)
		if err != nil || cut {
			continue
		}
		_ = os.WriteFile(filepath.Join(dstVerifyDir, name), data, layout.FileMode)
	}
}
