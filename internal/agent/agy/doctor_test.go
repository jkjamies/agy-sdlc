package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
)

func writeSettingsFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestPermissionsAndDoctorChecks(t *testing.T) {
	const work, root = "/Users/me/.agy-sdlc/work", "/Users/me/.agy-sdlc"
	okf := [][]string{{"npm", "run", "okf"}}
	documented := `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"],"deny":["mcp(*)"]}}`
	settingsFile := writeSettingsFile(t, documented)
	if got := Permissions(settingsFile, work, root, okf); len(got) != 1 || got[0].Status != agentrt.CheckOK {
		t.Fatalf("the documented settings = %+v", got)
	}

	// DoctorChecks checks both binary presence on PATH and permissions.
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	missingBin := DoctorChecks(settingsFile, work, root, okf)
	if len(missingBin) != 2 || missingBin[0].Name != "agy" || missingBin[0].Status != agentrt.CheckFail || missingBin[1].Status != agentrt.CheckOK {
		t.Fatalf("DoctorChecks(missing bin) = %+v", missingBin)
	}
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	foundBin := DoctorChecks(settingsFile, work, root, okf)
	if len(foundBin) != 2 || foundBin[0].Status != agentrt.CheckOK || foundBin[1].Status != agentrt.CheckOK {
		t.Fatalf("DoctorChecks(found bin) = %+v", foundBin)
	}

	for name, c := range map[string]struct {
		body   string
		status agentrt.CheckStatus
		says   string
	}{
		"no write rule":             {`{"permissions":{"allow":["command(regex:^npm run okf$)"],"deny":["mcp(*)"]}}`, agentrt.CheckFail, "may not write the work root"},
		"a write rule above it":     {`{"permissions":{"allow":["write_file(/Users/me/)","write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"],"deny":["mcp(*)"]}}`, agentrt.CheckFail, "beyond the work root"},
		"a git rule":                {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","command(regex:^git status$)"],"deny":["mcp(*)"]}}`, agentrt.CheckFail, "more than the checks"},
		"a check it can't run":      {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)"],"deny":["mcp(*)"]}}`, agentrt.CheckFail, "isn't allowed"},
		"no mcp deny rule":          {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"]}}`, agentrt.CheckFail, "does not deny MCP tools"},
		"an mcp allow rule":         {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","mcp(*)"],"deny":["mcp(*)"]}}`, agentrt.CheckFail, "may call MCP tools"},
		"a command nobody lists":    {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","command(regex:^make$)"],"deny":["mcp(*)"]}}`, agentrt.CheckWarn, "no repo config lets it"},
		"prefix command no probe":   {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)","command(make)"],"deny":["mcp(*)"]}}`, agentrt.CheckWarn, "no repo config lets it"},
		"a trusted workspace":       {`{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run okf$)"],"deny":["mcp(*)"]},"trustedWorkspaces":["/Users/me"]}`, agentrt.CheckFail, "trusted workspace"},
		"settings that aren't JSON": {`{`, agentrt.CheckFail, "isn't JSON"},
	} {
		got := Permissions(writeSettingsFile(t, c.body), work, root, okf)
		found := false
		for _, r := range got {
			found = found || (r.Status == c.status && strings.Contains(r.Detail, c.says) && r.Fix != "")
		}
		if !found {
			t.Errorf("%s: %+v; want a %s saying %q, with a fix", name, got, c.status, c.says)
		}
	}
	digits := `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)","command(regex:^npm run digits$)"],"deny":["mcp(*)"]}}`
	if got := Permissions(writeSettingsFile(t, digits), work, root, [][]string{{"npm", "run", "digits"}}); len(got) != 1 || got[0].Status != agentrt.CheckOK {
		t.Errorf("npm run digits = %+v", got)
	}
	if got := Permissions(filepath.Join(t.TempDir(), "missing.json"), work, root, okf); len(got) != 1 || got[0].Status != agentrt.CheckFail {
		t.Errorf("missing settings = %+v", got)
	}
	// Non-regular file (FIFO) is refused.
	pipe := filepath.Join(t.TempDir(), "settings.json")
	if err := syscall.Mkfifo(pipe, 0o600); err == nil {
		if got := Permissions(pipe, "/w", "/r", nil); len(got) != 1 || got[0].Status != agentrt.CheckFail {
			t.Fatalf("settings in a pipe = %+v", got)
		}
	}
	if got := SettingsPath("/Users/me"); !strings.HasSuffix(got, "settings.json") {
		t.Fatalf("SettingsPath() = %q", got)
	}
	if foldPathFor("darwin", "/Users/Me") != "/users/me" || foldPathFor("linux", "/Users/Me") != "/Users/Me" {
		t.Fatal("foldPathFor() unexpected")
	}
}

func TestRulesThatLetAgyRunMoreThanChecksFail(t *testing.T) {
	const work, root = "/Users/me/.agy-sdlc/work", "/Users/me/.agy-sdlc"
	for _, rule := range []string{
		`command(regex:.*)`, `command(*)`, `command()`, `command(regex:^(npm test|git push.*)$)`, `command(regex:^/usr/bin/git .*$)`,
		`command(regex:^env git .*$)`, `command(regex:^\s*git .*$)`, `command(regex:^[g]it .*$)`, `command(git push)`,
		`command(regex:^sh -c .*$)`, `command(regex:^bash -c npm test || true$)`,
		`command(regex:^npm run okf.*$)`, `command(npm run okf)`, `command(regex:^(?!git).*$)`,
	} {
		body := `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)",` + quoteJSON(`command(regex:^npm run okf$)`) + `,` + quoteJSON(rule) + `],"deny":["mcp(*)"]}}`
		got := Permissions(writeSettingsFile(t, body), work, root, [][]string{{"npm", "run", "okf"}})
		failed := false
		for _, r := range got {
			failed = failed || (r.Status == agentrt.CheckFail && strings.Contains(r.Detail, "more than the checks"))
		}
		if !failed {
			t.Errorf("%s = %+v; want it to fail", rule, got)
		}
	}
	for _, rule := range []string{"github_create_issue(*)", "edit_file(/)", "run_shell_command(*)"} {
		got := Permissions(writeSettingsFile(t, `{"permissions":{"allow":["write_file(/Users/me/.agy-sdlc/work/)",`+quoteJSON(rule)+`],"deny":["mcp(*)"]}}`), work, root, nil)
		if len(got) != 1 || got[0].Status != agentrt.CheckWarn || !strings.Contains(got[0].Detail, "doesn't know") {
			t.Errorf("%s = %+v; want a warning", rule, got)
		}
	}
	for argv, want := range map[string]string{
		"npm run okf":              `command(regex:^npm run okf$)`,
		"bash -c npm test || true": `command(regex:^bash -c npm test \|\| true$)`,
		"npm run (unit|lint)":      `command(regex:^npm run \(unit\|lint\)$)`,
	} {
		if got := CommandRule(strings.Fields(argv)); got != want {
			t.Errorf("CommandRule(%s) = %s, want %s", argv, got, want)
		}
	}
	home, _ := os.UserHomeDir()
	for ws, bad := range map[string]bool{
		"/": true, "/Users/me": true, "/Users/me/.agy-sdlc/state": true, "/Users/me/agy-work": true,
		"/Users/me/projects/blog": false, "/Users/me/agy-workshop": false,
	} {
		got := Permissions(writeSettingsFile(t, `{"permissions":{"allow":["write_file(/Users/me/agy-work/)"],"deny":["mcp(*)"]},"trustedWorkspaces":[`+quoteJSON(ws)+`]}`), "/Users/me/agy-work", "/Users/me/.agy-sdlc", nil)
		failed := len(got) != 1 || got[0].Status != agentrt.CheckOK
		if failed != bad {
			t.Errorf("trusted workspace %s = %+v; want it to fail: %v", ws, got, bad)
		}
	}
	got := Permissions(writeSettingsFile(t, `{"permissions":{"allow":["write_file(`+home+`/w/)"],"deny":["mcp(*)"]},"trustedWorkspaces":["~/"]}`), home+"/w", home+"/.agy-sdlc", nil)
	if len(got) == 1 && got[0].Status == agentrt.CheckOK {
		t.Errorf("a trusted ~/ = %+v; it holds everything of the owner's", got)
	}
}
