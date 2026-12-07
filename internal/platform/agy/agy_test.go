package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The stderr line agy 1.3.4 printed when a headless run tried to write a file
// without a write_file allow rule. The run still reported SUCCESS.
const deniedStderr = `jetski: no output produced — a tool required the "write_file" permission that headless mode cannot prompt for, so it was auto-denied. Add an allow-rule under permissions.allow in settings.json (e.g. write_file(<target>)). Alternatively, re-run with --dangerously-skip-permissions to auto-approve all tools.`

func TestParseTrustedRun(t *testing.T) {
	run := Parse(Run{Stdout: []byte(`{"conversation_id":"c1","status":"SUCCESS","structured_output":{"outcome":"done","summary":"added lastmod","files_changed":["a"],"checks_run":["npm run build"]},"usage":{"total_tokens":1234}}`)})
	if p := run.Problem(); p != "" {
		t.Fatalf("Problem() = %q, want trusted", p)
	}
	if run.Report.Summary != "added lastmod" || run.Envelope.Usage.TotalTokens != 1234 || run.Envelope.ConversationID != "c1" {
		t.Fatalf("parsed %+v", run)
	}
}

func TestParseStreamJSONAndFallbackConversation(t *testing.T) {
	stream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-stream"}`,
		"",
		`{"event":"step_update","step_index":0,"step_type":"tool_call","tool_name":"read_file","path":"main.go"}`,
		`{"event":"result","result":{"status":"SUCCESS","finished_reason":"STOP","structured_output":{"outcome":"done","summary":"streamed","files_changed":["main.go"],"checks_run":["go test ./..."]},"usage":{"input_tokens":100,"output_tokens":50,"total_tokens":150}}}`,
	}, "\n") + "\n"
	run := Parse(Run{Stdout: []byte(stream)})
	if p := run.Problem(); p != "" {
		t.Fatalf("Problem() = %q, want trusted", p)
	}
	if run.Envelope.ConversationID != "c-stream" || run.Report.Summary != "streamed" || run.Envelope.Usage.TotalTokens != 150 {
		t.Fatalf("parsed %+v", run)
	}

	flat := `{"event":"result","conversation_id":"c-flat","status":"SUCCESS","finished_reason":"STOP","structured_output":{"outcome":"blocked","summary":"need decision","files_changed":[],"checks_run":[],"open_questions":["which?"]},"usage":{"total_tokens":42}}`
	if got := Parse(Run{Stdout: []byte(flat)}); got.Problem() != "" || got.Envelope.ConversationID != "c-flat" {
		t.Fatalf("flat result = %+v, problem %q", got, got.Problem())
	}

	aborted := strings.Join([]string{
		`{"event":"init","conversation_id":"c-aborted"}`,
		`{"event":"step_update","step_index":1,"tool_name":"edit_file"}`,
	}, "\n")
	early := Parse(Run{ExitCode: 1, Stdout: []byte(aborted)})
	if early.Envelope.ConversationID != "c-aborted" || early.Problem() != "agy exited 1" {
		t.Fatalf("early exit = %+v, problem %q", early, early.Problem())
	}
}

func TestProblems(t *testing.T) {
	cases := map[string]struct {
		run  Run
		want string
	}{
		"stalled turn":      {Run{ExitCode: -1, Stalled: 20 * time.Minute}, "agy stalled for 20m0s without output"},
		"max duration turn": {Run{ExitCode: -1, TimedOut: 2 * time.Hour}, "agy exceeded 2h0m0s max duration"},
		// Seen in testing: SUCCESS, but the structured output was null.
		"null structured output":    {Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":null}`)}, "no structured output"},
		"missing structured output": {Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS"}`)}, "no structured output"},
		// A fix round would start a fresh conversation that never saw the brief.
		"no conversation id": {Run{Stdout: []byte(`{"status":"SUCCESS","structured_output":{"outcome":"done"}}`)}, "no conversation id"},
		"error status":       {Run{Stdout: []byte(`{"status":"ERROR","error":"boom"}`)}, `status "ERROR"`},
		"non-zero exit":      {Run{ExitCode: 1, Stdout: []byte(`{"status":"SUCCESS"}`)}, "exited 1"},
		"unparseable stdout": {Run{Stdout: []byte(`not json`)}, `status ""`},
		"unknown outcome":    {Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":{"outcome":"maybe"}}`)}, `outcome "maybe"`},
		// The task's token budget can't be kept without it.
		"no usage": {Run{Stdout: []byte(`{"conversation_id":"c","status":"SUCCESS","structured_output":{"outcome":"done"}}`)}, "no token usage"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if p := Parse(c.run).Problem(); !strings.Contains(p, c.want) {
				t.Fatalf("Problem() = %q, want it to mention %q", p, c.want)
			}
		})
	}
}

func TestDenials(t *testing.T) {
	got := Denials("some log line\n" + deniedStderr + "\n")
	if len(got) != 1 || got[0] != "write_file" {
		t.Fatalf("Denials() = %v, want [write_file]", got)
	}
	if got := Denials("nothing was denied here? no: all fine"); len(got) != 1 {
		t.Fatalf("a line mentioning 'denied' without a permission is kept verbatim, got %v", got)
	}
	if got := Denials("clean run\n"); len(got) != 0 {
		t.Fatalf("Denials() = %v, want none", got)
	}
}

func TestWatchIgnoresIdleTimerAfterResult(t *testing.T) {
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	res := `{"event":"result","status":"SUCCESS"}` + "\n"
	state.handleLine([]byte(res))
	done := make(chan struct{})
	ready := make(chan struct{})
	canceled := false
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		close(ready)
		state.watch(func() { canceled = true }, done, time.Millisecond, 0)
	}()
	<-ready
	time.Sleep(30 * time.Millisecond)
	close(done)
	wg.Wait()
	got := state.collect()
	if canceled || got.Stalled != 0 {
		t.Fatalf("watch() after result: canceled = %v, stalled = %s; want false, 0", canceled, got.Stalled)
	}
}

func TestWriteBreadcrumbWithholdsCredentials(t *testing.T) {
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	var steps bytes.Buffer
	state := newStreamState(time.Now(), &steps, maxRetainedStdout)
	line0 := `{"event":"init","conversation_id":"c-redact"}` + "\n"
	// Place the token across cleanLabel's 96-rune truncation boundary so
	// truncation cannot split it past secretscan.
	line1 := `{"event":"step_update","step_index":0,"step_type":"thinking","summary":"` + strings.Repeat("x", 80) + " " + tok + `"}` + "\n"
	line2 := `{"event":"step_update","step_index":1,"tool_name":"read_file","path":"agy.go"}` + "\n"
	state.writeStdout([]byte(line0 + line1 + line2))

	got := steps.String()
	if strings.Contains(got, "ghp_") || strings.Contains(got, strings.Repeat("x", 20)) {
		t.Fatalf("step log leaked credential-bearing step:\n%s", got)
	}
	for _, want := range []string{"init conversation=c-redact\n", "[credential withheld]\n", "step 1 read_file agy.go\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("step log = %q, want %q", got, want)
		}
	}

	var direct bytes.Buffer
	msg := "[+0.2s] step " + tok
	writeBreadcrumb(&direct, msg)
	if direct.String() != "[credential withheld]\n" {
		t.Fatalf("writeBreadcrumb() = %q, want %q", direct.String(), "[credential withheld]\n")
	}
}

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
	wantAllow = append(wantAllow, "read_file(/var/agy/staged/t1)")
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
	for _, want := range []string{"read_file(" + linkStaged + ")", "read_file(" + resolvedRealStaged + ")"} {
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
		for _, want := range []string{"read_file(/tmp/agy-staged-logs)", "read_file(/private/tmp/agy-staged-logs)"} {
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

func TestNestedStepUpdateBreadcrumbsAndDedup(t *testing.T) {
	tmp := t.TempDir()
	realWS := filepath.Join(tmp, "real-ws")
	if err := os.MkdirAll(realWS, 0o700); err != nil {
		t.Fatal(err)
	}
	resolvedWS, err := filepath.EvalSymlinks(realWS)
	if err != nil {
		t.Fatal(err)
	}
	linkWS := filepath.Join(tmp, "link-ws")
	if err := os.Symlink(realWS, linkWS); err != nil {
		t.Fatal(err)
	}

	var steps bytes.Buffer
	var progress []TurnProgress
	state := newStreamState(time.Now(), &steps, maxRetainedStdout)
	state.setWorkDir(linkWS)
	state.onProgress = func(p TurnProgress) {
		progress = append(progress, p)
	}

	lines := []string{
		`{"event":"step_update","step_update":{"conversation_id":"c-nest","step_index":261,"state":"CORTEX_STEP_STATE_ACTIVE","step_type":"tool_call","tool_info":{"name":"read_file","parameters":{"Path":"` + resolvedWS + `/internal/gitx/merge_test.go"}},"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`,
		`{"event":"step_update","step_update":{"step_index":261,"state":"CORTEX_STEP_STATE_ACTIVE","step_type":"tool_call","tool_info":{"name":"read_file","parameters":{"Path":"` + resolvedWS + `/internal/gitx/merge_test.go"}},"usage":{"input_tokens":12,"output_tokens":8,"total_tokens":20}}}`,
		`{"event":"step_update","step_update":{"step_index":261,"state":"CORTEX_STEP_STATE_DONE","step_type":"tool_call","duration_seconds":1.06,"tool_info":{"name":"read_file","parameters":{"Path":"` + linkWS + `/internal/gitx/merge_test.go"}},"usage":{"input_tokens":12,"output_tokens":18,"total_tokens":30}}}`,
		`{"event":"step_update","step_update":{"step_index":262,"state":"ERROR","duration_ms":250,"tool_calls":[{"name":"grep_search","args":{"Query":"fix lint errors"}}]}}`,
		`{"event":"step_update","step_update":{"step_index":263,"state":"QUEUED","tool_args":{"Pattern":"foo"},"tool_name":"grep_search","duration_seconds":0.5}}`,
		`{"event":"custom_note"}`,
		`{"event":"result","result":{"conversation_id":"c-nest","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":20,"output_tokens":30,"total_tokens":50}}}`,
	}
	state.writeStdout([]byte(strings.Join(lines, "\n")))
	state.collect()

	got := steps.String()
	if count := strings.Count(got, "step 261 read_file internal/gitx/merge_test.go [active]"); count != 1 {
		t.Fatalf("active step 261 written %d times, want 1:\n%s", count, got)
	}
	for _, want := range []string{
		"step 261 read_file internal/gitx/merge_test.go [active] conversation=c-nest",
		"step 261 read_file internal/gitx/merge_test.go (1.06s)",
		`step 262 grep_search "fix lint errors" [error] (250ms)`,
		"step 263 grep_search foo [queued] (0.50s)",
		"step custom_note",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("steps missing %q:\n%s", want, got)
		}
	}
	if len(progress) != 7 {
		t.Fatalf("progress events = %d, want 7", len(progress))
	}
	if progress[0].Usage == nil || progress[0].Usage.TotalTokens != 15 || !progress[0].TurnDelta || progress[0].LastStepUsage == nil || progress[0].LastStepUsage.TotalTokens != 15 {
		t.Fatalf("progress[0] = %+v, want TurnDelta=true total 15", progress[0])
	}
	if progress[2].ToolName != "read_file" || progress[2].Target != "internal/gitx/merge_test.go" || progress[2].StepState != "done" || !progress[2].TurnDelta || progress[2].Usage == nil || progress[2].Usage.TotalTokens != 30 {
		t.Fatalf("progress[2] = %+v", progress[2])
	}
	last := progress[len(progress)-1]
	if last.StepState != "result" || last.TurnDelta || last.Usage == nil || last.Usage.TotalTokens != 50 || last.LastStepUsage == nil || last.LastStepUsage.TotalTokens != 30 {
		t.Fatalf("last progress = %+v", last)
	}
}

func TestProgressWithoutStepsAndCredentialRedaction(t *testing.T) {
	tok := "ghp_" + strings.Repeat("b2C3", 9)
	var progress []TurnProgress
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	state.setWorkDir("")
	state.setWorkDir(filepath.Join(t.TempDir(), "nonexistent"))
	state.onProgress = func(p TurnProgress) {
		progress = append(progress, p)
	}
	state.writeStdout([]byte(strings.Join([]string{
		`{"event":"init","conversation_id":"c-only"}`,
		`{"event":"step_update","step_update":{"step_index":0,"tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/other/outside.go"}}}}`,
		`{"event":"step_update","step_index":1,"tool_info":{"name":"grep_search","parameters":{"Query":"` + tok + `"}}}` + "\n",
	}, "\n")))

	if len(progress) != 3 {
		t.Fatalf("progress count = %d, want 3", len(progress))
	}
	if progress[1].Target != "/other/outside.go" {
		t.Fatalf("outside path modified to %q", progress[1].Target)
	}
	if strings.Contains(progress[2].Breadcrumb, "ghp_") || strings.Contains(progress[2].Target, "ghp_") {
		t.Fatalf("TurnProgress leaked credential: %+v", progress[2])
	}
	if progress[2].Breadcrumb != withheldBreadcrumb || progress[2].Target != withheldBreadcrumb || progress[2].ToolName != "" {
		t.Fatalf("credential TurnProgress = %+v, want redacted", progress[2])
	}
	if got := cleanLabel(tok, 48); got != withheldBreadcrumb {
		t.Fatalf("cleanLabel(token) = %q, want %q", got, withheldBreadcrumb)
	}
}

func TestParseFallbackUsageFromStepUpdate(t *testing.T) {
	aborted := strings.Join([]string{
		`{"event":"init","conversation_id":"c-partial"}`,
		`{"event":"step_update","step_update":{"step_index":4,"state":"ACTIVE","usage":{"input_tokens":80,"output_tokens":40,"total_tokens":120}}}`,
	}, "\n") + "\n"
	got := Parse(Run{ExitCode: 1, Stdout: []byte(aborted)})
	if got.Envelope.Usage == nil || got.Envelope.Usage.TotalTokens != 120 || !got.UsageIsTurnDelta {
		t.Fatalf("fallback usage = %+v, UsageIsTurnDelta=%v, want 120, true", got.Envelope.Usage, got.UsageIsTurnDelta)
	}
	if got.Problem() != "agy exited 1" {
		t.Fatalf("Problem() = %q, want agy exited 1", got.Problem())
	}

	// A successful run whose terminal result omits usage must stay untrusted even
	// when earlier step_update events reported intra-turn usage.
	noResultUsage := strings.Join([]string{
		`{"event":"init","conversation_id":"c-no-final-usage"}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"total_tokens":120}}}`,
		`{"event":"result","result":{"status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]}}}`,
	}, "\n") + "\n"
	missing := Parse(Run{Stdout: []byte(noResultUsage)})
	if missing.Envelope.Usage != nil || missing.UsageIsTurnDelta {
		t.Fatalf("SUCCESS without result usage kept Envelope.Usage = %+v, UsageIsTurnDelta=%v, want nil, false", missing.Envelope.Usage, missing.UsageIsTurnDelta)
	}
	if gotProb := missing.Problem(); gotProb != "agy reported no token usage" {
		t.Fatalf("Problem() = %q, want agy reported no token usage", gotProb)
	}

	// collect carries accumulated multi-step usage past maxRetainedStdout into Parse for failed runs.
	state := newStreamState(time.Now(), nil, 128)
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","usage":{"total_tokens":50}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","path":"` + strings.Repeat("x/", 80) + `file.go","usage":{"total_tokens":340}}}` + "\n"))
	collected := state.collect()
	collected.ExitCode = 1
	parsed := Parse(collected)
	if parsed.Envelope.Usage == nil || parsed.Envelope.Usage.TotalTokens != 390 || !parsed.UsageIsTurnDelta {
		t.Fatalf("parsed usage after stdout cap = %+v, UsageIsTurnDelta=%v, want 390, true", parsed.Envelope.Usage, parsed.UsageIsTurnDelta)
	}
}

func TestStreamStateAccumulatesMultiStepUsageAndPreservesLastStepAndContext(t *testing.T) {
	var progress []TurnProgress
	state := newStreamState(time.Now(), nil, maxRetainedStdout)
	state.onProgress = func(p TurnProgress) {
		progress = append(progress, p)
	}

	// Multi-step stream with repeated step_index 1 (replaces prior), distinct step_index 2
	// (smaller thinking tokens than step 1), an unindexed step_update, and terminal result.
	lines := []string{
		`{"event":"init","conversation_id":"c-multi"}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","usage":{"input_tokens":1000,"output_tokens":100,"thinking_tokens":50,"cache_read_tokens":20000,"total_tokens":1100}}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"input_tokens":2000,"output_tokens":400,"thinking_tokens":300,"cache_read_tokens":25000,"total_tokens":2400}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","usage":{"input_tokens":1500,"output_tokens":250,"thinking_tokens":120,"cache_read_tokens":82000,"total_tokens":1750}}}`,
		`{"event":"step_update","step_update":{"state":"DONE","usage":{"input_tokens":500,"output_tokens":50,"thinking_tokens":30,"cache_read_tokens":10000,"total_tokens":550}}}`,
		`{"event":"result","result":{"conversation_id":"c-multi","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":26127,"output_tokens":1422,"thinking_tokens":450,"cache_read_tokens":117000,"total_tokens":27549}}}`,
	}
	state.writeStdout([]byte(strings.Join(lines, "\n") + "\n"))
	collected := state.collect()
	parsed := Parse(collected)

	if len(progress) != 6 {
		t.Fatalf("progress len = %d, want 6", len(progress))
	}
	// init has nil Usage and TurnDelta=false.
	if progress[0].Usage != nil || progress[0].TurnDelta || progress[0].LastStepUsage != nil {
		t.Fatalf("init progress = %+v", progress[0])
	}
	// Step 1 ACTIVE -> 1100.
	if !progress[1].TurnDelta || progress[1].Usage.TotalTokens != 1100 || progress[1].LastStepUsage.TotalTokens != 1100 {
		t.Fatalf("step 1 active = %+v", progress[1])
	}
	// Step 1 DONE replaces step 1 ACTIVE (no double count) -> 2400.
	if !progress[2].TurnDelta || progress[2].Usage.TotalTokens != 2400 || progress[2].Usage.ThinkingTokens != 300 || progress[2].LastStepUsage.TotalTokens != 2400 {
		t.Fatalf("step 1 done = %+v", progress[2])
	}
	// Step 2 DONE accumulates monotonically (2400 + 1750 = 4150, thinking 300 + 120 = 420), while LastStepUsage is step 2 alone.
	if !progress[3].TurnDelta || progress[3].Usage.TotalTokens != 4150 || progress[3].Usage.InputTokens != 3500 || progress[3].Usage.OutputTokens != 650 || progress[3].Usage.ThinkingTokens != 420 || progress[3].Usage.CacheReadTokens != 107000 {
		t.Fatalf("step 2 accumulated = %+v", progress[3].Usage)
	}
	if progress[3].LastStepUsage == nil || progress[3].LastStepUsage.TotalTokens != 1750 || progress[3].LastStepUsage.ThinkingTokens != 120 {
		t.Fatalf("step 2 LastStepUsage = %+v", progress[3].LastStepUsage)
	}
	// Unindexed step adds onto accumulated total (4150 + 550 = 4700).
	if !progress[4].TurnDelta || progress[4].Usage.TotalTokens != 4700 || progress[4].LastStepUsage.TotalTokens != 550 {
		t.Fatalf("unindexed step = %+v", progress[4])
	}
	// Terminal result emits cumulative conversation total with TurnDelta=false and preserves LastStepUsage.
	if progress[5].TurnDelta || progress[5].StepState != "result" || progress[5].Usage.TotalTokens != 27549 || progress[5].LastStepUsage == nil || progress[5].LastStepUsage.TotalTokens != 550 {
		t.Fatalf("result progress = %+v", progress[5])
	}
	if parsed.Problem() != "" || parsed.UsageIsTurnDelta || parsed.Envelope.Usage.TotalTokens != 27549 {
		t.Fatalf("parsed result = %+v, problem=%q", parsed, parsed.Problem())
	}
	// ContextTokens stays single-step (latest step's input + cache_read = 500 + 10000 = 10500), never accumulated sum.
	if parsed.ContextTokens != 10500 {
		t.Fatalf("parsed.ContextTokens = %d, want 10500", parsed.ContextTokens)
	}

	// Direct Parse on stalled multi-step NDJSON without result sums distinct steps, deduplicates repeated step_index,
	// sets UsageIsTurnDelta=true, and preserves single-step ContextTokens.
	stalledStream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-stall"}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ACTIVE","usage":{"input_tokens":5000,"output_tokens":200,"thinking_tokens":100,"cache_read_tokens":40000,"total_tokens":5200}}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"input_tokens":6000,"output_tokens":300,"thinking_tokens":150,"cache_read_tokens":45000,"total_tokens":6300}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","usage":{"input_tokens":4000,"output_tokens":200,"thinking_tokens":80,"cache_read_tokens":80000,"total_tokens":4200}}}`,
	}, "\n") + "\n"
	stalledParsed := Parse(Run{Stalled: time.Minute, Stdout: []byte(stalledStream)})
	wantStalled := Usage{InputTokens: 10000, OutputTokens: 500, ThinkingTokens: 230, CacheReadTokens: 125000, TotalTokens: 10500}
	if !stalledParsed.UsageIsTurnDelta || stalledParsed.Envelope.Usage == nil || *stalledParsed.Envelope.Usage != wantStalled || stalledParsed.ContextTokens != 84000 {
		t.Fatalf("stalledParsed = Usage:%+v TurnDelta:%v ContextTokens:%d; want %+v, true, 84000", stalledParsed.Envelope.Usage, stalledParsed.UsageIsTurnDelta, stalledParsed.ContextTokens, wantStalled)
	}
}

func TestRunTurnOptsStreamsProgressAndUsesRunnerSteps(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "fake-agy")
	script := "#!/bin/sh\n" +
		"echo '{\"event\":\"init\",\"conversation_id\":\"c-live\"}'\n" +
		"echo '{\"event\":\"step_update\",\"step_update\":{\"step_index\":1,\"state\":\"DONE\",\"duration_seconds\":0.25,\"tool_info\":{\"name\":\"read_file\",\"parameters\":{\"Path\":\"main.go\"}},\"usage\":{\"total_tokens\":77}}}'\n" +
		"echo '{\"event\":\"result\",\"result\":{\"status\":\"SUCCESS\",\"structured_output\":{\"outcome\":\"done\",\"summary\":\"ok\",\"files_changed\":[\"main.go\"],\"checks_run\":[]},\"usage\":{\"total_tokens\":99}}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var runnerSteps bytes.Buffer
	r := Runner{Bin: bin, SchemaPath: filepath.Join(dir, "schema.json"), Steps: &runnerSteps}
	var seen []TurnProgress
	run, err := r.RunTurnOpts(context.Background(), dir, "hi", "", TurnOpts{
		OnProgress: func(p TurnProgress) {
			seen = append(seen, p)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Problem() != "" || run.Envelope.Usage == nil || run.Envelope.Usage.TotalTokens != 99 {
		t.Fatalf("run = %+v, problem=%q", run, run.Problem())
	}
	if !strings.Contains(runnerSteps.String(), "step 1 read_file main.go (0.25s)") {
		t.Fatalf("runnerSteps = %q", runnerSteps.String())
	}
	if len(seen) != 3 || seen[1].Usage == nil || seen[1].Usage.TotalTokens != 77 || seen[2].Usage.TotalTokens != 99 {
		t.Fatalf("seen progress = %+v", seen)
	}
}

func TestEnvelopeErrorDetailAndProblem(t *testing.T) {
	tok := "ghp_" + strings.Repeat("d4E5", 9)
	cases := map[string]struct {
		raw  json.RawMessage
		want string
	}{
		"empty":           {nil, ""},
		"null":            {json.RawMessage(`null`), ""},
		"blank string":    {json.RawMessage(`"  \n\t "`), ""},
		"empty object":    {json.RawMessage(`{}`), ""},
		"non message":     {json.RawMessage(`123`), ""},
		"string":          {json.RawMessage(`"failed to start conversation:\n\tbackend returned an empty conversation id"`), "failed to start conversation: backend returned an empty conversation id"},
		"message object":  {json.RawMessage(`{"message":"503 Service Unavailable"}`), "503 Service Unavailable"},
		"long string":     {json.RawMessage(`"` + strings.Repeat("a", maxErrorDetailRunes+10) + `"`), strings.Repeat("a", maxErrorDetailRunes) + "..."},
		"secret past cap": {json.RawMessage(`"` + strings.Repeat("x", maxErrorDetailRunes+20) + " " + tok + `"`), withheldBreadcrumb},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := (Envelope{Error: tc.raw}).ErrorDetail(); got != tc.want {
				t.Fatalf("ErrorDetail() = %q, want %q", got, tc.want)
			}
		})
	}

	rExitNoErr := Run{ExitCode: 2, Envelope: Envelope{Status: "ERROR"}}
	if got := rExitNoErr.Problem(); got != "agy exited 2" {
		t.Fatalf("exit without detail Problem() = %q", got)
	}
	rExitWithErr := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"failed to start conversation: backend returned an empty conversation id"`)}}
	if got := rExitWithErr.Problem(); got != "agy exited 1: failed to start conversation: backend returned an empty conversation id" {
		t.Fatalf("exit with detail Problem() = %q", got)
	}
	rStatusWithErr := Run{Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`{"message":"connection reset"}`)}}
	if got := rStatusWithErr.Problem(); got != `agy status "ERROR": connection reset` {
		t.Fatalf("status with detail Problem() = %q", got)
	}
	rStatusSecret := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"bad auth ` + tok + `"`)}}
	if got := rStatusSecret.Problem(); got != "agy exited 1: [credential withheld]" || strings.Contains(got, "ghp_") {
		t.Fatalf("secret Problem() = %q", got)
	}
}

func TestDefaultSleepRespectsTimerAndContext(t *testing.T) {
	if err := defaultSleep(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("defaultSleep(1ms) = %v, want nil", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultSleep(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("defaultSleep(canceled) = %v, want context.Canceled", err)
	}
	transientRun := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"failed to start conversation"`)}}
	if shouldRetryStartup(transientRun, false, context.Canceled) {
		t.Fatal("shouldRetryStartup() with cancelled context = true, want false")
	}
	if shouldRetryStartup(Run{ExitCode: 1, Stalled: time.Second, Envelope: transientRun.Envelope}, false, nil) {
		t.Fatal("shouldRetryStartup() with Stalled = true, want false")
	}
	if shouldRetryStartup(Run{ExitCode: 1, TimedOut: time.Second, Envelope: transientRun.Envelope}, false, nil) {
		t.Fatal("shouldRetryStartup() with TimedOut = true, want false")
	}
	if shouldRetryStartup(Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: transientRun.Envelope.Error, Usage: &Usage{TotalTokens: 5}}}, false, nil) {
		t.Fatal("shouldRetryStartup() with nonzero TotalTokens = true, want false")
	}
	if shouldRetryStartup(Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: transientRun.Envelope.Error, Usage: &Usage{CacheReadTokens: 10}}}, false, nil) {
		t.Fatal("shouldRetryStartup() with nonzero CacheReadTokens = true, want false")
	}
	longPerm := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"` + strings.Repeat("x", maxErrorDetailRunes+20) + ` 401 unauthorized"`)}}
	if shouldRetryStartup(longPerm, false, nil) {
		t.Fatal("shouldRetryStartup() missed permanent error suffix past truncation cap")
	}
	longTrans := Run{ExitCode: 1, Envelope: Envelope{Status: "ERROR", Error: json.RawMessage(`"` + strings.Repeat("x", maxErrorDetailRunes+20) + ` 503 service unavailable"`)}}
	if !shouldRetryStartup(longTrans, false, nil) {
		t.Fatal("shouldRetryStartup() missed transient error suffix past truncation cap")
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

func TestContextTokensExtractionAndRetentionCap(t *testing.T) {
	// Live streamState tracks input + cache_read on non-result step_update events
	// even past maxRetainedStdout and ignores total-only steps, text deltas, and
	// terminal result cumulative totals.
	state := newStreamState(time.Now(), nil, 128)
	state.writeStdout([]byte(`{"event":"init","conversation_id":"c-ctx"}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","usage":{"input_tokens":1000,"cache_read_tokens":20000,"output_tokens":50,"total_tokens":1050}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","path":"` + strings.Repeat("dir/", 40) + `big.go","usage":{"input_tokens":2500,"cache_read_tokens":88000,"output_tokens":100,"total_tokens":2600}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":3,"state":"DONE","usage":{"total_tokens":3000}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":4,"step_type":"text_delta","text_delta":"hi","usage":{"input_tokens":500,"cache_read_tokens":500,"total_tokens":500}}}` + "\n"))
	state.writeStdout([]byte(`{"event":"result","result":{"conversation_id":"c-ctx","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":500000,"cache_read_tokens":900000,"output_tokens":4000,"total_tokens":504000}}}` + "\n"))

	collected := state.collect()
	if collected.ContextTokens != 90500 {
		t.Fatalf("collect().ContextTokens = %d, want 90500", collected.ContextTokens)
	}
	parsed := Parse(collected)
	if parsed.Problem() != "" || parsed.ContextTokens != 90500 {
		t.Fatalf("Parse(collected) = ContextTokens %d, problem %q; want 90500, empty", parsed.ContextTokens, parsed.Problem())
	}

	// Parse extracts step_update context tokens when run.ContextTokens is 0,
	// clamping negative values and ignoring text_delta and terminal result usage.
	stream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-parse"}`,
		`{"event":"step_update","step_index":1,"usage":{"input_tokens":-10,"cache_read_tokens":42000,"total_tokens":42000}}`,
		`{"event":"step_update","step_index":2,"step_type":"text_delta","text_delta":"x","usage":{"input_tokens":99999,"cache_read_tokens":99999}}`,
		`{"event":"result","result":{"status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":250000,"cache_read_tokens":400000,"total_tokens":250000}}}`,
	}, "\n") + "\n"
	fromStream := Parse(Run{Stdout: []byte(stream)})
	if fromStream.Problem() != "" || fromStream.ContextTokens != 42000 {
		t.Fatalf("Parse(stream) = ContextTokens %d, problem %q; want 42000", fromStream.ContextTokens, fromStream.Problem())
	}

	// Result-only NDJSON and single-object envelopes leave ContextTokens at 0
	// rather than falling back to cumulative Envelope.Usage.
	resultOnly := `{"event":"result","conversation_id":"c-res","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":120000,"cache_read_tokens":300000,"total_tokens":120000}}` + "\n"
	if got := Parse(Run{Stdout: []byte(resultOnly)}); got.ContextTokens != 0 {
		t.Fatalf("Parse(resultOnly).ContextTokens = %d, want 0", got.ContextTokens)
	}
	singleObj := `{"conversation_id":"c-obj","status":"SUCCESS","structured_output":{"outcome":"done","summary":"ok","files_changed":[],"checks_run":[]},"usage":{"input_tokens":120000,"cache_read_tokens":300000,"total_tokens":120000}}`
	if got := Parse(Run{ContextTokens: -5, Stdout: []byte(singleObj)}); got.ContextTokens != 0 {
		t.Fatalf("Parse(singleObj).ContextTokens = %d, want 0", got.ContextTokens)
	}
}

func TestParseAndStreamDeniedDetailsAndRedaction(t *testing.T) {
	cmdDeniedStderr := `jetski: no output produced — a tool required the "command" permission that headless mode cannot prompt for, so it was auto-denied.`
	mcpDeniedStderr := `jetski: no output produced — a tool required the "mcp" permission that headless mode cannot prompt for, so it was auto-denied.`
	tok := "gh" + "p_" + strings.Repeat("a1B2", 9)

	// 1. Clean run without denials leaves DeniedDetails nil even when a tool step stays active.
	activeCmdStream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-clean"}`,
		`{"event":"step_update","step_update":{"step_index":0,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn Triage( internal/"}}}}`,
	}, "\n") + "\n"
	if got := Parse(Run{Stdout: []byte(activeCmdStream)}); len(got.DeniedDetails) != 0 {
		t.Fatalf("Parse(no denial).DeniedDetails = %q, want empty", got.DeniedDetails)
	}

	// 2. Direct Parse extracts failed/aborted matching tool command line, ignores unrelated
	// earlier tool errors, and preserves command line when a follow-up ERROR omits args.
	matchedStream := strings.Join([]string{
		`{"event":"init","conversation_id":"c-cmd"}`,
		`{"event":"step_update","step_update":{"step_index":0,"state":"DONE","tool_info":{"name":"read_file","parameters":{"Path":"main.go"}}}}`,
		`{"event":"step_update","step_update":{"step_index":1,"state":"ERROR","tool_info":{"name":"read_file","parameters":{"Path":"missing.go"}}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn Triage( internal/"}}}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"ERROR","tool_name":"run_command"}}`,
		`{"event":"result","result":{"conversation_id":"c-cmd","status":"SUCCESS","usage":{"total_tokens":100}}}`,
	}, "\n") + "\n"
	gotCmd := Parse(Run{Stdout: []byte(matchedStream), Stderr: cmdDeniedStderr})
	if !slices.Equal(gotCmd.Denied, []string{"command"}) {
		t.Fatalf("Denied = %q, want [command]", gotCmd.Denied)
	}
	if !slices.Equal(gotCmd.DeniedDetails, []string{"run_command: grep -rn Triage( internal/"}) {
		t.Fatalf("DeniedDetails = %q, want [run_command: grep -rn Triage( internal/]", gotCmd.DeniedDetails)
	}

	// 3. Unindexed tool_calls extraction, MCP ServerName/ToolName extraction, and write_file/edit_file upgrade.
	unindexedStream := `{"event":"step_update","tool_calls":[{"name":"run_command","args":{"command_line":"grep -n +1 internal/"}}]}` + "\n"
	if got := Parse(Run{Stdout: []byte(unindexedStream), Stderr: cmdDeniedStderr}); !slices.Equal(got.DeniedDetails, []string{"run_command: grep -n +1 internal/"}) {
		t.Fatalf("unindexed DeniedDetails = %q", got.DeniedDetails)
	}
	mcpStream := `{"event":"step_update","step_index":1,"state":"ACTIVE","tool_name":"call_mcp_tool","tool_args":{"ServerName":"atlassian","ToolName":"getJiraIssue"}}` + "\n"
	if got := Parse(Run{Stdout: []byte(mcpStream), Stderr: mcpDeniedStderr}); !slices.Equal(got.DeniedDetails, []string{"call_mcp_tool: atlassian/getJiraIssue"}) {
		t.Fatalf("mcp DeniedDetails = %q", got.DeniedDetails)
	}
	upgradeStream := strings.Join([]string{
		`{"event":"step_update","step_index":1,"state":"ACTIVE","tool_name":"edit_file"}`,
		`{"event":"step_update","step_index":1,"state":"ERROR","tool_name":"edit_file","tool_args":{"Path":"/outside/a.go"}}`,
	}, "\n") + "\n"
	if got := Parse(Run{Stdout: []byte(upgradeStream), Stderr: deniedStderr}); !slices.Equal(got.DeniedDetails, []string{"edit_file: /outside/a.go"}) {
		t.Fatalf("write_file upgrade DeniedDetails = %q", got.DeniedDetails)
	}

	// 4. Pass 2 fallback: uncompleted step with unmapped verbatim stderr denial line.
	verbatimStream := `{"event":"step_update","step_index":0,"state":"ACTIVE","tool_name":"custom_tool","path":"/outside/secret.txt"}` + "\n"
	if got := Parse(Run{Stdout: []byte(verbatimStream), Stderr: "headless mode denied the action\n"}); !slices.Equal(got.DeniedDetails, []string{"custom_tool: /outside/secret.txt"}) {
		t.Fatalf("verbatim fallback DeniedDetails = %q", got.DeniedDetails)
	}

	// 5. Pass 3 fallback: all steps marked DONE falls back to the last step matching the denied permission.
	allDoneStream := strings.Join([]string{
		`{"event":"step_update","step_index":0,"state":"DONE","tool_name":"run_command","tool_args":{"Command":"ls"}}`,
		`{"event":"step_update","step_index":1,"state":"DONE","tool_name":"run_command","tool_args":{"command":"grep -n Usage() internal/"}}`,
		`{"event":"step_update","step_index":2,"state":"DONE","tool_name":"read_file","path":"README.md"}`,
	}, "\n") + "\n"
	if got := Parse(Run{Stdout: []byte(allDoneStream), Stderr: cmdDeniedStderr}); !slices.Equal(got.DeniedDetails, []string{"run_command: grep -n Usage() internal/"}) {
		t.Fatalf("all-done fallback DeniedDetails = %q", got.DeniedDetails)
	}

	// 6. Bounding (maxDeniedDetails, maxDeniedDetailRunes), deduplication, single-line normalization,
	// and secretscan redaction BEFORE rune truncation.
	boundedStream := strings.Join([]string{
		`{"event":"step_update","step_index":0,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"cmd-0"}}}`,
		`{"event":"step_update","step_index":1,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"cmd-1"}}}`,
		`{"event":"step_update","step_index":2,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"cmd-1"}}}`,
		`{"event":"step_update","step_index":3,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"` + strings.Repeat("a", maxDeniedDetailRunes+20) + `"}}}`,
		`{"event":"step_update","step_index":4,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"` + strings.Repeat("x", maxDeniedDetailRunes+20) + ` ` + tok + `"}}}`,
		`{"event":"step_update","step_index":5,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn\nfoo\tbar ."}}}`,
	}, "\n") + "\n"
	gotBounded := Parse(Run{Stdout: []byte(boundedStream), Stderr: cmdDeniedStderr})
	wantBounded := []string{
		"run_command: cmd-1",
		"run_command: " + strings.Repeat("a", maxDeniedDetailRunes-len("run_command: ")) + "...",
		withheldBreadcrumb,
		"run_command: grep -rn foo bar .",
	}
	if !slices.Equal(gotBounded.DeniedDetails, wantBounded) {
		t.Fatalf("bounded DeniedDetails = %q, want %q", gotBounded.DeniedDetails, wantBounded)
	}
	if strings.Contains(strings.Join(gotBounded.DeniedDetails, "\n"), "gh"+"p_") {
		t.Fatalf("DeniedDetails leaked credential: %q", gotBounded.DeniedDetails)
	}

	// 7. Live streamState preserves DeniedDetails past maxRetainedStdout into Parse.
	state := newStreamState(time.Now(), nil, 128)
	state.writeStdout([]byte(`{"event":"init","conversation_id":"c-cap"}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":1,"state":"DONE","path":"` + strings.Repeat("dir/", 40) + `big.go"}}` + "\n"))
	state.writeStdout([]byte(`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","tool_info":{"name":"run_command","parameters":{"CommandLine":"grep -rn Triage( internal/"}}}}` + "\n"))
	state.writeStderr([]byte(cmdDeniedStderr + "\n"))
	collected := state.collect()
	parsed := Parse(collected)
	if !slices.Equal(parsed.Denied, []string{"command"}) || !slices.Equal(parsed.DeniedDetails, []string{"run_command: grep -rn Triage( internal/"}) {
		t.Fatalf("capped stream Parse = Denied:%q DeniedDetails:%q", parsed.Denied, parsed.DeniedDetails)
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
