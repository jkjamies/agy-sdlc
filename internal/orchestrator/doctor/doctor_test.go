package doctor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	const work, root = "/Users/me/.agy-sdlc/work", "/Users/me/.agy-sdlc"
	okf := [][]string{{"npm", "run", "okf"}}
	documented := `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"],"deny":["mcp(*)"]}}`
	if got := AgyPermissions(settings(t, documented), work, root, okf); len(got) != 1 || got[0].Status != OK {
		t.Fatalf("the documented settings = %+v", got)
	}
	for name, c := range map[string]struct {
		body   string
		status Status
		says   string
	}{
		"no write rule":             {`{"permissions":{"allow":["command(regex:^npm run okf$)"],"deny":["mcp(*)"]}}`, Fail, "may not write the work root"},
		"a write rule above it":     {`{"permissions":{"allow":["write_file(/Users/me/)","write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"],"deny":["mcp(*)"]}}`, Fail, "beyond the work root"},
		"a git rule":                {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","command(regex:^git status$)"],"deny":["mcp(*)"]}}`, Fail, "more than the checks"},
		"a check it can't run":      {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)"],"deny":["mcp(*)"]}}`, Fail, "isn't allowed"},
		"no mcp deny rule":          {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"]}}`, Fail, "does not deny MCP tools"},
		"an mcp allow rule":         {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","mcp(*)"],"deny":["mcp(*)"]}}`, Fail, "may call MCP tools"},
		"a command nobody lists":    {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","command(regex:^make$)"],"deny":["mcp(*)"]}}`, Warn, "no repo config lets it"},
		"a trusted workspace":       {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"],"deny":["mcp(*)"]},"trustedWorkspaces":["/Users/me"]}`, Fail, "trusted workspace"},
		"settings that aren't JSON": {`{`, Fail, "isn't JSON"},
	} {
		got := AgyPermissions(settings(t, c.body), work, root, okf)
		found := false
		for _, r := range got {
			found = found || (r.Status == c.status && strings.Contains(r.Detail, c.says) && r.Fix != "")
		}
		if !found {
			t.Errorf("%s: %+v; want a %s saying %q, with a fix", name, got, c.status, c.says)
		}
	}
	// A command whose name holds "git" isn't git.
	digits := `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run digits$)"],"deny":["mcp(*)"]}}`
	if got := AgyPermissions(settings(t, digits), work, root, [][]string{{"npm", "run", "digits"}}); len(got) != 1 || got[0].Status != OK {
		t.Errorf("npm run digits = %+v", got)
	}
	if got := AgyPermissions(filepath.Join(t.TempDir(), "missing.json"), work, root, okf); len(got) != 1 || got[0].Status != Fail {
		t.Errorf("missing settings = %+v", got)
	}
}

func TestARuleThatLetsAgyRunMoreThanTheChecksFails(t *testing.T) {
	const work, root = "/Users/me/.agy-sdlc/work", "/Users/me/.agy-sdlc"
	for _, rule := range []string{
		`command(regex:.*)`, `command(*)`, `command()`, `command(regex:^(npm test|git push.*)$)`, `command(regex:^/usr/bin/git .*$)`,
		`command(regex:^env git .*$)`, `command(regex:^\s*git .*$)`, `command(regex:^[g]it .*$)`, `command(git push)`,
		`command(regex:^sh -c .*$)`, `command(regex:^bash -c npm test || true$)`,
		// A check with whatever is chained to it, in case agy hands the line
		// to a shell, and a regex Go can't read, so can't judge.
		`command(regex:^npm run okf.*$)`, `command(npm run okf)`, `command(regex:^(?!git).*$)`,
	} {
		body := `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)",` + strconvQuote(`command(regex:^npm run okf$)`) + `,` + strconvQuote(rule) + `],"deny":["mcp(*)"]}}`
		got := AgyPermissions(settings(t, body), work, root, [][]string{{"npm", "run", "okf"}})
		failed := false
		for _, r := range got {
			failed = failed || (r.Status == Fail && strings.Contains(r.Detail, "more than the checks"))
		}
		if !failed {
			t.Errorf("%s = %+v; want it to fail", rule, got)
		}
	}
	// A tool doctor doesn't know warns, rather than pass or fail as git.
	for _, rule := range []string{"github_create_issue(*)", "edit_file(/)", "run_shell_command(*)"} {
		got := AgyPermissions(settings(t, `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)",`+strconvQuote(rule)+`],"deny":["mcp(*)"]}}`), work, root, nil)
		if len(got) != 1 || got[0].Status != Warn || !strings.Contains(got[0].Detail, "doesn't know") {
			t.Errorf("%s = %+v; want a warning", rule, got)
		}
	}
}

func TestTheRulesForChecksAreTakenLiterally(t *testing.T) {
	for argv, want := range map[string]string{
		"npm run okf":              `command(regex:^npm run okf$)`,
		"bash -c npm test || true": `command(regex:^bash -c npm test \|\| true$)`,
		"npm run (unit|lint)":      `command(regex:^npm run \(unit\|lint\)$)`,
	} {
		if got := CommandRule(strings.Fields(argv)); got != want {
			t.Errorf("CommandRule(%s) = %s, want %s", argv, got, want)
		}
	}
}

func TestATrustedWorkspaceIsJudgedByWhatItHolds(t *testing.T) {
	home, _ := os.UserHomeDir()
	const work, root = "/Users/me/agy-work", "/Users/me/.agy-sdlc"
	for ws, bad := range map[string]bool{
		"/": true, "/Users/me": true, "/Users/me/.agy-sdlc/state": true, "/Users/me/agy-work": true,
		"/Users/me/projects/blog": false, "/Users/me/agy-workshop": false,
	} {
		got := AgyPermissions(settings(t, `{"permissions":{"allow":["write_file(/Users/me/agy-work/)"],"deny":["mcp(*)"]},"trustedWorkspaces":[`+strconvQuote(ws)+`]}`), work, root, nil)
		failed := len(got) != 1 || got[0].Status != OK
		if failed != bad {
			t.Errorf("trusted workspace %s = %+v; want it to fail: %v", ws, got, bad)
		}
	}
	// ~/ is the home folder, as agy reads it.
	got := AgyPermissions(settings(t, `{"permissions":{"allow":["write_file(`+home+`/w/)"],"deny":["mcp(*)"]},"trustedWorkspaces":["~/"]}`), home+"/w", home+"/.agy-sdlc", nil)
	if len(got) == 1 && got[0].Status == OK {
		t.Errorf("a trusted ~/ = %+v; it holds everything of the owner's", got)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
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
	// A link sends what goes there elsewhere, however private its target.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if r := Private(link); r.Status != Fail || !strings.Contains(r.Detail, "link") {
		t.Fatalf("Private(link) = %+v", r)
	}
	// A pipe in place of agy's settings is refused, not read forever.
	pipe := filepath.Join(t.TempDir(), "settings.json")
	if err := syscallMkfifo(pipe); err == nil {
		if got := AgyPermissions(pipe, "/w", "/r", nil); len(got) != 1 || got[0].Status != Fail {
			t.Fatalf("settings in a pipe = %+v", got)
		}
	}
	if !Failed([]Result{{Status: OK}, {Status: Fail}}) || Failed([]Result{{Status: Warn}}) {
		t.Fatal("Failed() counts fails alone")
	}
	if got := AgySettings("/Users/me"); !strings.HasSuffix(got, "settings.json") {
		t.Fatalf("AgySettings() = %q", got)
	}
}

func syscallMkfifo(path string) error { return syscall.Mkfifo(path, 0o600) }
