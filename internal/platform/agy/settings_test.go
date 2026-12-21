package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestReadOnlyAndSlotSettingsIsolatePermissions(t *testing.T) {
	var ro inlineSettings
	if err := json.Unmarshal([]byte(ReadOnlySettings()), &ro); err != nil {
		t.Fatal(err)
	}
	if len(ro.Permissions.Allow) != 0 {
		t.Fatalf("ReadOnlySettings allow = %q, want empty", ro.Permissions.Allow)
	}
	wantRO := []string{"write_file(*)", "command(*)", "mcp(*)"}
	if !slices.Equal(ro.Permissions.Deny, wantRO) {
		t.Fatalf("ReadOnlySettings deny = %q, want %q", ro.Permissions.Deny, wantRO)
	}

	rawNoTools := NoToolsSettings()
	if !strings.Contains(rawNoTools, `"allow":[]`) {
		t.Fatalf("NoToolsSettings() missing explicit empty allow array: %s", rawNoTools)
	}
	var noTools inlineSettings
	if err := json.Unmarshal([]byte(rawNoTools), &noTools); err != nil {
		t.Fatal(err)
	}
	if noTools.ToolPermission != "request-review" || len(noTools.Permissions.Allow) != 0 {
		t.Fatalf("NoToolsSettings = %+v, want request-review and empty allow", noTools)
	}
	wantNoTools := []string{
		"*",
		"bash(*)",
		"command(*)",
		"read_file(*)",
		"write_file(*)",
		"mcp(*)",
		"execute_url(*)",
		"read_url(*)",
		"download_url(*)",
	}
	if !slices.Equal(noTools.Permissions.Deny, wantNoTools) {
		t.Fatalf("NoToolsSettings deny = %q, want %q", noTools.Permissions.Deny, wantNoTools)
	}

	raw, err := SlotSettings("/var/agy/work/", "/var/agy/state/", "PROJ-123", 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	var slot inlineSettings
	if err := json.Unmarshal([]byte(raw), &slot); err != nil {
		t.Fatal(err)
	}
	want := append([]string{"write_file(/var/agy/work/slot-2/proj-123)"}, TreeCommandRules()...)
	if !slices.Equal(slot.Permissions.Allow, want) {
		t.Fatalf("SlotSettings allow = %q, want %q", slot.Permissions.Allow, want)
	}
	wantDeny := []string{
		"mcp(*)",
		"write_file(/var/agy/work/slot-1)",
		"read_file(/var/agy/work/slot-1)",
		"write_file(/var/agy/work/slot-3)",
		"read_file(/var/agy/work/slot-3)",
		"read_file(/var/agy/state/plans)",
		"write_file(/var/agy/state)",
	}
	if !slices.Equal(slot.Permissions.Deny, wantDeny) {
		t.Fatalf("SlotSettings deny = %q, want %q", slot.Permissions.Deny, wantDeny)
	}
	if slices.Contains(slot.Permissions.Deny, "read_file(/var/agy/work/slot-2)") || slices.Contains(slot.Permissions.Deny, "write_file(/var/agy/work/slot-2)") {
		t.Fatalf("SlotSettings denied own slot: %q", slot.Permissions.Deny)
	}

	rawEmptyTask, err := SlotSettings("/var/agy/work/", "/var/agy/state/", "", 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(rawEmptyTask), &slot); err != nil {
		t.Fatal(err)
	}
	wantEmptyTask := append([]string{"write_file(/var/agy/work/slot-2)"}, TreeCommandRules()...)
	if !slices.Equal(slot.Permissions.Allow, wantEmptyTask) {
		t.Fatalf("SlotSettings(empty taskID) allow = %q, want %q", slot.Permissions.Allow, wantEmptyTask)
	}

	for _, tc := range []struct {
		work, state, taskID string
		slot, maxSlots      int
		extra               []string
	}{
		{"relative/work", "/var/agy/state", "KW-1", 1, 3, nil},
		{"/", "/var/agy/state", "KW-1", 1, 3, nil},
		{"/var/agy/work(bad)", "/var/agy/state", "KW-1", 1, 3, nil},
		{"/var/agy/work", "relative/state", "KW-1", 1, 3, nil},
		{"/var/agy/work", "/", "KW-1", 1, 3, nil},
		{"/var/agy/work", "/var/agy/state(bad)", "KW-1", 1, 3, nil},
		{"/var/agy/work", "/var/agy/state", "../escape", 1, 3, nil},
		{"/var/agy/work", "/var/agy/state", "sub/id", 1, 3, nil},
		{"/var/agy/work", "/var/agy/state", "bad(id)", 1, 3, nil},
		{"/var/agy/work", "/var/agy/state", "KW-1", 0, 3, nil},
		{"/var/agy/work", "/var/agy/state", "KW-1", 4, 3, nil},
		{"/var/agy/work", "/var/agy/state", "KW-1", 1, 0, nil},
		{"/var/agy/work", "/var/agy/state", "KW-1", 2, 3, []string{""}},
		{"/var/agy/work", "/var/agy/state", "KW-1", 2, 3, []string{"relative/staged"}},
		{"/var/agy/work", "/var/agy/state", "KW-1", 2, 3, []string{"/"}},
		{"/var/agy/work", "/var/agy/state", "KW-1", 2, 3, []string{"/var/agy/staged(bad)"}},
		{"/var/agy/work", "/var/agy/state", "KW-1", 2, 3, []string{"/var/agy/state/plans"}},
		{"/var/agy/work", "/var/agy/state", "KW-1", 2, 3, []string{"/var/agy"}},
		{"/var/agy/work", "/var/agy/state", "KW-1", 2, 3, []string{"/var/agy/work"}},
		{"/var/agy/work", "/var/agy/state", "KW-1", 2, 3, []string{"/var/agy/work/slot-1/diffs"}},
	} {
		if got, err := SlotSettings(tc.work, tc.state, tc.taskID, tc.slot, tc.maxSlots, tc.extra...); err == nil {
			t.Errorf("SlotSettings(%q, %q, %q, %d, %d, %q) = %q, nil; want error", tc.work, tc.state, tc.taskID, tc.slot, tc.maxSlots, tc.extra, got)
		}
	}

	withStaged, err := SlotSettings("/var/agy/work/", "/var/agy/state/", "KW-1", 2, 3, "/var/agy/staged/t1/", "/var/agy/staged/t1")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(withStaged), &slot); err != nil {
		t.Fatal(err)
	}
	wantAllow := append([]string{"write_file(/var/agy/work/slot-2/kw-1)"}, TreeCommandRules()...)
	wantAllow = append(wantAllow, "read_file(/var/agy/staged/t1)", readOnlyDirLSRule("/var/agy/staged/t1"))
	if !slices.Equal(slot.Permissions.Allow, wantAllow) {
		t.Fatalf("SlotSettings(staged) allow = %q, want %q", slot.Permissions.Allow, wantAllow)
	}
	if !slices.Contains(slot.Permissions.Deny, "write_file(/var/agy/staged/t1)") {
		t.Fatalf("SlotSettings(staged) deny = %q, missing write_file deny on staged dir", slot.Permissions.Deny)
	}

	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "work")
	stateDir := filepath.Join(tmp, "state")
	realStaged := filepath.Join(tmp, "real-staged")
	if err := os.MkdirAll(filepath.Join(stateDir, "plans"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realStaged, 0o700); err != nil {
		t.Fatal(err)
	}
	resolvedRealStaged, err := filepath.EvalSymlinks(realStaged)
	if err != nil {
		t.Fatal(err)
	}
	linkStaged := filepath.Join(tmp, "link-staged")
	if err := os.Symlink(realStaged, linkStaged); err != nil {
		t.Fatal(err)
	}
	withLink, err := SlotSettings(workDir, stateDir, "KW-1", 2, 3, linkStaged)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(withLink), &slot); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"read_file(" + linkStaged + ")",
		"read_file(" + resolvedRealStaged + ")",
		readOnlyDirLSRule(linkStaged),
		readOnlyDirLSRule(resolvedRealStaged),
	} {
		if !slices.Contains(slot.Permissions.Allow, want) {
			t.Fatalf("SlotSettings(symlink) allow = %q, missing %q", slot.Permissions.Allow, want)
		}
	}
	for _, want := range []string{"write_file(" + linkStaged + ")", "write_file(" + resolvedRealStaged + ")"} {
		if !slices.Contains(slot.Permissions.Deny, want) {
			t.Fatalf("SlotSettings(symlink) deny = %q, missing %q", slot.Permissions.Deny, want)
		}
	}
	evilStateLink := filepath.Join(tmp, "evil-state")
	if err := os.Symlink(filepath.Join(stateDir, "plans"), evilStateLink); err != nil {
		t.Fatal(err)
	}
	if _, err := SlotSettings(workDir, stateDir, "KW-1", 2, 3, evilStateLink); err == nil {
		t.Fatal("SlotSettings accepted read-only symlink pointing into state root")
	}

	// Both /tmp and /private/tmp aliases are permitted for read_file and denied
	// for write_file regardless of which spelling was passed, and overlap checks
	// reject staged dirs matching an alias of the state or work root.
	for _, dir := range []string{"/tmp/agy-staged-logs", "/private/tmp/agy-staged-logs"} {
		withAlias, err := SlotSettings("/var/agy/work", "/var/agy/state", "KW-1", 2, 3, dir)
		if err != nil {
			t.Fatalf("SlotSettings(%q) = %v", dir, err)
		}
		if err := json.Unmarshal([]byte(withAlias), &slot); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"read_file(/tmp/agy-staged-logs)",
			"read_file(/private/tmp/agy-staged-logs)",
			readOnlyDirLSRule("/tmp/agy-staged-logs"),
			readOnlyDirLSRule("/private/tmp/agy-staged-logs"),
		} {
			if !slices.Contains(slot.Permissions.Allow, want) {
				t.Fatalf("SlotSettings(%q) allow = %q, missing %q", dir, slot.Permissions.Allow, want)
			}
		}
		for _, want := range []string{"write_file(/tmp/agy-staged-logs)", "write_file(/private/tmp/agy-staged-logs)"} {
			if !slices.Contains(slot.Permissions.Deny, want) {
				t.Fatalf("SlotSettings(%q) deny = %q, missing %q", dir, slot.Permissions.Deny, want)
			}
		}
	}
	if _, err := SlotSettings("/var/agy/work", "/tmp/agy-state", "KW-1", 2, 3, "/private/tmp/agy-state/plans"); err == nil {
		t.Fatal("SlotSettings accepted /private/tmp alias overlapping /tmp state root")
	}
	unsandboxedRaw, err := SlotSettingsForMode(false, "/var/agy/work", "/var/agy/state", "KW-1", 1, 2)
	if err != nil {
		t.Fatalf("SlotSettingsForMode(false) error: %v", err)
	}
	var unsandboxed struct {
		Permissions struct {
			Allow []string `json:"allow"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(unsandboxedRaw), &unsandboxed); err != nil {
		t.Fatalf("unmarshal unsandboxed settings: %v", err)
	}
	if !slices.Equal(unsandboxed.Permissions.Allow, []string{"write_file(/var/agy/work/slot-1/kw-1)"}) {
		t.Fatalf("SlotSettingsForMode(false) allow = %v; want write_file only without TreeCommandRules", unsandboxed.Permissions.Allow)
	}
	unsandboxedStagedRaw, err := SlotSettingsForMode(false, "/var/agy/work", "/var/agy/state", "KW-1", 1, 2, "/tmp/agy-staged-logs")
	if err != nil {
		t.Fatalf("SlotSettingsForMode(false, staged) error: %v", err)
	}
	if err := json.Unmarshal([]byte(unsandboxedStagedRaw), &unsandboxed); err != nil {
		t.Fatalf("unmarshal unsandboxed staged settings: %v", err)
	}
	wantUnsandboxedStaged := []string{
		"write_file(/var/agy/work/slot-1/kw-1)",
		"read_file(/tmp/agy-staged-logs)",
		"read_file(/private/tmp/agy-staged-logs)",
	}
	if !slices.Equal(unsandboxed.Permissions.Allow, wantUnsandboxedStaged) {
		t.Fatalf("SlotSettingsForMode(false, staged) allow = %v; want %v without command rules", unsandboxed.Permissions.Allow, wantUnsandboxedStaged)
	}
}

func TestTreeCommandRulesConfinePathsAndShell(t *testing.T) {
	rules := TreeCommandRules()
	if len(rules) != 6 {
		t.Fatalf("len(TreeCommandRules()) = %d, want 6", len(rules))
	}
	var compiled []*regexp.Regexp
	for _, rule := range rules {
		expr, ok := strings.CutPrefix(strings.TrimSuffix(rule, ")"), "command(regex:")
		if !ok {
			t.Fatalf("unexpected rule format %q", rule)
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			t.Fatalf("compile %q: %v", rule, err)
		}
		compiled = append(compiled, re)
	}
	matchesAny := func(cmd string) bool {
		for _, re := range compiled {
			if re.MatchString(cmd) {
				return true
			}
		}
		return false
	}

	for _, allowed := range []string{
		"ls",
		"ls .",
		"ls -la",
		"ls -1 -a cmd/agy-orchestrator internal/page/",
		"ls -R internal",
		"find .",
		"find cmd/agy-orchestrator -type f",
		"find internal -maxdepth 2 -type d",
		"find cmd internal -mindepth 1 -maxdepth 2 -type f",
		"find . -name schedule_test.go",
		"grep -rn internal/app .",
		"grep -rn github.com/jkjamies/agy-sdlc/internal/page cmd internal",
		"grep -rl -F shared-user internal/",
		"grep -n secrets internal/run/run.go",
		"grep -rn -F 'Triage(' internal/",
		"grep -rn -E '^func Test' internal/",
		"grep -rnE 'foo|bar' internal/",
		`grep -n "Results:" cmd/agy-orchestrator/main.go`,
		"grep -n '+1' internal/platform/task/task.go",
		"grep -rn 'Usage()' internal/",
		"grep -rn -F -- '-flag' internal/",
		`grep -rn -F -- "-flag" internal/`,
		"grep -rn -- token internal/",
		"grep -rn 'a $HOME `id` \\ !' internal/",
		`grep -rn -C 5 "off-scope" internal/hydrator`,
		"grep -n -A 15 'type jiraConfig struct' cmd/agy-orchestrator/config.go",
		"grep -rn -A 35 PrepareResolveChecks internal/worker/workspace/",
		"grep -n -C 15 'func (d Dir) reject' internal/platform/queue/queue.go",
		"grep -C 5 foo internal/",
		"grep -A5 foo internal/",
		"grep -B 2 -A 10 -n 'foo' internal/",
		"grep -rnA5 foo internal/",
		"grep -nC 3 foo internal/",
		"grep -rn -B0 'foo' internal/",
		"grep -rn -C 5 -- '-flag' internal/",
		"mkdir internal/worker",
		"mkdir -p internal/platform internal/worker internal/orchestrator internal/check",
		"mv internal/agy internal/worker/agy",
		"mv -f internal/agy internal/gitx internal/worker/",
		"mv .coderabbit.yaml .coderabbit.yml",
		"rm -f old.go",
		"rm -f internal/old/a.go internal/old/b.go",
		"rm -rf internal/old/",
		"rm -fr .agents/skills/old",
	} {
		if !matchesAny(allowed) {
			t.Errorf("TreeCommandRules rejected allowed command %q", allowed)
		}
	}

	for _, blocked := range []string{
		"ls /etc",
		"ls ..",
		"ls ../slot-1",
		"ls -L internal",
		"ls *.go",
		"find /etc -type f",
		"find .. -type f",
		"find -L .",
		"find . -delete",
		"find . -exec sh -c id ;",
		"find . -name *.go",
		"grep -rn foo",
		"grep -f /etc/passwd .",
		"grep -R foo .",
		"grep -L foo .",
		"grep -H foo .",
		"grep -d recurse foo .",
		"grep -D read foo .",
		"grep --file=/etc/passwd foo .",
		"grep --exclude-from=/etc/passwd foo .",
		"grep -rn -flag .",
		"grep -rn '-R' .",
		"grep -rn '-f' .",
		"grep -rn '--file=/etc/passwd' .",
		`grep -rn "-R" .`,
		`grep -rn "--file=/etc/passwd" .`,
		"grep -rn -- -flag .",
		"grep -rn '' internal/",
		"grep -rn -- '' internal/",
		`grep -rn "" internal/`,
		`grep -rn -- "" internal/`,
		"grep -rn 'foo'; id",
		"grep -rn 'foo' internal/; id",
		"grep -rn 'foo'\\''bar' internal/",
		`grep -rn "$(id)" internal/`,
		"grep -rn \"`id`\" internal/",
		`grep -rn "$HOME" internal/`,
		`grep -rn "foo\bar" internal/`,
		`grep -rn "foo!" internal/`,
		"grep -rn 'foo\nbar' internal/",
		"grep -rn 'foo\rbar' internal/",
		"grep -rn 'foo\x00bar' internal/",
		"grep -rn 'foo\tbar' internal/",
		"grep -rn \"foo\nbar\" internal/",
		"grep -rn \"foo\x7fbar\" internal/",
		"grep -rn foo /etc/passwd",
		"grep -rn foo .git",
		"grep -rn -F 'Triage(' .git",
		"grep -rn -F 'Triage(' .GIT/config",
		"grep -rn -F 'Triage(' ../secret",
		"grep -rn -F 'Triage(' /etc/passwd",
		"grep -rn -F 'Triage(' ~/secret",
		"grep -rn -F 'Triage(' internal/*.go",
		"grep -rn -F 'Triage(' 'internal/'",
		"grep -rn -F -- '-flag' /etc/passwd",
		"grep -rn -F 'Triage('",
		"grep -A foo internal/",
		"grep -B -5 foo internal/",
		"grep -C +5 foo internal/",
		"grep -A 5a foo internal/",
		"grep -A5r foo internal/",
		"grep -A '5' foo internal/",
		"grep -A  5 foo internal/",
		"grep -A 5 internal/",
		"grep -rn -C 5 foo",
		"grep -rn -C 5 foo /etc/passwd",
		"grep -rn -C 5 foo ../secret",
		"grep -rn -C 5 foo .git",
		"grep -rn -C 5 '-f' internal/",
		"grep -rn -C 5 'foo' internal/; id",
		"grep -rn -A 5 -L foo internal/",
		"grep -rn -A 5 -H foo internal/",
		"grep -rn -A 5 -R foo internal/",
		"grep -rn -A 5 -f /etc/passwd internal/",
		"grep -rn -B foo internal/",
		"rm old.go",
		"rm -r internal/old",
		"rm -rf /",
		"rm -rf .",
		"rm -rf ..",
		"rm -rf ./internal",
		"rm -rf ../slot-1",
		"rm -rf internal/../etc",
		"mv /etc/passwd local",
		"mv local /tmp/out",
		"mv internal/agy",
		"mv --target-directory=/tmp a b",
		"rm --no-preserve-root a",
		"rm -rf internal/*",
		"mkdir -p a && git push",
		"mv a b; sh -c id",
		"rm -f a | sh",
		"rm -f $(id)",
		"rm -f `id`",
		"rm -f 'a b'",
		`rm -f "a b"`,
		"rm a",
		"git mv a b",
		"git status",
	} {
		if matchesAny(blocked) {
			t.Errorf("TreeCommandRules matched unsafe command %q", blocked)
		}
	}
}

func TestTreeCommandRulesRejectGitSegmentAndAllowGitMetadataFiles(t *testing.T) {
	var res []*regexp.Regexp
	for _, r := range TreeCommandRules() {
		expr := strings.TrimSuffix(strings.TrimPrefix(r, "command(regex:"), ")")
		res = append(res, regexp.MustCompile(expr))
	}
	matchesAny := func(cmd string) bool {
		return slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(cmd) })
	}
	for _, allow := range []string{
		"mkdir -p .agents/skills/new-skill",
		"mv .gitignore .gitignore.bak",
		"rm -f .gitattributes .gitkeep .gitmodules",
		"mkdir -p .github/workflows",
		"mv foo..bar.txt .g/x",
		"rm -rf .gi/sub",
	} {
		if !matchesAny(allow) {
			t.Errorf("TreeCommandRules rejected allowed command %q", allow)
		}
	}
	for _, deny := range []string{
		"rm -rf .git",
		"mv .git .git_bak",
		"mv .GIT .git_bak",
		"mkdir -p .git/hooks",
		"mkdir -p sub/.git/hooks",
		"rm -rf .git.",
		"mkdir -p a/../b",
		"mkdir -p a/.",
		"mkdir a\nrm -rf /",
		"mkdir a\rrm -rf /",
	} {
		if matchesAny(deny) {
			t.Errorf("TreeCommandRules matched disallowed command %q", deny)
		}
	}
}

func TestSlotSettingsStagedDirLSRules(t *testing.T) {
	t.Parallel()
	raw, err := SlotSettings("/var/agy/work", "/var/agy/state", "KW-1", 1, 2,
		"/tmp/agy-logs-3347549933",
		"/private/tmp/agy-logs-3347549933/",
		"/var/agy/staged/v1.2+build",
	)
	if err != nil {
		t.Fatalf("SlotSettings = %v", err)
	}
	var parsed inlineSettings
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatal(err)
	}
	var compiled []*regexp.Regexp
	for _, rule := range parsed.Permissions.Allow {
		if !strings.HasPrefix(rule, "command(regex:") {
			continue
		}
		expr := strings.TrimSuffix(strings.TrimPrefix(rule, "command(regex:"), ")")
		re, err := regexp.Compile(expr)
		if err != nil {
			t.Fatalf("compile %q: %v", rule, err)
		}
		compiled = append(compiled, re)
	}
	// 6 TreeCommandRules + 3 unique staged dirs (/tmp/..., /private/tmp/..., /var/agy/staged/v1.2+build).
	if len(compiled) != 9 {
		t.Fatalf("command allow rule count = %d, want 9: %q", len(compiled), parsed.Permissions.Allow)
	}
	matchesAny := func(cmd string) bool {
		return slices.ContainsFunc(compiled, func(re *regexp.Regexp) bool { return re.MatchString(cmd) })
	}

	for _, allowed := range []string{
		"ls /tmp/agy-logs-3347549933",
		"ls -la /tmp/agy-logs-3347549933",
		"ls -la /private/tmp/agy-logs-3347549933",
		"ls -1 -a -F /private/tmp/agy-logs-3347549933/",
		"ls -R /private/tmp/agy-logs-3347549933/sub/dir",
		"ls -la /tmp/agy-logs-3347549933/sub/dir/",
		"ls /tmp/agy-logs-3347549933/a.log /tmp/agy-logs-3347549933/b.log",
		"ls -la /var/agy/staged/v1.2+build",
		"ls /var/agy/staged/v1.2+build/check.log",
	} {
		if !matchesAny(allowed) {
			t.Errorf("SlotSettings command rules rejected allowed staged-dir ls %q", allowed)
		}
	}

	for _, blocked := range []string{
		"ls /tmp/agy-logs-3347549933-evil",
		"ls /private/tmp/agy-logs-33475499332",
		"ls /tmp/agy-logs-3347549933.bak",
		"ls /var/agy/staged/v1X2+build",
		"ls /var/agy/staged/v1.22build",
		"ls /private/tmp/agy-logs-3347549933/..",
		"ls /private/tmp/agy-logs-3347549933/../etc",
		"ls /private/tmp/agy-logs-3347549933/sub/../../etc",
		"ls /private/tmp/agy-logs-3347549933/.",
		"ls /private/tmp/agy-logs-3347549933//sub",
		"ls /private/tmp/agy-logs-3347549933/.git",
		"ls /private/tmp/agy-logs-3347549933/sub/.GIT/config",
		"ls /private/tmp/agy-logs-3347549933/.git.",
		"ls -L /private/tmp/agy-logs-3347549933",
		"ls -H /private/tmp/agy-logs-3347549933",
		"ls -laL /private/tmp/agy-logs-3347549933",
		"ls /private/tmp/agy-logs-3347549933/*",
		"ls /private/tmp/agy-logs-3347549933/*.log",
		"ls '/private/tmp/agy-logs-3347549933'",
		`ls "/private/tmp/agy-logs-3347549933"`,
		"ls /etc",
		"ls /tmp",
		"ls /private/tmp",
		"ls /tmp/other-dir",
		"ls /private/tmp/agy-logs-3347549933 /etc",
		"ls /private/tmp/agy-logs-3347549933; id",
		"ls /private/tmp/agy-logs-3347549933 && id",
		"ls /private/tmp/agy-logs-3347549933 | cat",
		"ls /private/tmp/agy-logs-3347549933/$(id)",
		"ls /private/tmp/agy-logs-3347549933\nid",
	} {
		if matchesAny(blocked) {
			t.Errorf("SlotSettings command rules matched unsafe staged-dir ls %q", blocked)
		}
	}

	// Symlink staged dir grants ls rules for both the symlink and its resolved path.
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "work")
	stateDir := filepath.Join(tmp, "state")
	realDir := filepath.Join(tmp, "real-logs")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	resolvedReal, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(tmp, "link-logs")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	linkRaw, err := SlotSettings(workDir, stateDir, "KW-1", 1, 2, linkDir)
	if err != nil {
		t.Fatalf("SlotSettings(symlink) = %v", err)
	}
	var linkParsed inlineSettings
	if err := json.Unmarshal([]byte(linkRaw), &linkParsed); err != nil {
		t.Fatal(err)
	}
	var linkCompiled []*regexp.Regexp
	for _, rule := range linkParsed.Permissions.Allow {
		if !strings.HasPrefix(rule, "command(regex:") {
			continue
		}
		expr := strings.TrimSuffix(strings.TrimPrefix(rule, "command(regex:"), ")")
		linkCompiled = append(linkCompiled, regexp.MustCompile(expr))
	}
	for _, allowed := range []string{
		"ls -la " + linkDir,
		"ls -la " + linkDir + "/sub/out.log",
		"ls -la " + resolvedReal,
		"ls -la " + resolvedReal + "/sub/out.log",
	} {
		if !slices.ContainsFunc(linkCompiled, func(re *regexp.Regexp) bool { return re.MatchString(allowed) }) {
			t.Errorf("SlotSettings(symlink) command rules rejected %q", allowed)
		}
	}

	// Shell-unsafe or .git-containing staged dirs still receive read_file/write_file
	// rules without emitting shell ls rules.
	unsafeDirs := []string{
		"/var/agy/staged/dir with space",
		"/var/agy/staged/a$b",
		"/var/agy/staged/a;id",
		"/var/agy/staged/.git",
		"/var/agy/staged/sub/.GIT.bak",
	}
	unsafeRaw, err := SlotSettings("/var/agy/work", "/var/agy/state", "KW-1", 1, 2, unsafeDirs...)
	if err != nil {
		t.Fatalf("SlotSettings(unsafeDirs) = %v", err)
	}
	var unsafeParsed inlineSettings
	if err := json.Unmarshal([]byte(unsafeRaw), &unsafeParsed); err != nil {
		t.Fatal(err)
	}
	var cmdCount int
	for _, rule := range unsafeParsed.Permissions.Allow {
		if strings.HasPrefix(rule, "command(") {
			cmdCount++
		}
	}
	if cmdCount != len(TreeCommandRules()) {
		t.Fatalf("unsafe staged dirs emitted extra command rules: got %d, want %d (%q)", cmdCount, len(TreeCommandRules()), unsafeParsed.Permissions.Allow)
	}
	for _, dir := range unsafeDirs {
		if !slices.Contains(unsafeParsed.Permissions.Allow, "read_file("+dir+")") {
			t.Errorf("unsafe staged dir %q missing read_file allow", dir)
		}
		if !slices.Contains(unsafeParsed.Permissions.Deny, "write_file("+dir+")") {
			t.Errorf("unsafe staged dir %q missing write_file deny", dir)
		}
	}

	// Direct checks on safeReadOnlyLSDir covering boundary and invalid inputs.
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{"", false},
		{"/", false},
		{"relative/dir", false},
		{"/tmp/a//b", false},
		{"/tmp/.", false},
		{"/tmp/..", false},
		{"/tmp/.git", false},
		{"/tmp/.GIT.bak", false},
		{"/tmp/a b", false},
		{"/tmp/a$b", false},
		{"/tmp/agy-logs-1", true},
		{"/var/agy/staged/v1.2+build:0@x_y", true},
		{"/var/agy/staged/.gitignore-dir", true},
	} {
		if got := safeReadOnlyLSDir(tc.dir); got != tc.want {
			t.Errorf("safeReadOnlyLSDir(%q) = %v, want %v", tc.dir, got, tc.want)
		}
	}
}

func TestReadOnlySettingsWithDirs(t *testing.T) {
	t.Parallel()
	plain, err := ReadOnlySettingsWithDirs("/tmp/state", "/tmp/work")
	if err != nil {
		t.Fatalf("ReadOnlySettingsWithDirs(no dirs) = %v", err)
	}
	if plain != ReadOnlySettings() {
		t.Fatalf("ReadOnlySettingsWithDirs(no dirs) = %s, want %s", plain, ReadOnlySettings())
	}

	got, err := ReadOnlySettingsWithDirs("/var/state", "/var/work", "/tmp/agy-ctx-123")
	if err != nil {
		t.Fatalf("ReadOnlySettingsWithDirs(/tmp/agy-ctx-123) = %v", err)
	}
	var parsed inlineSettings
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(parsed.Permissions.Allow, "read_file(/tmp/agy-ctx-123)") || !slices.Contains(parsed.Permissions.Allow, "read_file(/private/tmp/agy-ctx-123)") {
		t.Fatalf("missing read_file allow rules: %+v", parsed.Permissions.Allow)
	}
	for _, rule := range parsed.Permissions.Allow {
		if strings.HasPrefix(rule, "command(") {
			t.Fatalf("ReadOnlySettingsWithDirs must not emit command allow rules: %+v", parsed.Permissions.Allow)
		}
	}
	for _, wantDeny := range []string{"write_file(*)", "command(*)", "mcp(*)", "write_file(/tmp/agy-ctx-123)", "write_file(/private/tmp/agy-ctx-123)"} {
		if !slices.Contains(parsed.Permissions.Deny, wantDeny) {
			t.Fatalf("missing deny rule %q in %+v", wantDeny, parsed.Permissions.Deny)
		}
	}

	if _, err := ReadOnlySettingsWithDirs("/tmp/state", "/tmp/work", "/tmp/state/context"); err == nil {
		t.Fatal("ReadOnlySettingsWithDirs allowed dir inside state root")
	}
	if _, err := ReadOnlySettingsWithDirs("/tmp/state", "/tmp/work", "/tmp/work/slot-1"); err == nil {
		t.Fatal("ReadOnlySettingsWithDirs allowed dir inside work root")
	}
	if _, err := ReadOnlySettingsWithDirs("relative/state", "/tmp/work", "/tmp/agy-ctx-123"); err == nil {
		t.Fatal("ReadOnlySettingsWithDirs allowed relative state root")
	}
	if _, err := ReadOnlySettingsWithDirs("/tmp/state", "relative/work", "/tmp/agy-ctx-123"); err == nil {
		t.Fatal("ReadOnlySettingsWithDirs allowed relative work root")
	}
}

func TestHydratorSettingsScopesExactMCPTools(t *testing.T) {
	t.Parallel()
	raw, err := HydratorSettings([]string{
		"coderabbit_coderabbit/get_architecture_capabilities",
		"google-developer-knowledge/search_documents",
		"google-developer-knowledge/search_documents",
		"google-developer-knowledge/get_documents",
	})
	if err != nil {
		t.Fatalf("HydratorSettings(valid) = %v", err)
	}
	var parsed inlineSettings
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.ToolPermission != "request-review" {
		t.Fatalf("HydratorSettings toolPermission = %q, want request-review", parsed.ToolPermission)
	}
	wantAllow := []string{
		"mcp(coderabbit_coderabbit/get_architecture_capabilities)",
		"mcp(google-developer-knowledge/get_documents)",
		"mcp(google-developer-knowledge/search_documents)",
	}
	if !slices.Equal(parsed.Permissions.Allow, wantAllow) {
		t.Fatalf("HydratorSettings allow = %q, want %q", parsed.Permissions.Allow, wantAllow)
	}
	wantDeny := []string{
		"write_file(*)",
		"command(*)",
		"read_file(*)",
		"read_url(*)",
		"execute_url(*)",
		"download_url(*)",
	}
	if !slices.Equal(parsed.Permissions.Deny, wantDeny) {
		t.Fatalf("HydratorSettings deny = %q, want %q", parsed.Permissions.Deny, wantDeny)
	}
	if slices.Contains(parsed.Permissions.Deny, "mcp(*)") {
		t.Fatalf("HydratorSettings must not include mcp(*) in deny: %q", parsed.Permissions.Deny)
	}

	for _, bad := range [][]string{
		nil,
		{},
		{"*"},
		{"google-developer-knowledge/*"},
		{"*/search_documents"},
		{"google-developer-knowledge"},
		{"a/b/c"},
		{"../evil/tool"},
		{"srv/tool(x)"},
		{" srv/tool"},
	} {
		if got, err := HydratorSettings(bad); err == nil {
			t.Errorf("HydratorSettings(%q) = %q, nil; want error", bad, got)
		}
	}
}

func TestHydratorSettingsWithScope(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stateRoot := filepath.Join(root, "state")
	workRoot := filepath.Join(root, "work")
	ownRoot := filepath.Join(root, "own")
	planDir := filepath.Join(stateRoot, "plans", "plan-123")
	checkout := filepath.Join(planDir, "work", "repo")
	staged := filepath.Join(root, "agy-ctx-abc")
	for _, d := range []string{
		checkout,
		filepath.Join(planDir, "git"),
		filepath.Join(stateRoot, "copies"),
		filepath.Join(stateRoot, "locks"),
		filepath.Join(stateRoot, "plans", "plan-other"),
		workRoot,
		ownRoot,
		staged,
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := HydratorSettingsWithScope(
		[]string{"knowledge-catalog/search_entries"},
		HydratorReadScope{
			Checkout:     checkout,
			ReadOnlyDirs: []string{staged},
			StateRoot:    stateRoot,
			WorkRoot:     workRoot,
			OwnRoot:      ownRoot,
		},
	)
	if err != nil {
		t.Fatalf("HydratorSettingsWithScope = %v", err)
	}
	var parsed inlineSettings
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(parsed.Permissions.Allow, "mcp(knowledge-catalog/search_entries)") {
		t.Fatalf("missing MCP allow rule: %q", parsed.Permissions.Allow)
	}
	if !slices.Contains(parsed.Permissions.Allow, "read_file("+checkout+")") {
		t.Fatalf("missing checkout read_file allow rule: %q", parsed.Permissions.Allow)
	}
	if !slices.Contains(parsed.Permissions.Allow, "read_file("+staged+")") {
		t.Fatalf("missing staged dir read_file allow rule: %q", parsed.Permissions.Allow)
	}
	for _, rule := range parsed.Permissions.Allow {
		if strings.HasPrefix(rule, "command(") {
			t.Fatalf("HydratorSettingsWithScope must not emit command allow rules: %q", parsed.Permissions.Allow)
		}
	}
	if slices.Contains(parsed.Permissions.Deny, "read_file(*)") {
		t.Fatalf("scoped hydrator settings must not deny read_file(*): %q", parsed.Permissions.Deny)
	}
	for _, mustDeny := range []string{
		"write_file(*)",
		"command(*)",
		"read_url(*)",
		"execute_url(*)",
		"download_url(*)",
		"read_file(.env*)",
		"read_file(**/.env*)",
		"read_file(*.pem)",
		"read_file(**/*.pem)",
		"read_file(*.key)",
		"read_file(**/*.key)",
		"read_file(" + workRoot + ")",
		"read_file(" + ownRoot + ")",
		"read_file(" + filepath.Join(stateRoot, "copies") + ")",
		"read_file(" + filepath.Join(stateRoot, "locks") + ")",
		"read_file(" + filepath.Join(stateRoot, "plans", "plan-other") + ")",
		"read_file(" + filepath.Join(planDir, "git") + ")",
	} {
		if !slices.Contains(parsed.Permissions.Deny, mustDeny) {
			t.Errorf("scoped hydrator settings missing deny %q in %q", mustDeny, parsed.Permissions.Deny)
		}
	}
	for _, mustNotDeny := range []string{
		"read_file(" + stateRoot + ")",
		"read_file(" + filepath.Join(stateRoot, "plans") + ")",
		"read_file(" + planDir + ")",
	} {
		if slices.Contains(parsed.Permissions.Deny, mustNotDeny) {
			t.Errorf("scoped hydrator settings must not wholesale-deny checkout ancestor %q: %q", mustNotDeny, parsed.Permissions.Deny)
		}
	}
	if _, err := HydratorSettingsWithScope([]string{"knowledge-catalog/search_entries"}, HydratorReadScope{Checkout: "relative/path"}); err == nil {
		t.Fatal("HydratorSettingsWithScope(relative checkout) = nil, want error")
	}
	for _, badScope := range []HydratorReadScope{
		{Checkout: checkout, StateRoot: "relative/state"},
		{Checkout: checkout, WorkRoot: "relative/work"},
		{Checkout: checkout, OwnRoot: "relative/own"},
		{Checkout: filepath.Join(workRoot, "slot-1"), WorkRoot: workRoot},
		{Checkout: filepath.Join(ownRoot, "sub"), OwnRoot: ownRoot},
		{Checkout: stateRoot, StateRoot: stateRoot},
		{Checkout: filepath.Join(stateRoot, "plans"), StateRoot: stateRoot},
		{Checkout: checkout, StateRoot: stateRoot, ReadOnlyDirs: []string{"relative/staged"}},
	} {
		if _, err := HydratorSettingsWithScope([]string{"knowledge-catalog/search_entries"}, badScope); err == nil {
			t.Errorf("HydratorSettingsWithScope(%+v) = nil, want error", badScope)
		}
	}

	// Checkout outside stateRoot denies stateRoot wholesale; duplicate ReadOnlyDirs deduplicate.
	outsideCO := filepath.Join(root, "outside-checkout")
	if err := os.MkdirAll(outsideCO, 0o700); err != nil {
		t.Fatal(err)
	}
	outsideRaw, err := HydratorSettingsWithScope(
		[]string{"knowledge-catalog/search_entries"},
		HydratorReadScope{
			Checkout:     outsideCO,
			ReadOnlyDirs: []string{staged, staged},
			StateRoot:    stateRoot,
		},
	)
	if err != nil {
		t.Fatalf("HydratorSettingsWithScope(outside checkout) = %v", err)
	}
	var outsideParsed inlineSettings
	if err := json.Unmarshal([]byte(outsideRaw), &outsideParsed); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(outsideParsed.Permissions.Deny, "read_file("+stateRoot+")") {
		t.Fatalf("outside checkout must deny stateRoot wholesale: %q", outsideParsed.Permissions.Deny)
	}

	// Checkout containing stateRoot denies stateRoot wholesale (Deny > Allow),
	// closing access to stateRoot/plans and all other state subdirectories.
	parentCO := filepath.Join(root, "repo-with-nested-state")
	nestedState := filepath.Join(parentCO, ".state")
	if err := os.MkdirAll(filepath.Join(nestedState, "plans", "plan-secret"), 0o700); err != nil {
		t.Fatal(err)
	}
	nestedRaw, err := HydratorSettingsWithScope(
		[]string{"knowledge-catalog/search_entries"},
		HydratorReadScope{Checkout: parentCO, StateRoot: nestedState},
	)
	if err != nil {
		t.Fatalf("HydratorSettingsWithScope(checkout containing stateRoot) = %v", err)
	}
	var nestedParsed inlineSettings
	if err := json.Unmarshal([]byte(nestedRaw), &nestedParsed); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(nestedParsed.Permissions.Allow, "read_file("+parentCO+")") {
		t.Fatalf("parent checkout missing read_file allow rule: %q", nestedParsed.Permissions.Allow)
	}
	if !slices.Contains(nestedParsed.Permissions.Deny, "read_file("+nestedState+")") {
		t.Fatalf("checkout containing stateRoot must deny stateRoot wholesale: %q", nestedParsed.Permissions.Deny)
	}
	if slices.Contains(nestedParsed.Permissions.Deny, "read_file("+filepath.Join(nestedState, "copies")+")") {
		t.Fatalf("wholesale stateRoot deny should not expand per-subdir rules: %q", nestedParsed.Permissions.Deny)
	}

	// Sibling with parentheses in name is ignored by addDenyPath, and checkout under
	// a hydratorStateSubdirs prefix skips denying its own ancestor directory.
	subState := filepath.Join(root, "state-sub")
	subCO := filepath.Join(subState, "context", "nested")
	for _, d := range []string{subCO, filepath.Join(subState, "bad(dir)")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	subRaw, err := HydratorSettingsWithScope(
		[]string{"knowledge-catalog/search_entries"},
		HydratorReadScope{Checkout: subCO, StateRoot: subState},
	)
	if err != nil {
		t.Fatalf("HydratorSettingsWithScope(subdir checkout) = %v", err)
	}
	var subParsed inlineSettings
	if err := json.Unmarshal([]byte(subRaw), &subParsed); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(subParsed.Permissions.Deny, "read_file("+filepath.Join(subState, "context")+")") {
		t.Fatalf("subdir checkout must not deny its own ancestor: %q", subParsed.Permissions.Deny)
	}

	// Direct guard check on denyStateSiblings when checkout equals or sits outside stateRoot.
	var called int
	denyStateSiblings(stateRoot, stateRoot, func(string) { called++ })
	denyStateSiblings(stateRoot, outsideCO, func(string) { called++ })
	if called != 0 {
		t.Fatalf("denyStateSiblings called %d times for non-descendant paths, want 0", called)
	}
}

func TestVerifySettings(t *testing.T) {
	raw, err := VerifySettings([]string{"maestro/take_screenshot", "maestro/inspect_screen", "maestro/take_screenshot"})
	if err != nil {
		t.Fatalf("VerifySettings = %v", err)
	}
	var got inlineSettings
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.ToolPermission != "request-review" {
		t.Fatalf("toolPermission = %q, want request-review", got.ToolPermission)
	}
	wantAllow := []string{"mcp(maestro/inspect_screen)", "mcp(maestro/take_screenshot)"}
	if !slices.Equal(got.Permissions.Allow, wantAllow) {
		t.Fatalf("allow = %q, want %q", got.Permissions.Allow, wantAllow)
	}
	wantDeny := []string{"write_file(*)", "command(*)", "read_file(*)", "read_url(*)", "execute_url(*)", "download_url(*)"}
	if !slices.Equal(got.Permissions.Deny, wantDeny) {
		t.Fatalf("deny = %q, want %q", got.Permissions.Deny, wantDeny)
	}
	if slices.Contains(got.Permissions.Deny, "mcp(*)") {
		t.Fatalf("VerifySettings must not deny mcp(*): %q", got.Permissions.Deny)
	}

	for _, bad := range [][]string{nil, {}, {"maestro/*"}, {"maestro"}, {"../bad/tool"}} {
		if _, err := VerifySettings(bad); err == nil {
			t.Errorf("VerifySettings(%q) succeeded, want error", bad)
		}
	}
}

func TestVerifySettingsWithDirs(t *testing.T) {
	base := t.TempDir()
	stateRoot := filepath.Join(base, "state")
	workRoot := filepath.Join(base, "work")
	ctxDir := filepath.Join(base, "ctx")
	for _, dir := range []string{stateRoot, workRoot, ctxDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := VerifySettingsWithDirs([]string{"maestro/take_screenshot"}, stateRoot, workRoot, ctxDir)
	if err != nil {
		t.Fatalf("VerifySettingsWithDirs = %v", err)
	}
	var got inlineSettings
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.ToolPermission != "request-review" {
		t.Fatalf("toolPermission = %q, want request-review", got.ToolPermission)
	}
	if !slices.Contains(got.Permissions.Allow, "mcp(maestro/take_screenshot)") {
		t.Fatalf("missing MCP allow: %q", got.Permissions.Allow)
	}
	if !slices.Contains(got.Permissions.Allow, "read_file("+ctxDir+")") {
		t.Fatalf("missing read_file allow for ctxDir: %q", got.Permissions.Allow)
	}
	if slices.Contains(got.Permissions.Deny, "read_file(*)") {
		t.Fatalf("must not deny read_file(*) when readOnlyDirs supplied: %q", got.Permissions.Deny)
	}
	for _, want := range []string{
		"write_file(*)",
		"command(*)",
		"read_url(*)",
		"read_file(.env*)",
		"read_file(" + stateRoot + ")",
		"read_file(" + workRoot + ")",
		"write_file(" + ctxDir + ")",
	} {
		if !slices.Contains(got.Permissions.Deny, want) {
			t.Errorf("deny missing %q: %q", want, got.Permissions.Deny)
		}
	}

	// Error branches: bad state root, bad work root, overlapping/invalid readOnlyDir.
	if _, err := VerifySettingsWithDirs([]string{"maestro/take_screenshot"}, "relative/state", workRoot, ctxDir); err == nil {
		t.Error("expected error for relative stateRoot")
	}
	if _, err := VerifySettingsWithDirs([]string{"maestro/take_screenshot"}, stateRoot, "relative/work", ctxDir); err == nil {
		t.Error("expected error for relative workRoot")
	}
	if _, err := VerifySettingsWithDirs([]string{"maestro/take_screenshot"}, stateRoot, workRoot, filepath.Join(stateRoot, "leak")); err == nil {
		t.Error("expected error for readOnlyDir overlapping stateRoot")
	}
}

func TestVerifySettingsWithOptionsAllowedExecuteURLs(t *testing.T) {
	raw, err := VerifySettingsWithOptions(
		[]string{"playwright/browser_navigate", "playwright/browser_snapshot"},
		VerifyOptions{
			AllowedExecuteURLs: []string{"127.0.0.1:49886", "LOCALHOST:3000", "127.0.0.1:49886", "[::1]:4000", "example.com"},
		},
	)
	if err != nil {
		t.Fatalf("VerifySettingsWithOptions = %v", err)
	}
	var got inlineSettings
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.ToolPermission != "request-review" {
		t.Fatalf("toolPermission = %q, want request-review", got.ToolPermission)
	}
	for _, want := range []string{
		"mcp(playwright/browser_navigate)",
		"mcp(playwright/browser_snapshot)",
		"execute_url(127.0.0.1:49886)",
		"execute_url([::1]:4000)",
		"execute_url(example.com)",
		"execute_url(localhost:3000)",
	} {
		if !slices.Contains(got.Permissions.Allow, want) {
			t.Errorf("allow missing %q: %q", want, got.Permissions.Allow)
		}
	}
	if slices.Contains(got.Permissions.Deny, "execute_url(*)") {
		t.Fatalf("deny must omit execute_url(*) when AllowedExecuteURLs is non-empty: %q", got.Permissions.Deny)
	}
	for _, want := range []string{"write_file(*)", "command(*)", "read_file(*)", "read_url(*)", "download_url(*)"} {
		if !slices.Contains(got.Permissions.Deny, want) {
			t.Errorf("deny missing %q: %q", want, got.Permissions.Deny)
		}
	}

	for _, bad := range []string{
		"",
		"*",
		"127.0.0.1:*",
		"http://127.0.0.1:3000",
		"127.0.0.1:3000/path",
		"user@127.0.0.1:3000",
		"127.0.0.1:3000?a=1",
		"127.0.0.1:3000#frag",
		"127.0.0.1:3000)",
		"127.0.0.1 3000",
		":3000",
		"127.0.0.1:abc",
	} {
		opts := VerifyOptions{AllowedExecuteURLs: []string{bad}}
		if _, err := VerifySettingsWithOptions([]string{"playwright/browser_navigate"}, opts); err == nil {
			t.Errorf("VerifySettingsWithOptions(bad execute_url=%q) succeeded, want error", bad)
		}
	}
}
