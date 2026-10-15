package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAProgramIsFoundOnThePathOrSaysHowToGetIt(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if r := Program("agy", "install agy", false); r.Status != OK || r.Detail != filepath.Join(bin, "agy") {
		t.Fatalf("Program(agy) = %+v", r)
	}
	if r := Program("coderabbit", "install it", false); r.Status != Fail || r.Fix != "install it" {
		t.Fatalf("Program(coderabbit) = %+v; a missing program fails, with its fix", r)
	}
	if r := Program("terminal-notifier", "brew install terminal-notifier", true); r.Status != Warn {
		t.Fatalf("Program(terminal-notifier) = %+v; an optional one only warns", r)
	}
}

func settings(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAgyMayWriteTheWorkRootAndRunTheAllowedChecksAlone(t *testing.T) {
	const work = "/Users/me/.agy-sdlc/work"
	okf := [][]string{{"npm", "run", "okf"}}
	documented := `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"]}}`
	if got := AgyPermissions(settings(t, documented), work, okf); len(got) != 1 || got[0].Status != OK {
		t.Fatalf("the documented settings = %+v", got)
	}
	for name, c := range map[string]struct {
		body   string
		status Status
		says   string
	}{
		"no write rule":             {`{"permissions":{"allow":["command(regex:^npm run okf$)"]}}`, Fail, "may not write the work root"},
		"a write rule above it":     {`{"permissions":{"allow":["write_file(/Users/me/)","write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"]}}`, Fail, "beyond the work root"},
		"a git rule":                {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","command(regex:^git diff$)"]}}`, Fail, "may run git"},
		"a check it can't run":      {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)"]}}`, Fail, "isn't allowed"},
		"a command nobody lists":    {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","command(regex:^make$)"]}}`, Warn, "no repo config lets it"},
		"a trusted workspace":       {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"]},"trustedWorkspaces":["/Users/me"]}`, Fail, "trusted workspace"},
		"settings that aren't JSON": {`{`, Fail, "isn't JSON"},
	} {
		got := AgyPermissions(settings(t, c.body), work, okf)
		found := false
		for _, r := range got {
			found = found || (r.Status == c.status && strings.Contains(r.Detail, c.says) && r.Fix != "")
		}
		if !found {
			t.Errorf("%s: %+v; want a %s saying %q, with a fix", name, got, c.status, c.says)
		}
	}
	// A command whose name holds "git" isn't git.
	digits := `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run digits$)"]}}`
	if got := AgyPermissions(settings(t, digits), work, [][]string{{"npm", "run", "digits"}}); len(got) != 1 || got[0].Status != OK {
		t.Errorf("npm run digits = %+v", got)
	}
	if got := AgyPermissions(filepath.Join(t.TempDir(), "missing.json"), work, okf); len(got) != 1 || got[0].Status != Fail {
		t.Errorf("missing settings = %+v", got)
	}
}

func TestTheFrameworksFoldersArePrivate(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := Private(dir); r.Status != OK {
		t.Fatalf("Private(700) = %+v", r)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if r := Private(dir); r.Status != Warn || !strings.Contains(r.Fix, "chmod 700") || r.Name != "folder" {
		t.Fatalf("Private(755) = %+v", r)
	}
	if r := Private(filepath.Join(dir, "missing")); r.Status != OK {
		t.Fatalf("Private(missing) = %+v; it will be made private", r)
	}
	if !Failed([]Result{{Status: OK}, {Status: Fail}}) || Failed([]Result{{Status: Warn}}) {
		t.Fatal("Failed() counts fails alone")
	}
}
