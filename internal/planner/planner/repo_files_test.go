package planner

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

func TestStageTrackedFilesAndLosslessOverview(t *testing.T) {
	t.Parallel()

	// 1. Small repos stay inline with zero disk I/O.
	small := []string{"README.md", "cmd/app/main.go", "internal/auth/login.go"}
	if path, dir, err := stageTrackedFiles("", small, maxRepoFileTreeEntries, maxRepoFileTreeBytes); err != nil || path != "" || dir != "" {
		t.Fatalf("stageTrackedFiles(small) = (%q, %q, %v), want empty/nil", path, dir, err)
	}

	// 2. Large repo (> 1,500 entries across 20 directories + secret-shaped path) spills losslessly.
	fakeTok := "ghp_" + strings.Repeat("a", 36)
	large := make([]string, 0, 1801)
	for d := range 20 {
		for f := range 90 {
			large = append(large, fmt.Sprintf("svc-%02d/pkg/file_%03d.go", d, f))
		}
	}
	large = append(large, "secrets/"+fakeTok+"/creds.txt")

	// 2a. Without existing ContextDir: creates private 0700 /tmp/agy-ctx-* dir and 0400 fenced file.
	ly := layout.Layout{State: t.TempDir(), Work: t.TempDir()}
	a := &Agy{Layout: ly}
	inNoCtx := Input{
		ID:        "KW-BIG-1",
		Key:       "KW-BIG-1",
		Title:     "Enterprise monorepo",
		Body:      "Fix billing",
		repoFiles: large,
	}
	cleanup1, settings1, err := a.stageInputContext(&inNoCtx)
	if err != nil {
		t.Fatalf("stageInputContext(large, no ctx) = %v", err)
	}
	if inNoCtx.repoFilesPath == "" || inNoCtx.ContextDir != "" {
		t.Fatalf("unexpected staged paths: repoFilesPath=%q ContextDir=%q", inNoCtx.repoFilesPath, inNoCtx.ContextDir)
	}
	info, err := os.Lstat(inNoCtx.repoFilesPath)
	if err != nil {
		t.Fatalf("Lstat(staged) = %v", err)
	}
	if info.Mode().Perm() != stagedRepoFileMode {
		t.Fatalf("staged file mode = %o, want %o", info.Mode().Perm(), stagedRepoFileMode)
	}
	data, err := os.ReadFile(inNoCtx.repoFilesPath)
	if err != nil {
		t.Fatalf("ReadFile(staged) = %v", err)
	}
	stagedText := string(data)
	if !strings.HasPrefix(stagedText, "<<<REPO-FILES-") || !strings.Contains(stagedText, "svc-00/pkg/file_000.go") || !strings.Contains(stagedText, "svc-19/pkg/file_089.go") {
		t.Fatalf("staged file missing expected fences or boundary paths (len=%d)", len(stagedText))
	}
	if strings.Contains(stagedText, fakeTok) || !strings.Contains(stagedText, "1 credential-shaped path(s) withheld") {
		t.Fatalf("staged file leaked secret or missed withheld note")
	}
	if !strings.Contains(settings1, "read_file("+filepath.Dir(inNoCtx.repoFilesPath)+")") || !strings.Contains(settings1, "write_file(*)") || !strings.Contains(settings1, "command(*)") {
		t.Fatalf("unexpected ReadOnlySettingsWithDirs: %s", settings1)
	}
	msg := fencedMessage(inNoCtx, "plan", "FIXED")
	if !strings.Contains(msg, inNoCtx.repoFilesPath) || !strings.Contains(msg, "Total tracked files: 1800; 1 credential-shaped path(s) withheld") {
		t.Fatalf("fencedMessage missing staged pointer or total count:\n%s", msg)
	}
	for d := range 20 {
		wantDir := fmt.Sprintf("- svc-%02d/pkg (90)", d)
		if !strings.Contains(msg, wantDir) {
			t.Fatalf("overview missing directory %q (blind spot!):\n%s", wantDir, msg)
		}
	}
	if strings.Contains(msg, fakeTok) {
		t.Fatalf("fencedMessage leaked secret-shaped path")
	}
	stagedDir1 := filepath.Dir(inNoCtx.repoFilesPath)
	cleanup1()
	if _, statErr := os.Stat(stagedDir1); !os.IsNotExist(statErr) {
		t.Fatalf("cleanup1 did not remove %s: %v", stagedDir1, statErr)
	}

	// 2b. With existing ContextDir (hydrated attachments): reuses the same unified /tmp/agy-ctx-* dir.
	existingCtxDir, err := makeContextTempDir()
	if err != nil {
		t.Fatal(err)
	}
	aWithCtx := &Agy{
		Layout: ly,
		StageContext: func(string, ctxbundle.Bundle) (string, error) {
			return existingCtxDir, nil
		},
	}
	inWithCtx := Input{
		ID:    "KW-BIG-2",
		Key:   "KW-BIG-2",
		Title: "Monorepo with attachments",
		Body:  "See log",
		Context: &ctxbundle.Bundle{
			Version:     1,
			RecordID:    "KW-BIG-2",
			Attachments: []ctxbundle.Attachment{{Name: "aaaaaaaaaaaa-app.log", Kind: "text", SHA256: strings.Repeat("a", 64)}},
		},
		repoFiles: large,
	}
	cleanup2, settings2, err := aWithCtx.stageInputContext(&inWithCtx)
	if err != nil {
		t.Fatalf("stageInputContext(large, with ctx) = %v", err)
	}
	if filepath.Dir(inWithCtx.repoFilesPath) != existingCtxDir || inWithCtx.ContextDir != existingCtxDir {
		t.Fatalf("expected repo-tracked-files.txt inside unified ContextDir %q, got %q", existingCtxDir, inWithCtx.repoFilesPath)
	}
	if !strings.Contains(settings2, "read_file("+existingCtxDir+")") {
		t.Fatalf("settings2 missing unified ContextDir read_file rule: %s", settings2)
	}
	cleanup2()
	if _, statErr := os.Stat(existingCtxDir); !os.IsNotExist(statErr) {
		t.Fatalf("cleanup2 did not remove unified ContextDir %s: %v", existingCtxDir, statErr)
	}

	// 3. routeNoTools=true never stages a file and never emits a read_file pointer.
	inRouteNoTools := Input{
		ID:           "KW-ROUTE",
		Key:          "KW-ROUTE",
		Title:        "Route",
		Body:         "Body",
		repoFiles:    large,
		routeNoTools: true,
	}
	cleanup3, _, err := a.stageInputContext(&inRouteNoTools)
	if err != nil {
		t.Fatalf("stageInputContext(routeNoTools) = %v", err)
	}
	defer cleanup3()
	if inRouteNoTools.repoFilesPath != "" {
		t.Fatalf("routeNoTools must not stage repoFilesPath, got %q", inRouteNoTools.repoFilesPath)
	}
	routeMsg := fencedMessage(inRouteNoTools, "route", "FIXED")
	if strings.Contains(routeMsg, "read_file") || strings.Contains(routeMsg, repoTrackedFilesName) {
		t.Fatalf("routeNoTools prompt must not emit read_file pointers:\n%s", routeMsg)
	}

	// 4. Symlink (with or without trailing slash), relative, and non-private dirs are never reused.
	realTarget := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "link-ctx")
	if err := os.Symlink(realTarget, linkDir); err != nil {
		t.Fatal(err)
	}
	for _, badDir := range []string{linkDir, linkDir + "/", ".", "/"} {
		symPath, symCreated, err := stageTrackedFiles(badDir, large, maxRepoFileTreeEntries, maxRepoFileTreeBytes)
		if err != nil || symCreated == "" || filepath.Dir(symPath) == realTarget {
			t.Fatalf("stageTrackedFiles(%q) = (%q, %q, %v); must create fresh private temp dir", badDir, symPath, symCreated, err)
		}
		_ = os.RemoveAll(symCreated)
	}
	pubDir := t.TempDir()
	if err := os.Chmod(pubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pubPath, pubCreated, err := stageTrackedFiles(pubDir, large, maxRepoFileTreeEntries, maxRepoFileTreeBytes)
	if err != nil || pubCreated == "" || filepath.Dir(pubPath) == pubDir {
		t.Fatalf("stageTrackedFiles(0755 dir) = (%q, %q, %v); must reject group/world accessible dir", pubPath, pubCreated, err)
	}
	_ = os.RemoveAll(pubCreated)

	// 5. Tight maxBytes in formatTrackedFilesOverview preserves header, +N more tail, and avoids dangling heading.
	clean, _ := filterTrackedFiles(large)
	tight := formatTrackedFilesOverview(clean, 1, "/tmp/agy-ctx-x/repo-tracked-files.txt", 260)
	if len(tight) > 260 || !strings.Contains(tight, "/tmp/agy-ctx-x/repo-tracked-files.txt") || !strings.Contains(tight, "more directories") {
		t.Fatalf("formatTrackedFilesOverview(tight len=%d) = %q", len(tight), tight)
	}
	// Just enough space for header + heading, not enough for a line or tail -> no dangling heading.
	headerOnly := fmt.Sprintf("Total tracked files: %d\nComplete untruncated list staged read-only at: %s", len(clean), "/tmp/agy-ctx-x/repo-tracked-files.txt")
	noDangle := formatTrackedFilesOverview(clean, 0, "/tmp/agy-ctx-x/repo-tracked-files.txt", len(headerOnly)+40)
	if strings.Contains(noDangle, "Directory overview (file counts):") {
		t.Fatalf("formatTrackedFilesOverview emitted dangling heading:\n%s", noDangle)
	}
	tinyHeader := formatTrackedFilesOverview(clean, 0, "/tmp/agy-ctx-x/repo-tracked-files.txt", 40)
	if len(tinyHeader) > 40 {
		t.Fatalf("formatTrackedFilesOverview(tinyHeader len=%d) = %q", len(tinyHeader), tinyHeader)
	}

	// 6. URLUserinfo withheld, cross-line base64 key redacted, usedStage=false when inline fits, and routeNoTools ignores pre-set repoFilesPath.
	uiFiltered, uiWithheld := filterTrackedFiles([]string{"https://alice:secret@example.com/a.go", "ok/main.go"})
	if uiWithheld != 1 || len(uiFiltered) != 1 || uiFiltered[0] != "ok/main.go" {
		t.Fatalf("URLUserinfo filter = (%v, %d), want ([ok/main.go], 1)", uiFiltered, uiWithheld)
	}
	crossLine := []string{"MHcCAQEEI/part1", "ABCDEFGHIJ/part2", "KLMNOPQRST/part3"}
	crossInline, used := formatTrackedFilesWithStage(crossLine, maxRepoFileTreeEntries, maxRepoFileTreeBytes, "/tmp/ignored")
	if used || strings.Contains(crossInline, "MHcCAQEEI/part1") {
		t.Fatalf("expected inline usedStage=false and cross-line redaction, got used=%v body=%q", used, crossInline)
	}
	crossStagedPath, crossStagedDir, err := stageTrackedFiles("", crossLine, 1, 1024)
	if err != nil || crossStagedPath == "" {
		t.Fatalf("stageTrackedFiles(crossLine) = (%q, %q, %v)", crossStagedPath, crossStagedDir, err)
	}
	crossStagedRaw, err := os.ReadFile(crossStagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(crossStagedRaw), "MHcCAQEEI/part1") {
		t.Fatalf("staged cross-line file leaked base64 key:\n%s", string(crossStagedRaw))
	}
	_ = os.RemoveAll(crossStagedDir)
	if crossBounded := formatBoundedInlineTrackedFiles(crossLine, 0, 2, 1024); strings.Contains(crossBounded, "MHcCAQEEI/part1") {
		t.Fatalf("bounded cross-line output leaked base64 key:\n%s", crossBounded)
	}
	inInlineWithPath := Input{ID: "KW-IN", Key: "KW-IN", Title: "Small", Body: "Body", repoFiles: small, repoFilesPath: "/tmp/should-not-trigger"}
	if msgIn := fencedMessage(inInlineWithPath, "plan", "FIXED"); strings.Contains(msgIn, "/tmp/should-not-trigger") {
		t.Fatalf("inline repo should not render staged header:\n%s", msgIn)
	}
	inRoutePreset := Input{ID: "KW-R", Key: "KW-R", Title: "Route", Body: "Body", repoFiles: large, repoFilesPath: "/tmp/preset", routeNoTools: true}
	if msgR := fencedMessage(inRoutePreset, "route", "FIXED"); strings.Contains(msgR, "/tmp/preset") {
		t.Fatalf("routeNoTools must ignore pre-set repoFilesPath:\n%s", msgR)
	}

	// 7. Empty/secret-only lists and existing-file collision fail closed cleanly.
	if p, d, err := stageTrackedFiles("", nil, maxRepoFileTreeEntries, maxRepoFileTreeBytes); err != nil || p != "" || d != "" {
		t.Fatalf("stageTrackedFiles(nil) = (%q, %q, %v)", p, d, err)
	}
	if p, d, err := stageTrackedFiles("", []string{"secrets/" + fakeTok + "/a.txt"}, maxRepoFileTreeEntries, maxRepoFileTreeBytes); err != nil || p != "" || d != "" {
		t.Fatalf("stageTrackedFiles(secret-only) = (%q, %q, %v)", p, d, err)
	}
	collideDir := t.TempDir()
	if err := os.Chmod(collideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(collideDir, repoTrackedFilesName), []byte("exists"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := stageTrackedFiles(collideDir, large, maxRepoFileTreeEntries, maxRepoFileTreeBytes); err == nil {
		t.Fatal("expected stageTrackedFiles collision error when repo-tracked-files.txt already exists")
	}
	aCollide := &Agy{
		Layout:       ly,
		StageContext: func(string, ctxbundle.Bundle) (string, error) { return collideDir, nil },
	}
	inCollide := inWithCtx
	if _, _, err := aCollide.stageInputContext(&inCollide); err == nil || !strings.Contains(err.Error(), "stage tracked files") {
		t.Fatalf("stageInputContext(collision) = %v, want stage tracked files error", err)
	}
	if firstErr(nil, os.ErrExist) != os.ErrExist {
		t.Fatal("firstErr did not return first non-nil error")
	}
	if _, fits := inlineTrackedFiles([]string{"a.go"}, 1, 10, 12); fits {
		t.Fatal("expected inlineTrackedFiles to overflow when withheld note pushes past maxBytes")
	}
	if err := writeExclusiveReadOnlyInDir(filepath.Join(t.TempDir(), "missing"), repoTrackedFilesName, "x"); err == nil {
		t.Fatal("expected writeExclusiveReadOnlyInDir to fail on missing dir")
	}
	if emptyOv := formatTrackedFilesOverview(nil, 0, "/tmp/agy-ctx-x/repo-tracked-files.txt", 256); !strings.Contains(emptyOv, "Total tracked files: 0") {
		t.Fatalf("formatTrackedFilesOverview(nil) = %q", emptyOv)
	}
	if zeroShown := formatBoundedInlineTrackedFiles([]string{strings.Repeat("a", 80)}, 0, 5, 40); !strings.Contains(zeroShown, "0 of 1 tracked files") {
		t.Fatalf("formatBoundedInlineTrackedFiles(zeroShown) = %q", zeroShown)
	}
}
