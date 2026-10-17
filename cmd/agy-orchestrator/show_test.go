package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/flow"
	"github.com/jkjamies/agy-sdlc/internal/page"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
	"github.com/jkjamies/agy-sdlc/internal/tickets"
)

// leftOutputs writes what a failed run of task id leaves in e's outputs,
// and says where.
func leftOutputs(t *testing.T, e *env, id string) string {
	t.Helper()
	dirs, err := e.dirs()
	if err != nil {
		t.Fatal(err)
	}
	out := dirs.Outputs.For(id).Out
	res := task.Result{TaskID: id, Outcome: task.NeedsHuman, Reason: "the checks failed", AgentSummary: "Fixed the parser.", Patch: "change.patch",
		Rounds: []task.Round{{N: 1, Checks: []task.CheckResult{{Name: "build", OK: true, Seconds: 12.4, Log: "logs/round-1-build.log"}, {Name: "test", Seconds: 41, Log: "logs/round-1-test.log"}},
			Review: &task.Review{Log: "review-1.ndjson"}}}}
	b, _ := json.Marshal(res)
	for name, body := range map[string]string{
		"result.json": string(b),
		// The worker's text, which could drive a terminal.
		"change.patch":          "diff --git a/x.go b/x.go\n+\tindented\x1b[31m\n",
		"logs/round-1-test.log": "--- FAIL: TestParse\x1b]0;title\x07\n",
		"logs/review-1.ndjson":  `{"type":"finding","severity":"major","fileName":"x.go","startLine":3,"title":"off by one"}` + "\n",
	} {
		p := filepath.Join(out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func TestShowAndThePageShowWhatARunLeft(t *testing.T) {
	e, o, q, table := pageEnv(t)
	finished := time.Date(2026, 10, 16, 15, 4, 0, 0, time.UTC)
	rec := store.Record{ID: "KW-3", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-3", Repo: "demo"},
		Runs: []store.Run{{TaskID: "KW-3", FinishedAt: finished}}}
	if err := table.Put(rec); err != nil {
		t.Fatal(err)
	}
	out := leftOutputs(t, e, "KW-3")
	flags := append(cliFlags(e), "--outputs", e.outputs)
	got, code, err := printed(t, showCmd, append([]string{"kw-3"}, flags...)...)
	if code != 0 || err != nil {
		t.Fatalf("show = %d, %v", code, err)
	}
	for _, want := range []string{
		"KW-3's last run, of KW-3, finished " + finished.Local().Format("2006-01-02 15:04") + ".",
		"Outcome: needs_human\n", "Why: the checks failed\n", "The agent's summary: Fixed the parser.\n",
		"  passed  build, in 12s\n", "  FAILED  test, in 41s\n",
		"The end of test's log, at " + filepath.Join(out, "logs", "round-1-test.log") + ":\n--- FAIL: TestParse]0;title\n",
		"  major     x.go:3  off by one\n",
		// The patch last, its tabs kept.
		"The patch, whole at " + filepath.Join(out, "change.patch") + ":\ndiff --git a/x.go b/x.go\n+\tindented[31m\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("show lacks %q, printing:\n%s", want, got)
		}
	}
	if strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("show printed the worker's control characters: %q", got)
	}
	// The page reads the same outputs.
	stop, err := e.startPage("127.0.0.1:0", o, q, &passStatus{}, make(chan func() bool, 1), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	link, err := readSecret(filepath.Join(e.stateRoot, pageURLFile))
	if err != nil {
		t.Fatal(err)
	}
	if code, body := get(t, link+"record/KW-3/left", ""); code != http.StatusOK || !strings.Contains(body, "the checks failed") || !strings.Contains(body, "x.go:3") {
		t.Fatalf("GET what KW-3 left = %d:\n%s", code, body)
	}
}

func TestShowSaysWhyItHasNothingToShow(t *testing.T) {
	e, _, _, table := pageEnv(t)
	for _, r := range []store.Record{
		{ID: "KW-3", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-3"}},
		{ID: "KW-4", State: store.Waiting, Ticket: tickets.Ticket{Key: "KW-4"}, Runs: []store.Run{{TaskID: "KW-4"}}},
	} {
		if err := table.Put(r); err != nil {
			t.Fatal(err)
		}
	}
	flags := append(cliFlags(e), "--outputs", e.outputs)
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no ID":             {nil, showUsage},
		"two IDs":           {[]string{"KW-3", "KW-4"}, showUsage},
		"no such record":    {[]string{"KW-99"}, "no record KW-99"},
		"no record's ID":    {[]string{"../x"}, "record ID"},
		"no run yet":        {[]string{"KW-3"}, "KW-3 has no finished run to show yet"},
		"no outputs":        {[]string{"KW-4"}, "what KW-4's last run left can't be read"},
		"a flag show lacks": {[]string{"KW-3", "--patch"}, "not defined: -patch"},
	} {
		if code, err := showCmd(append(c.args, flags...)); code == 0 || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: show = %d, %v; want %q", name, code, err, c.want)
		}
	}
}

func TestThePageGetsAllThatShowPrints(t *testing.T) {
	l := flow.Left{TaskID: "KW-3", Outcome: "needs_human", Reason: "r", Summary: "s", Checks: []flow.LeftCheck{{Name: "test", Seconds: 41.5}},
		Failed: "test", Tail: "t", TailAt: "/x/logs/round-1-test.log", Findings: []flow.LeftFinding{{Severity: "major", File: "x.go", Title: "off", Line: 3}},
		Patch: "p", PatchCut: true, PatchAt: "/x/change.patch", Missing: []string{"the review's log"}}
	want := page.RunLeft{TaskID: "KW-3", Outcome: "needs_human", Reason: "r", Summary: "s", Checks: []page.LeftCheck{{Name: "test", Took: 41500 * time.Millisecond}},
		Failed: "test", Tail: "t", TailAt: "/x/logs/round-1-test.log", Findings: []page.LeftFinding{{Severity: "major", File: "x.go", Title: "off", Line: 3}},
		Patch: "p", PatchCut: true, PatchAt: "/x/change.patch", Missing: []string{"the review's log"}}
	if got := pageLeft(l); !reflect.DeepEqual(got, want) {
		t.Fatalf("pageLeft() = %+v\nwant %+v", got, want)
	}
}
