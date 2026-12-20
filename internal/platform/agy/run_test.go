package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for agy. Started with AGY_FAKE set,
// it records how it was started there, runs any scripted stream actions in
// AGY_FAKE_SCRIPT, prints AGY_FAKE_STDOUT and AGY_FAKE_STDERR, and exits with
// AGY_FAKE_EXIT.
func TestMain(m *testing.M) {
	if pidFile := os.Getenv("AGY_FAKE_CHILD"); pidFile != "" {
		tmp := pidFile + ".tmp"
		if err := os.WriteFile(tmp, []byte(strconv.Itoa(os.Getpid())), 0o600); err == nil {
			_ = os.Rename(tmp, pidFile)
		}
		time.Sleep(15 * time.Second)
		os.Exit(0)
	}
	if out := os.Getenv("AGY_FAKE"); out != "" {
		os.Exit(fakeAgy(out))
	}
	os.Exit(m.Run())
}

// started is how the fake agy was started.
type started struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
}

type fakeAction struct {
	SleepMillis int    `json:"sleep_ms,omitempty"`
	Stdout      string `json:"stdout,omitempty"`
	Stderr      string `json:"stderr,omitempty"`
	SpawnChild  string `json:"spawn_child,omitempty"`
}

func fakeAgy(out string) int {
	dir, _ := os.Getwd()
	b, _ := json.Marshal(started{Args: os.Args[1:], Env: os.Environ(), Dir: dir})
	if err := os.WriteFile(out, b, 0o600); err != nil {
		return 99
	}
	if raw := os.Getenv("AGY_FAKE_SCRIPT"); raw != "" {
		var actions []fakeAction
		if err := json.Unmarshal([]byte(raw), &actions); err != nil {
			return 98
		}
		for _, a := range actions {
			if a.SpawnChild != "" {
				exe, _ := os.Executable()
				child := exec.CommandContext(context.Background(), exe)
				child.Env = append(os.Environ(), "AGY_FAKE_CHILD="+a.SpawnChild)
				_ = child.Start()
				for i := range 300 {
					if _, err := os.Stat(a.SpawnChild); err == nil {
						break
					}
					if i%5 == 0 {
						_, _ = os.Stderr.WriteString("waiting for child\n")
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			if a.SleepMillis > 0 {
				time.Sleep(time.Duration(a.SleepMillis) * time.Millisecond)
			}
			if a.Stdout != "" {
				_, _ = os.Stdout.WriteString(a.Stdout)
			}
			if a.Stderr != "" {
				_, _ = os.Stderr.WriteString(a.Stderr)
			}
		}
	}
	fmt.Print(os.Getenv("AGY_FAKE_STDOUT"))
	fmt.Fprint(os.Stderr, os.Getenv("AGY_FAKE_STDERR"))
	if seqRaw := os.Getenv("AGY_FAKE_SEQ"); seqRaw != "" {
		var steps []struct {
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
			ExitCode int    `json:"exit"`
		}
		if err := json.Unmarshal([]byte(seqRaw), &steps); err != nil {
			return 97
		}
		idx := 0
		countFile := os.Getenv("AGY_FAKE_SEQ_COUNT")
		if b, err := os.ReadFile(countFile); err == nil {
			idx, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		_ = os.WriteFile(countFile, []byte(strconv.Itoa(idx+1)), 0o600)
		if idx < len(steps) {
			_, _ = os.Stdout.WriteString(steps[idx].Stdout)
			_, _ = os.Stderr.WriteString(steps[idx].Stderr)
			return steps[idx].ExitCode
		}
	}
	code, _ := strconv.Atoi(os.Getenv("AGY_FAKE_EXIT"))
	return code
}

// fake is a Runner that starts the fake agy, and where it records its start.
func fake(t *testing.T, env ...string) (Runner, string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "started.json")
	return Runner{Bin: bin, Timeout: time.Minute, SchemaPath: "/state/schemas/report.json",
		Env: append([]string{"AGY_FAKE=" + out}, env...)}, out
}

func scriptEnv(t *testing.T, actions ...fakeAction) string {
	t.Helper()
	b, err := json.Marshal(actions)
	if err != nil {
		t.Fatal(err)
	}
	return "AGY_FAKE_SCRIPT=" + string(b)
}

func startedAs(t *testing.T, out string) started {
	t.Helper()
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("agy never started: %v", err)
	}
	var s started
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// The brief is untrusted text: it reaches agy as one argument, never
// through a shell.
const brief = "Fix the sitemap.\n$(touch /tmp/pwned) `id`; rm -rf ~ && echo \"quoted\" 'single' --yolo"

func TestRunStartsAgyWithItsFlagsAndNoOthers(t *testing.T) {
	r, out := fake(t)
	r.Model, r.Settings, r.Sandbox = "gemini-3.8-flash-high", ReadOnlySettings(), true
	if _, err := r.Run(t.Context(), t.TempDir(), brief, "conv-1"); err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", brief, "--output-format", "stream-json", "--json-schema", "/state/schemas/report.json",
		"--print-timeout", "0s", "--model", "gemini-3.8-flash-high", "--settings", ReadOnlySettings(), "--sandbox", "--conversation", "conv-1"}
	if got := startedAs(t, out).Args; !slices.Equal(got, want) {
		t.Fatalf("args = %q\nwant   %q", got, want)
	}

	// Without a model, settings, the sandbox or a conversation, those flags are left out.
	r, out = fake(t)
	if _, err := r.Run(t.Context(), t.TempDir(), brief, ""); err != nil {
		t.Fatal(err)
	}
	want = []string{"-p", brief, "--output-format", "stream-json", "--json-schema", "/state/schemas/report.json", "--print-timeout", "0s"}
	if got := startedAs(t, out).Args; !slices.Equal(got, want) {
		t.Fatalf("args = %q\nwant   %q", got, want)
	}
}

func TestRunGivesAgyAScrubbedEnvironment(t *testing.T) {
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "SSH_AUTH_SOCK", "GOOGLE_API_KEY", "CODERABBIT_API_KEY"} {
		t.Setenv(k, "secret-"+k)
	}
	r, out := fake(t, "NO_UPDATE_NOTIFIER=1")
	if _, err := r.Run(t.Context(), t.TempDir(), brief, ""); err != nil {
		t.Fatal(err)
	}
	env := startedAs(t, out).Env
	for _, kv := range env {
		if strings.Contains(kv, "secret-") {
			t.Errorf("agy got %s", strings.SplitN(kv, "=", 2)[0])
		}
	}
	if !slices.Contains(env, "NO_UPDATE_NOTIFIER=1") {
		t.Errorf("env = %q; the runner's own additions are passed", env)
	}
}

func TestRunRunsInTheCheckout(t *testing.T) {
	r, out := fake(t)
	dir := t.TempDir()
	if _, err := r.Run(t.Context(), dir, brief, ""); err != nil {
		t.Fatal(err)
	}
	got, _ := filepath.EvalSymlinks(startedAs(t, out).Dir)
	if want, _ := filepath.EvalSymlinks(dir); got != want {
		t.Fatalf("agy ran in %s, not %s", got, want)
	}
}

func TestRunReadsWhatAgySaid(t *testing.T) {
	r, _ := fake(t,
		`AGY_FAKE_STDOUT={"conversation_id":"c1","status":"SUCCESS","response":"added lastmod","structured_output":{"outcome":"done","summary":"added lastmod","files_changed":["a"],"checks_run":[]},"usage":{"total_tokens":1234}}`,
		"AGY_FAKE_STDERR="+deniedStderr)
	run, err := r.Run(t.Context(), t.TempDir(), brief, "")
	if err != nil {
		t.Fatal(err)
	}
	if run.Problem() != "" || run.Report.Summary != "added lastmod" || run.Envelope.Usage.TotalTokens != 1234 {
		t.Fatalf("run = %+v, problem %q", run, run.Problem())
	}
	if !slices.Equal(run.Denied, []string{"write_file"}) {
		t.Fatalf("denied = %q; stderr names what agy auto-denied", run.Denied)
	}
}

func TestRunReportsAgysExitCodeAsTheRunsOwn(t *testing.T) {
	r, _ := fake(t, "AGY_FAKE_EXIT=3", `AGY_FAKE_STDOUT={"status":"SUCCESS"}`)
	run, err := r.Run(t.Context(), t.TempDir(), brief, "")
	if err != nil || run.ExitCode != 3 || run.Problem() != "agy exited 3" {
		t.Fatalf("Run() = %+v, %v; a failed agy is a run that can't be trusted, not an error", run, err)
	}
}

func TestRunFailsWhenAgyWontStart(t *testing.T) {
	r := Runner{Bin: filepath.Join(t.TempDir(), "no-agy"), Timeout: time.Minute}
	if _, err := r.Run(t.Context(), t.TempDir(), brief, ""); err == nil || !strings.Contains(err.Error(), "start agy") {
		t.Fatalf("Run() = %v", err)
	}
}

type flushRecorder struct {
	buf     bytes.Buffer
	flushes int
}

func (f *flushRecorder) Write(p []byte) (int, error) {
	return f.buf.Write(p)
}

func (f *flushRecorder) Flush() error {
	f.flushes++
	return nil
}

func TestRunStreamsBreadcrumbsAndBoundsRetainedStdout(t *testing.T) {
	longPath := "internal/" + strings.Repeat("deep/", 24) + "target.go"
	stream := strings.Join([]string{
		`{"event":"init"}`,
		"",
		`{"event":"step_update","conversation_id":"conv-live","step_index":0,"step_type":"tool_call","tool_name":"read_file","tool_args":{"Path":"internal/agy/agy.go","Content":"SECRET_FILE_BODY"},"state":"DONE","duration_ms":45}`,
		`{"event":"step_update","step_index":1,"tool_calls":[{"name":"run_command","args":{"CommandLine":"echo SECRET_CMD_ARG","toolSummary":"Unit\ntest\texecution"}}],"status":"RUNNING","duration_seconds":1.25}`,
		`{"event":"step_update","step_type":"thinking","summary":"` + longPath + `"}`,
		`{"event":"step_update","step_type":"text_delta","delta":"CHUNK_SECRET_DELTA"}`,
		`{"event":"text_delta","text_delta":"MORE_DELTA"}`,
		`{"event":"result","result":{"conversation_id":"conv-live","status":"SUCCESS","response":"streamed ok","finished_reason":"STOP","structured_output":{"outcome":"done","summary":"streamed ok","files_changed":["internal/agy/agy.go"],"checks_run":["go test ./..."]},"usage":{"input_tokens":200,"output_tokens":80,"total_tokens":280}}}`,
	}, "\n") + "\n"

	r, _ := fake(t, "AGY_FAKE_STDOUT="+stream, "AGY_FAKE_STDERR="+deniedStderr)
	r.Timeout, r.MaxDuration = 0, 0
	r.maxStdout = 160
	steps := &flushRecorder{}

	run, err := r.RunWithSteps(t.Context(), t.TempDir(), brief, "", steps)
	if err != nil {
		t.Fatal(err)
	}
	if p := run.Problem(); p != "" {
		t.Fatalf("Problem() = %q, want trusted", p)
	}
	if strings.Contains(string(run.Stdout), "CHUNK_SECRET_DELTA") || strings.Contains(string(run.Stdout), "MORE_DELTA") {
		t.Fatalf("Stdout retained text_delta fragments: %s", run.Stdout)
	}
	if !strings.Contains(string(run.Stdout), `"event":"result"`) {
		t.Fatalf("Stdout dropped terminal result line: %s", run.Stdout)
	}
	if len(run.Stdout) > 600 {
		t.Fatalf("Stdout len = %d, want non-result lines capped near 160 bytes plus result", len(run.Stdout))
	}

	log := steps.buf.String()
	for _, want := range []string{
		"init\n",
		`step 0 read_file internal/agy/agy.go (45ms) conversation=conv-live`,
		`step 1 run_command "Unit test execution" [active] (1.25s)`,
		`step thinking internal/`,
		`de...`,
		`result status=SUCCESS finished_reason=STOP conversation=conv-live tokens=280(in=200,out=80) denied=write_file`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("step log missing %q:\n%s", want, log)
		}
	}
	for _, secret := range []string{"SECRET_FILE_BODY", "SECRET_CMD_ARG", "CHUNK_SECRET_DELTA", "Fix the sitemap"} {
		if strings.Contains(log, secret) {
			t.Errorf("step log leaked %q:\n%s", secret, log)
		}
	}
	if steps.flushes < 5 {
		t.Fatalf("flushes = %d, want per-step flushes", steps.flushes)
	}
}

func TestRunActiveStreamOutlivesIdleTimeoutIncludingTeardown(t *testing.T) {
	resLine := `{"event":"result","result":{"conversation_id":"c-active","status":"SUCCESS","finished_reason":"STOP","structured_output":{"outcome":"done","summary":"finished","files_changed":["a.go"],"checks_run":[]},"usage":{"total_tokens":99}}}` + "\n"
	r, _ := fake(t, scriptEnv(t,
		fakeAction{Stdout: `{"event":"init","conversation_id":"c-active"}` + "\n"},
		fakeAction{SleepMillis: 110, Stdout: `{"event":"step_update","step_index":0,"tool_name":"read_file","path":"a.go"}` + "\n"},
		fakeAction{SleepMillis: 110, Stderr: "progress note\n"},
		fakeAction{SleepMillis: 110, Stdout: `{"event":"step_update","step_index":1,"tool_name":"edit_file","path":"a.go"}` + "\n"},
		fakeAction{SleepMillis: 110, Stdout: resLine},
		// Post-result teardown exceeds the 350ms idle timeout, and emits stderr
		// after idleTimer was disarmed, while staying within MaxDuration.
		fakeAction{SleepMillis: 420, Stderr: "post-result cleanup\n"},
	))
	r.Timeout = 350 * time.Millisecond
	r.MaxDuration = 5 * time.Second
	var steps bytes.Buffer
	r.Steps = &steps

	run, err := r.Run(t.Context(), t.TempDir(), brief, "")
	if err != nil {
		t.Fatal(err)
	}
	if run.Stalled != 0 || run.TimedOut != 0 || run.Problem() != "" {
		t.Fatalf("run = %+v, problem = %q", run, run.Problem())
	}
	if !strings.Contains(steps.String(), "conversation=c-active") {
		t.Fatalf("Runner.Steps did not receive breadcrumbs:\n%s", steps.String())
	}
}

func TestRunKillsProcessGroupOnInactivityStall(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	r, _ := fake(t, scriptEnv(t,
		fakeAction{Stdout: `{"event":"init","conversation_id":"c-stall"}` + "\n"},
		fakeAction{SpawnChild: pidFile, Stdout: `{"event":"step_update","step_index":0,"tool_name":"run_command"}` + "\n"},
		fakeAction{SleepMillis: 10000},
	))
	r.Timeout = 500 * time.Millisecond
	r.MaxDuration = 10 * time.Second
	var steps bytes.Buffer

	run, err := r.RunWithSteps(t.Context(), t.TempDir(), brief, "", &steps)
	if err != nil {
		t.Fatal(err)
	}
	if run.Stalled != 500*time.Millisecond || run.Problem() != "agy stalled for 500ms without output" {
		t.Fatalf("run = %+v, problem = %q", run, run.Problem())
	}
	if run.Envelope.ConversationID != "c-stall" {
		t.Fatalf("ConversationID = %q, want fallback from init", run.Envelope.ConversationID)
	}
	if !strings.Contains(steps.String(), "stalled=500ms") {
		t.Fatalf("step log missing stall breadcrumb:\n%s", steps.String())
	}

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("child pid file: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatal(err)
	}
	dead := false
	for range 50 {
		if syscall.Kill(pid, 0) != nil {
			dead = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !dead {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("child process %d survived process-group kill", pid)
	}
}

func TestRunKillsChatteringTurnAtMaxDuration(t *testing.T) {
	var chatter []fakeAction
	chatter = append(chatter, fakeAction{Stdout: `{"event":"init","conversation_id":"c-loop"}` + "\n"})
	for i := range 30 {
		chatter = append(chatter, fakeAction{
			SleepMillis: 25,
			Stdout:      fmt.Sprintf(`{"event":"step_update","step_index":%d,"tool_name":"read_file","path":"loop.go"}`+"\n", i),
		})
	}
	r, _ := fake(t, scriptEnv(t, chatter...))
	r.Timeout = 500 * time.Millisecond
	r.MaxDuration = 5 * time.Second
	var steps bytes.Buffer

	run, err := r.RunTurn(t.Context(), t.TempDir(), brief, "", 150*time.Millisecond, &steps)
	if err != nil {
		t.Fatal(err)
	}
	if run.TimedOut != 150*time.Millisecond || run.Problem() != "agy exceeded 150ms max duration" {
		t.Fatalf("run = %+v, problem = %q", run, run.Problem())
	}
	if !strings.Contains(steps.String(), "timed_out=150ms") {
		t.Fatalf("step log missing timed_out breadcrumb:\n%s", steps.String())
	}

	// Also verify MaxDuration alone when Timeout is 0.
	rNoIdle, _ := fake(t, scriptEnv(t,
		fakeAction{Stderr: "starting\n"},
		fakeAction{SleepMillis: 5000},
	))
	rNoIdle.Timeout = 0
	rNoIdle.MaxDuration = 150 * time.Millisecond
	runNoIdle, err := rNoIdle.Run(t.Context(), t.TempDir(), brief, "")
	if err != nil {
		t.Fatal(err)
	}
	if runNoIdle.TimedOut != 150*time.Millisecond {
		t.Fatalf("TimedOut = %s, want 150ms", runNoIdle.TimedOut)
	}
}

type fakeSeqStep struct {
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	ExitCode int    `json:"exit,omitempty"`
}

func seqEnv(t *testing.T, countFile string, steps ...fakeSeqStep) []string {
	t.Helper()
	b, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	return []string{"AGY_FAKE_SEQ=" + string(b), "AGY_FAKE_SEQ_COUNT=" + countFile}
}

func TestRunTurnOptsStartupRetryBackoffAndBounds(t *testing.T) {
	startupFail := `{"event":"result","result":{"conversation_id":"","status":"ERROR","error":"failed to start conversation: backend returned an empty conversation id","num_turns":0,"usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"total_tokens":0},"finished_reason":"error"}}` + "\n"
	okTurn := `{"event":"result","result":{"conversation_id":"c-recovered","status":"SUCCESS","num_turns":1,"structured_output":{"outcome":"done","summary":"ok","files_changed":["a.go"],"checks_run":["go test ./..."]},"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}` + "\n"

	// 1. Succeeds on 3rd attempt after 5s and 15s backoff, keeping exact args and resetting retained outputs.
	countFile := filepath.Join(t.TempDir(), "count")
	env := seqEnv(t, countFile,
		fakeSeqStep{Stdout: startupFail, Stderr: "transient stderr\n", ExitCode: 1},
		fakeSeqStep{Stdout: `{"event":"result","result":{"status":"ERROR","error":"503 Service Unavailable"}}` + "\n", Stderr: "second fail\n", ExitCode: 1},
		fakeSeqStep{Stdout: okTurn, Stderr: "clean run\n", ExitCode: 0},
	)
	r, out := fake(t, env...)
	r.Model, r.Settings, r.Sandbox = "gemini-3.8-flash-high", ReadOnlySettings(), true
	var sleeps []time.Duration
	r.Sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		return nil
	}
	var steps bytes.Buffer
	run, err := r.RunTurnOpts(t.Context(), t.TempDir(), brief, "conv-prev", TurnOpts{Steps: &steps})
	if err != nil {
		t.Fatal(err)
	}
	if run.Problem() != "" || run.Envelope.ConversationID != "c-recovered" || !strings.Contains(run.Stderr, "clean run") {
		t.Fatalf("recovered run = %+v, problem = %q", run, run.Problem())
	}
	if strings.Contains(run.Stderr, "transient stderr") || strings.Contains(run.Stderr, "second fail") {
		t.Fatalf("final run retained prior failed attempt stderr: %q", run.Stderr)
	}
	if strings.Contains(string(run.Stdout), "503 Service Unavailable") {
		t.Fatalf("final run retained prior failed attempt stdout: %s", run.Stdout)
	}
	if !slices.Equal(sleeps, []time.Duration{5 * time.Second, 15 * time.Second}) {
		t.Fatalf("sleeps = %v, want [5s 15s]", sleeps)
	}
	wantArgs := []string{"-p", brief, "--output-format", "stream-json", "--json-schema", "/state/schemas/report.json",
		"--print-timeout", "0s", "--model", "gemini-3.8-flash-high", "--settings", ReadOnlySettings(), "--sandbox", "--conversation", "conv-prev"}
	if gotArgs := startedAs(t, out).Args; !slices.Equal(gotArgs, wantArgs) {
		t.Fatalf("retry args = %q, want %q", gotArgs, wantArgs)
	}
	if !strings.Contains(steps.String(), "retrying (1/3) in 5s") || !strings.Contains(steps.String(), "retrying (2/3) in 15s") {
		t.Fatalf("step log missing startup retry breadcrumbs:\n%s", steps.String())
	}

	// Secret-bearing stderr on retry withholds the token from the breadcrumb.
	tok := "ghp_" + strings.Repeat("e5F6", 9)
	countSecret := filepath.Join(t.TempDir(), "count")
	rSec, _ := fake(t, seqEnv(t, countSecret,
		fakeSeqStep{Stderr: "failed to start conversation: bad token " + tok + "\n", ExitCode: 1},
		fakeSeqStep{Stdout: okTurn, ExitCode: 0},
	)...)
	rSec.Sleep = func(_ context.Context, _ time.Duration) error { return nil }
	var secSteps bytes.Buffer
	if secRun, serr := rSec.RunTurnOpts(t.Context(), t.TempDir(), brief, "", TurnOpts{Steps: &secSteps}); serr != nil || secRun.Problem() != "" {
		t.Fatalf("secret retry = %+v, %v", secRun, serr)
	}
	if strings.Contains(secSteps.String(), "ghp_") || !strings.Contains(secSteps.String(), withheldBreadcrumb) {
		t.Fatalf("retry breadcrumb leaked or missed redaction:\n%s", secSteps.String())
	}

	// 2. Exhausts all 3 retries (4 attempts, sleeps 5s/15s/45s), also verifying nil Steps path.
	countExhaust := filepath.Join(t.TempDir(), "count")
	rExhaust, _ := fake(t, seqEnv(t, countExhaust,
		fakeSeqStep{Stderr: "read tcp: connection reset by peer\n", ExitCode: 1},
		fakeSeqStep{Stdout: startupFail, ExitCode: 1},
		fakeSeqStep{Stderr: "unexpected EOF\n", ExitCode: 1},
		fakeSeqStep{Stdout: startupFail, ExitCode: 1},
	)...)
	var exhaustSleeps []time.Duration
	rExhaust.Sleep = func(_ context.Context, d time.Duration) error {
		exhaustSleeps = append(exhaustSleeps, d)
		return nil
	}
	failedRun, err := rExhaust.RunTurnOpts(t.Context(), t.TempDir(), brief, "", TurnOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(exhaustSleeps, []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second}) {
		t.Fatalf("exhaust sleeps = %v, want [5s 15s 45s]", exhaustSleeps)
	}
	if got := failedRun.Problem(); got != "agy exited 1: failed to start conversation: backend returned an empty conversation id" {
		t.Fatalf("exhausted Problem() = %q", got)
	}

	// 3. Respects remaining MaxDuration ceiling before sleep and overrun after sleep.
	countCeil := filepath.Join(t.TempDir(), "count")
	rCeil, _ := fake(t, seqEnv(t, countCeil, fakeSeqStep{Stdout: startupFail, ExitCode: 1}, fakeSeqStep{Stdout: okTurn})...)
	rCeil.MaxDuration = 4 * time.Second
	ceilSlept := 0
	rCeil.Sleep = func(_ context.Context, _ time.Duration) error {
		ceilSlept++
		return nil
	}
	ceilRun, err := rCeil.RunTurnOpts(t.Context(), t.TempDir(), brief, "", TurnOpts{})
	if err != nil || ceilSlept != 0 || ceilRun.ExitCode != 1 {
		t.Fatalf("MaxDuration 4s retry: run=%+v slept=%d err=%v", ceilRun, ceilSlept, err)
	}

	fakeNow := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	countOverrun := filepath.Join(t.TempDir(), "count")
	rOverrun, _ := fake(t, seqEnv(t, countOverrun, fakeSeqStep{Stdout: startupFail, ExitCode: 1}, fakeSeqStep{Stdout: okTurn})...)
	rOverrun.MaxDuration = 10 * time.Second
	rOverrun.now = func() time.Time { return fakeNow }
	overrunSleeps := 0
	rOverrun.Sleep = func(_ context.Context, _ time.Duration) error {
		overrunSleeps++
		fakeNow = fakeNow.Add(11 * time.Second)
		return nil
	}
	overrunRun, err := rOverrun.RunTurnOpts(t.Context(), t.TempDir(), brief, "", TurnOpts{})
	if err != nil || overrunSleeps != 1 || overrunRun.ExitCode != 1 {
		t.Fatalf("deadline overrun after sleep: run=%+v slept=%d err=%v", overrunRun, overrunSleeps, err)
	}

	// 4. Advances remaining MaxDuration into subsequent retry attempt when budget remains.
	fakeNow2 := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	countClamped := filepath.Join(t.TempDir(), "count")
	rClamped, _ := fake(t, seqEnv(t, countClamped, fakeSeqStep{Stdout: startupFail, ExitCode: 1}, fakeSeqStep{Stdout: okTurn})...)
	rClamped.MaxDuration = 12 * time.Second
	rClamped.now = func() time.Time { return fakeNow2 }
	rClamped.Sleep = func(_ context.Context, d time.Duration) error {
		fakeNow2 = fakeNow2.Add(d)
		return nil
	}
	clampedRun, err := rClamped.RunTurnOpts(t.Context(), t.TempDir(), brief, "", TurnOpts{})
	if err != nil || clampedRun.Problem() != "" {
		t.Fatalf("clamped retry failed: run=%+v problem=%q err=%v", clampedRun, clampedRun.Problem(), err)
	}

	// 5. Stops retrying immediately if context cancels during sleep.
	sleepCtx, cancelSleep := context.WithCancel(t.Context())
	countSleepCancel := filepath.Join(t.TempDir(), "count")
	rCancel, _ := fake(t, seqEnv(t, countSleepCancel, fakeSeqStep{Stdout: startupFail, ExitCode: 1}, fakeSeqStep{Stdout: okTurn})...)
	rCancel.Sleep = func(c context.Context, _ time.Duration) error {
		cancelSleep()
		return c.Err()
	}
	cancelRun, err := rCancel.RunTurnOpts(sleepCtx, t.TempDir(), brief, "", TurnOpts{})
	if err != nil || cancelRun.ExitCode != 1 {
		t.Fatalf("sleep cancel run = %+v, err = %v", cancelRun, err)
	}

	// 6. Non-retryable cases run only once without sleeping.
	skipCases := map[string]fakeSeqStep{
		"step_update observed": {
			Stdout:   `{"event":"step_update","step_index":0,"tool_name":"read_file","path":"a.go"}` + "\n" + startupFail,
			ExitCode: 1,
		},
		"text_delta without result": {
			Stdout:   `{"event":"text_delta","text_delta":"Working on it..."}` + "\n",
			Stderr:   "connection reset by peer\n",
			ExitCode: 1,
		},
		"non-zero turns": {
			Stdout:   `{"event":"result","result":{"status":"ERROR","error":"failed to start conversation","num_turns":1,"usage":{"total_tokens":0}}}` + "\n",
			ExitCode: 1,
		},
		"non-zero tokens": {
			Stdout:   `{"event":"result","result":{"status":"ERROR","error":"503 Service Unavailable","num_turns":0,"usage":{"input_tokens":5,"output_tokens":0,"thinking_tokens":0,"total_tokens":5}}}` + "\n",
			ExitCode: 1,
		},
		"permission denied": {
			Stdout:   startupFail,
			Stderr:   deniedStderr + "\n",
			ExitCode: 1,
		},
		"permanent error": {
			Stdout:   `{"event":"result","result":{"status":"ERROR","error":"unknown flag: --bad","num_turns":0}}` + "\n",
			ExitCode: 2,
		},
		"unrelated error": {
			Stdout:   `{"event":"result","result":{"status":"ERROR","error":"model refused request","num_turns":0}}` + "\n",
			ExitCode: 1,
		},
	}
	for name, step := range skipCases {
		t.Run(name, func(t *testing.T) {
			cf := filepath.Join(t.TempDir(), "count")
			rr, _ := fake(t, seqEnv(t, cf, step, fakeSeqStep{Stdout: okTurn})...)
			called := 0
			rr.Sleep = func(_ context.Context, _ time.Duration) error {
				called++
				return nil
			}
			got, gerr := rr.RunTurnOpts(t.Context(), t.TempDir(), brief, "", TurnOpts{})
			if gerr != nil || called != 0 || got.Problem() == "" {
				t.Fatalf("%s: slept=%d problem=%q err=%v", name, called, got.Problem(), gerr)
			}
		})
	}
}

func TestRunTurnOptsCancelsMidTurnAtMaxTokens(t *testing.T) {
	t.Parallel()
	step1 := `{"event":"step_update","step_update":{"step_index":0,"step_type":"model_response","state":"DONE","usage":{"input_tokens":800,"output_tokens":100,"cache_read_tokens":2000}}}` + "\n"
	step2 := `{"event":"step_update","step_update":{"step_index":1,"step_type":"model_response","state":"DONE","usage":{"input_tokens":100,"output_tokens":50}}}` + "\n"
	// Keep process alive briefly after emitting step1 so cancellation kills it before any result event.
	r, _ := fake(t, scriptEnv(t,
		fakeAction{Stdout: step1},
		fakeAction{SleepMillis: 5000, Stdout: step2},
	))
	slept := 0
	r.Sleep = func(_ context.Context, _ time.Duration) error {
		slept++
		return nil
	}
	got, err := r.RunTurnOpts(t.Context(), t.TempDir(), brief, "", TurnOpts{MaxTokens: 1000})
	if err != nil {
		t.Fatalf("RunTurnOpts() = %v", err)
	}
	if !got.TokenBudgetExceeded || got.TokenLimit != 1000 || slept != 0 {
		t.Fatalf("got TokenBudgetExceeded=%v TokenLimit=%d slept=%d", got.TokenBudgetExceeded, got.TokenLimit, slept)
	}
	if got.Problem() != "agy exceeded 1000 token budget" {
		t.Fatalf("Problem() = %q", got.Problem())
	}
	if !got.UsageIsTurnDelta || got.Envelope.Usage == nil || got.Envelope.Usage.BudgetTokens() < 1000 {
		t.Fatalf("expected stepUsage fallback preserved: UsageIsTurnDelta=%v usage=%+v", got.UsageIsTurnDelta, got.Envelope.Usage)
	}
}
