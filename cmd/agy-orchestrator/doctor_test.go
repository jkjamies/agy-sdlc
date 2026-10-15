package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/doctor"
)

func TestInitMakesTheFoldersAndFirstConfigsAndKeepsWhatIsThere(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := []string{"--config", "../../config/repos"}
	if code, err := initCmd(base); code != 1 || err == nil || !strings.Contains(err.Error(), "--client-id") {
		t.Fatalf("initCmd() = %d, %v; with no App config it needs the App's client ID and the owner", code, err)
	}
	root := filepath.Join(home, ".agy-sdlc")
	for _, dir := range []string{root, filepath.Join(root, "secrets"), filepath.Join(root, "orchestrator"), filepath.Join(root, "state"), filepath.Join(root, "queue"), filepath.Join(root, "work")} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v; want a private folder", dir, info, err)
		}
	}
	for _, bad := range [][]string{
		{"--client-id", "Iv23liTEST", "--owner", "not a login"},
		{"--client-id", "Iv23 li", "--owner", "jkjamies"},
		{"--client-id", "Iv23liTEST", "--owner", "jkjamies", "--repo", "no-such-repo"},
	} {
		if code, err := initCmd(append(base, bad...)); code != 1 || err == nil {
			t.Errorf("initCmd(%q) = %d, %v; want a refusal", bad, code, err)
		}
	}
	// Each refusal came before anything was written.
	if _, err := os.Stat(filepath.Join(root, "github-app.json")); !os.IsNotExist(err) {
		t.Fatalf("a refused init left an App config: %v", err)
	}
	if code, err := initCmd(append(base, "--client-id", "Iv23liTEST", "--owner", "jkjamies", "--repo", "kodalitywasm")); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	var ac struct {
		ClientID   string   `json:"client_id"`
		Owner      string   `json:"owner"`
		ReviewBots []string `json:"review_bots"`
	}
	b, err := os.ReadFile(filepath.Join(root, "github-app.json"))
	if err != nil || json.Unmarshal(b, &ac) != nil || ac.ClientID != "Iv23liTEST" || ac.Owner != "jkjamies" || len(ac.ReviewBots) != 1 {
		t.Fatalf("App config = %s, %v", b, err)
	}
	if c, err := loadConfig(filepath.Join(root, "orchestrator.json")); err != nil || len(c.GitHub) != 1 || c.GitHub[0].Repo != "kodalitywasm" {
		t.Fatalf("orchestrator config = %+v, %v", c, err)
	}
	for _, f := range []string{"github-app.json", "orchestrator.json"} {
		if info, err := os.Stat(filepath.Join(root, f)); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v; want it readable by its owner alone", f, info, err)
		}
	}
	// Again, with other answers: what is there stays.
	if code, err := initCmd(append(base, "--client-id", "Iv23liOTHER", "--owner", "someone")); code != 0 || err != nil {
		t.Fatalf("initCmd() again = %d, %v", code, err)
	}
	if again, _ := os.ReadFile(filepath.Join(root, "github-app.json")); !bytes.Equal(again, b) {
		t.Fatalf("App config = %s; init must keep the one there", again)
	}
}

func TestDoctorSaysWhatIsMissingAndHowToFixIt(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git here")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	// Only git on the path: agy and CodeRabbit aren't installed.
	bin := t.TempDir()
	if err := os.Symlink(gitPath, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	// A repo whose remote is a local repository, so nothing reaches the network.
	src := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"-c", "user.name=t", "-c", "user.email=t@e", "commit", "-q", "--allow-empty", "-m", "base"}} {
		cmd := exec.Command(gitPath, args...)
		cmd.Dir, cmd.Env = src, []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=" + home}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	configs := t.TempDir()
	repo, _ := json.Marshal(map[string]any{"name": "demo", "clone_url": "file://" + src, "base_branch": "main",
		"checks": []map[string]any{{"name": "t", "command": []string{"/bin/true"}, "agent_may_run": true}}, "blocking_severities": []string{"critical"}})
	if err := os.WriteFile(filepath.Join(configs, "demo.json"), repo, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, err := initCmd([]string{"--config", configs, "--client-id", "Iv23liTEST", "--owner", "jkjamies", "--repo", "demo"}); code != 0 || err != nil {
		t.Fatalf("initCmd() = %d, %v", code, err)
	}
	_, e := newFlags("doctor")
	e.configDir = configs
	results := e.doctor(context.Background(), filepath.Join(home, ".agy-sdlc", "work"), filepath.Join(home, "missing-settings.json"))
	byName := map[string]doctor.Result{}
	for _, r := range results {
		if prev, seen := byName[r.Name]; !seen || prev.Status == doctor.OK {
			byName[r.Name] = r
		}
	}
	for name, want := range map[string]doctor.Status{
		"git": doctor.OK, "agy": doctor.Fail, "coderabbit": doctor.Fail, "App config": doctor.OK, "GitHub login": doctor.Fail,
		"orchestrator config": doctor.OK, "repo demo": doctor.OK, "agy permissions": doctor.Fail, "folder": doctor.OK,
	} {
		if got := byName[name]; got.Status != want || (want == doctor.Fail && got.Fix == "") {
			t.Errorf("%s = %+v; want %s, and a fix for a fail", name, got, want)
		}
	}
	if !doctor.Failed(results) {
		t.Fatal("Failed() = false with agy missing")
	}
	var out bytes.Buffer
	report(&out, results)
	if !strings.Contains(out.String(), "fail  agy") || !strings.Contains(out.String(), "      fix: agy-orchestrator login") {
		t.Fatalf("report:\n%s", out.String())
	}
}
