package coderabbit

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

// TestMain lets the test binary stand in for the CodeRabbit CLI. Started
// with CR_FAKE set, it records how it was started there, waits CR_FAKE_SLEEP,
// prints CR_FAKE_STDOUT and CR_FAKE_STDERR, and exits with CR_FAKE_EXIT.
func TestMain(m *testing.M) {
	if out := os.Getenv("CR_FAKE"); out != "" {
		os.Exit(fakeCLI(out))
	}
	os.Exit(m.Run())
}

// started is how the fake CLI was started.
type started struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
}

func fakeCLI(out string) int {
	dir, _ := os.Getwd()
	b, _ := json.Marshal(started{Args: os.Args[1:], Env: os.Environ(), Dir: dir})
	if err := os.WriteFile(out, b, 0o600); err != nil {
		return 99
	}
	if d, err := time.ParseDuration(os.Getenv("CR_FAKE_SLEEP")); err == nil {
		time.Sleep(d)
	}
	fmt.Print(os.Getenv("CR_FAKE_STDOUT"))
	fmt.Fprint(os.Stderr, os.Getenv("CR_FAKE_STDERR"))
	code, _ := strconv.Atoi(os.Getenv("CR_FAKE_EXIT"))
	return code
}

// fake is a Runner that starts the fake CLI, and where it records its start.
func fake(t *testing.T, env ...string) (Runner, string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "started.json")
	return Runner{Bin: bin, Timeout: time.Minute, Env: append([]string{"CR_FAKE=" + out}, env...)}, out
}

func startedAs(t *testing.T, out string) started {
	t.Helper()
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the CLI never started: %v", err)
	}
	var s started
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

const base = "0123456789abcdef0123456789abcdef01234567"

func TestReviewStartsTheCLIWithItsFlagsAndNoOthers(t *testing.T) {
	r, out := fake(t)
	if _, err := r.Review(t.Context(), t.TempDir(), base); err != nil {
		t.Fatal(err)
	}
	want := []string{"review", "--deep", "--fresh", "--agent", "--base-commit", base, "--include-untracked"}
	if got := startedAs(t, out).Args; !slices.Equal(got, want) {
		t.Fatalf("args = %q, want %q", got, want)
	}
}

func TestReviewGetsAScrubbedEnvironmentAndTheTrustedGitDirectory(t *testing.T) {
	t.Setenv("NODE_USE_SYSTEM_CA", "")
	for _, k := range []string{"GITHUB_TOKEN", "GH_TOKEN", "SSH_AUTH_SOCK", "GIT_DIR", "GIT_WORK_TREE"} {
		t.Setenv(k, "secret-"+k)
	}
	// Unset NODE_USE_SYSTEM_CA in the parent so the Runner's default applies.
	_ = os.Unsetenv("NODE_USE_SYSTEM_CA")
	r, out := fake(t, "NO_UPDATE_NOTIFIER=1")
	if _, err := r.Review(t.Context(), t.TempDir(), base, "GIT_DIR=/state/kw-1/git", "GIT_WORK_TREE=/work/kw-1"); err != nil {
		t.Fatal(err)
	}
	env := startedAs(t, out).Env
	for _, kv := range env {
		if strings.Contains(kv, "secret-") {
			t.Errorf("the CLI got the worker's own %s", strings.SplitN(kv, "=", 2)[0])
		}
	}
	for _, kv := range []string{"NODE_USE_SYSTEM_CA=1", "NO_UPDATE_NOTIFIER=1", "GIT_DIR=/state/kw-1/git", "GIT_WORK_TREE=/work/kw-1"} {
		if !slices.Contains(env, kv) {
			t.Errorf("env = %q; it needs %s", env, kv)
		}
	}
	// An explicit NODE_USE_SYSTEM_CA in the environment overrides the default.
	t.Setenv("NODE_USE_SYSTEM_CA", "0")
	rOverride, outOverride := fake(t)
	if _, err := rOverride.Review(t.Context(), t.TempDir(), base); err != nil {
		t.Fatal(err)
	}
	if got := startedAs(t, outOverride).Env; !slices.Contains(got, "NODE_USE_SYSTEM_CA=0") || slices.Contains(got, "NODE_USE_SYSTEM_CA=1") {
		t.Errorf("explicit NODE_USE_SYSTEM_CA=0 did not win: %q", got)
	}
}

func TestReviewRunsInTheCheckout(t *testing.T) {
	r, out := fake(t)
	dir := t.TempDir()
	if _, err := r.Review(t.Context(), dir, base); err != nil {
		t.Fatal(err)
	}
	got, _ := filepath.EvalSymlinks(startedAs(t, out).Dir)
	if want, _ := filepath.EvalSymlinks(dir); got != want {
		t.Fatalf("the CLI ran in %s, not %s", got, want)
	}
}

func TestReviewReadsTheStream(t *testing.T) {
	stream := `{"type":"finding","severity":"major","fileName":"a.ts","title":"off by one"}` + "\n" +
		`{"type":"complete","status":"review_completed","findings":1}` + "\n"
	r, _ := fake(t, "CR_FAKE_STDOUT="+stream)
	res, err := r.Review(t.Context(), t.TempDir(), base)
	if err != nil || len(res.Findings) != 1 || res.Findings[0].Title != "off by one" || res.Complete == nil {
		t.Fatalf("Review() = %+v, %v", res, err)
	}
}

func TestReviewKeepsStderrWhenTheReviewDidntComplete(t *testing.T) {
	r, _ := fake(t, "CR_FAKE_STDERR=not signed in")
	res, err := r.Review(t.Context(), t.TempDir(), base)
	// Built for coverage, the stand-in adds a warning of its own as it exits.
	kept := slices.ContainsFunc(res.Errors, func(e string) bool { return strings.HasPrefix(e, "stderr: not signed in") })
	if err != nil || res.Incomplete() == "" || !kept {
		t.Fatalf("Review() = %+v, %v; stderr is the only word on why", res, err)
	}
}

func TestReviewReportsTheExitCodeAsTheReviewsOwn(t *testing.T) {
	r, _ := fake(t, "CR_FAKE_EXIT=1")
	res, err := r.Review(t.Context(), t.TempDir(), base)
	if err != nil || res.ExitCode != 1 || res.Incomplete() == "" {
		t.Fatalf("Review() = %+v, %v; a failed review says nothing about the change, and isn't an error", res, err)
	}
}

func TestAReviewThatRunsTooLongIsStopped(t *testing.T) {
	r, _ := fake(t, "CR_FAKE_SLEEP=1m")
	r.Timeout = 200 * time.Millisecond
	start := time.Now()
	res, err := r.Review(t.Context(), t.TempDir(), base)
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("Review() took %s; its timeout is %s", took, r.Timeout)
	}
	if err != nil || res.Complete != nil || res.Incomplete() == "" {
		t.Fatalf("Review() = %+v, %v", res, err)
	}
}

func TestReviewFailsWhenTheCLIWontStart(t *testing.T) {
	r := Runner{Bin: filepath.Join(t.TempDir(), "no-coderabbit"), Timeout: time.Minute}
	if _, err := r.Review(t.Context(), t.TempDir(), base); err == nil || !strings.Contains(err.Error(), "start coderabbit") {
		t.Fatalf("Review() = %v", err)
	}
}

func TestSignedInReadsTheStatusAlone(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret-token")
	for status, want := range map[string]bool{
		`{"type":"auth_status","authenticated":true,"user":{"email":"someone@example.com"}}`: true,
		`{"type":"auth_status","authenticated":false}`:                                       false,
		"a line before it\n" + `{"authenticated":true}`:                                      true,
	} {
		r, out := fake(t, "CR_FAKE_STDOUT="+status)
		got, err := r.SignedIn(t.Context())
		if err != nil || got != want {
			t.Errorf("SignedIn() with %s = %v, %v; want %v", status, got, err, want)
		}
		s := startedAs(t, out)
		if want := []string{"auth", "status", "--agent"}; !slices.Equal(s.Args, want) {
			t.Fatalf("args = %q, want %q", s.Args, want)
		}
		for _, kv := range s.Env {
			if strings.Contains(kv, "secret-") {
				t.Errorf("the CLI got %s", strings.SplitN(kv, "=", 2)[0])
			}
		}
	}
	// Signed out, the CLI may say so and exit non-zero: the status still counts.
	r, _ := fake(t, "CR_FAKE_STDOUT="+`{"authenticated":false}`, "CR_FAKE_EXIT=1")
	if got, err := r.SignedIn(t.Context()); err != nil || got {
		t.Errorf("SignedIn() signed out, exiting 1 = %v, %v", got, err)
	}
	for name, env := range map[string][]string{
		"a status that doesn't say": {"CR_FAKE_STDOUT=signed in, probably"},
		"a CLI that fails":          {"CR_FAKE_STDOUT=", "CR_FAKE_EXIT=3"},
	} {
		r, _ := fake(t, env...)
		if got, err := r.SignedIn(t.Context()); err == nil || got {
			t.Errorf("%s: SignedIn() = %v, %v; want an error", name, got, err)
		}
	}
	if got, err := (Runner{Bin: filepath.Join(t.TempDir(), "no-such-cli")}).SignedIn(t.Context()); err == nil || got {
		t.Errorf("SignedIn() with no CLI = %v, %v; want an error", got, err)
	}
}
