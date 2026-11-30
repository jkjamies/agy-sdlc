package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/hydrator"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

func TestHydratorCommandStatusSetAndReset(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if code, err := initCmd([]string{"--client-id", "Iv23liTEST", "--owner", "jkjamies"}); code != 0 || err != nil {
		t.Fatalf("init = %d, %v", code, err)
	}
	orchPath := filepath.Join(home, ".agy-sdlc", "orchestrator.json")

	if code, err := hydratorCmd([]string{"status"}); code != 0 || err != nil {
		t.Fatalf("hydrator status = %d, %v", code, err)
	}
	if code, err := hydratorCmd([]string{"bogus"}); code == 0 || err == nil {
		t.Fatalf("hydrator bogus = %d, %v; want error", code, err)
	}
	if code, err := hydratorCmd([]string{"set"}); code == 0 || err == nil {
		t.Fatalf("hydrator set (no flags) = %d, %v; want error", code, err)
	}
	if code, err := hydratorCmd([]string{"set", "--max-file-mb", "9999"}); code == 0 || err == nil {
		t.Fatalf("hydrator set (invalid max-file-mb) = %d, %v; want error", code, err)
	}
	if code, err := hydratorCmd([]string{"set", "--jira-comments", "maybe"}); code == 0 || err == nil {
		t.Fatalf("hydrator set (invalid on/off) = %d, %v; want error", code, err)
	}

	setArgs := []string{
		"set",
		"--jira-attachments=off",
		"--github-images=off",
		"--max-file-mb", "20",
		"--max-total-mb", "100",
		"--max-files", "12",
	}
	if code, err := hydratorCmd(setArgs); code != 0 || err != nil {
		t.Fatalf("hydrator set = %d, %v", code, err)
	}
	cfg, err := loadConfig(orchPath)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	hc := cfg.hydratorConfig()
	if !hc.NativeEnabled() || hc.JiraAttachmentsEnabled() || hc.GitHubImagesEnabled() || !hc.JiraCommentsEnabled() {
		t.Fatalf("unexpected toggles: %+v", hc)
	}
	if hc.Limits.MaxFileMB != 20 || hc.Limits.MaxTotalMB != 100 || hc.Limits.MaxFiles != 12 {
		t.Fatalf("unexpected limits: %+v", hc.Limits)
	}

	// Resetting every changed option back to defaults removes the "hydrator" block.
	resetArgs := []string{
		"set",
		"--native=on",
		"--jira-attachments=on",
		"--github-images=on",
		"--max-file-mb", "0",
		"--max-total-mb", "0",
		"--max-files", "0",
	}
	if code, err := hydratorCmd(resetArgs); code != 0 || err != nil {
		t.Fatalf("hydrator reset = %d, %v", code, err)
	}
	raw, err := os.ReadFile(orchPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"hydrator"`) {
		t.Fatalf("orchestrator.json still contains hydrator after reset:\n%s", raw)
	}
}

func TestLiveHydratorAndLoadCachedContext(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	orchPath := filepath.Join(dir, "orchestrator.json")
	if err := os.WriteFile(orchPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := hydrator.Store{Root: filepath.Join(dir, "context")}
	loader := loadCachedContext(st)
	if b, err := loader("KW-12"); err != nil || b != nil {
		t.Fatalf("loadCachedContext(missing) = (%+v, %v), want (nil, nil)", b, err)
	}
	want := ctxbundle.Bundle{
		Version:  1,
		RecordID: "KW-12",
		Items:    []ctxbundle.Item{{ID: "c1", Kind: "comment", Body: "hello"}},
	}
	if err := st.Save("KW-12", want); err != nil {
		t.Fatal(err)
	}
	got, err := loader("KW-12")
	if err != nil || got == nil || len(got.Items) != 1 || got.Items[0].ID != "c1" {
		t.Fatalf("loadCachedContext(present) = (%+v, %v)", got, err)
	}

	h := liveHydrator(orchPath, config{}, st)
	if b, err := h(context.Background(), store.Record{ID: "KW-12", Source: "missing"}, []tickets.Source{}); err == nil || b != nil {
		t.Fatalf("liveHydrator(missing source) = (%+v, %v), want error", b, err)
	}
}
