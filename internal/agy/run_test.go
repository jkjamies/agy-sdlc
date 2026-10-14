package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand in for agy. Started with AGY_FAKE set,
// it records how it was started there, prints AGY_FAKE_STDOUT and
// AGY_FAKE_STDERR, and exits with AGY_FAKE_EXIT.
func TestMain(m *testing.M) {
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

func fakeAgy(out string) int {
	dir, _ := os.Getwd()
	b, _ := json.Marshal(started{Args: os.Args[1:], Env: os.Environ(), Dir: dir})
	if err := os.WriteFile(out, b, 0o600); err != nil {
		return 99
	}
	fmt.Print(os.Getenv("AGY_FAKE_STDOUT"))
	fmt.Fprint(os.Stderr, os.Getenv("AGY_FAKE_STDERR"))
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
	r.Model, r.Sandbox = "gemini-3.8-flash-high", true
	if _, err := r.Run(t.Context(), t.TempDir(), brief, "conv-1"); err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", brief, "--output-format", "json", "--json-schema", "/state/schemas/report.json",
		"--print-timeout", "1m0s", "--model", "gemini-3.8-flash-high", "--sandbox", "--conversation", "conv-1"}
	if got := startedAs(t, out).Args; !slices.Equal(got, want) {
		t.Fatalf("args = %q\nwant   %q", got, want)
	}

	// Without a model, the sandbox or a conversation, those flags are left out.
	r, out = fake(t)
	if _, err := r.Run(t.Context(), t.TempDir(), brief, ""); err != nil {
		t.Fatal(err)
	}
	want = []string{"-p", brief, "--output-format", "json", "--json-schema", "/state/schemas/report.json", "--print-timeout", "1m0s"}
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
		`AGY_FAKE_STDOUT={"conversation_id":"c1","status":"SUCCESS","structured_output":{"outcome":"done","summary":"added lastmod","files_changed":["a"],"checks_run":[]},"usage":{"total_tokens":1234}}`,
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
