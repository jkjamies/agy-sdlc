package task

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadAppliesDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.json")
	if err := os.WriteFile(p, []byte(`{"id":"T-1","repo":"r","base_ref":"main","ticket":{"key":"T-1","title":"x"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindNew || got.Budget.FixRounds() != DefaultFixRounds || time.Duration(got.Budget.AgentTimeout) != 20*time.Minute {
		t.Fatalf("defaults not applied: %+v", got)
	}
}

func TestValidate(t *testing.T) {
	two, nine := 2, 9
	ok := Task{ID: "T-1", Kind: KindNew, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "x"}, Budget: Budget{MaxFixRounds: &two}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid task rejected: %v", err)
	}
	bad := []Task{
		func() Task { t := ok; t.ID = "../escape"; return t }(), // the ID becomes a directory name
		func() Task { t := ok; t.Repo = ""; return t }(),
		func() Task { t := ok; t.Ticket = Ticket{}; return t }(),
		func() Task { t := ok; t.Budget.MaxFixRounds = &nine; return t }(),
		func() Task { t := ok; t.Kind = KindResolve; return t }(),           // a resolve task needs its pull request
		func() Task { t := ok; t.PR = &PullRequest{Number: 1}; return t }(), // and only resolve tasks have one
	}
	for i, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("case %d: invalid task accepted: %+v", i, b)
		}
	}
}

func TestBudgetDefaultsAndLimits(t *testing.T) {
	// The defaults are policy: three reviews a task, as CodeRabbit's own
	// agent integrations allow, and tokens for a few rounds of the pilot's.
	var b Budget
	if b.Tokens() != 2_000_000 || b.Reviews() != 3 || b.FixRounds() != 2 || b.Duration() != 2*time.Hour || b.Validate() != nil {
		t.Fatalf("an empty budget = tokens %d, reviews %d, rounds %d, %v", b.Tokens(), b.Reviews(), b.FixRounds(), b.Validate())
	}
	for _, c := range []struct {
		b  Budget
		ok bool
	}{
		{Budget{MaxTokens: 10_000}, true},
		{Budget{MaxTokens: 20_000_000}, true},
		{Budget{MaxTokens: 9_999}, false},
		{Budget{MaxTokens: 20_000_001}, false},
		{Budget{MaxTokens: -1}, false},
		{Budget{MaxReviews: 1}, true},
		{Budget{MaxReviews: 6}, true},
		{Budget{MaxReviews: 7}, false},
		{Budget{MaxReviews: -1}, false},
		{Budget{AgentTimeout: Duration(-time.Second)}, false},
		{Budget{AgentTimeout: Duration(2 * time.Hour)}, true},
		{Budget{AgentTimeout: Duration(2*time.Hour + time.Second)}, false},
		{Budget{MaxDuration: Duration(10 * time.Minute)}, true},
		{Budget{MaxDuration: Duration(12 * time.Hour)}, true},
		{Budget{MaxDuration: Duration(9 * time.Minute)}, false},
		{Budget{MaxDuration: Duration(13 * time.Hour)}, false},
		{Budget{MaxDuration: Duration(-time.Minute)}, false},
	} {
		if err := c.b.Validate(); (err == nil) != c.ok {
			t.Errorf("Validate(%+v) = %v, want ok %v", c.b, err, c.ok)
		}
	}
	// A task is checked with its budget.
	task := Task{ID: "T-1", Kind: KindNew, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "x"}, Budget: Budget{MaxReviews: 9}}
	if err := task.Validate(); err == nil {
		t.Fatal("a task with an out-of-range budget was accepted")
	}
}

func TestExplicitZeroFixRoundsIsKept(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.json")
	body := `{"id":"T-1","repo":"r","base_ref":"main","ticket":{"title":"x"},"budget":{"max_fix_rounds":0}}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Budget.FixRounds() != 0 {
		t.Fatalf("FixRounds() = %d, want the explicit 0 kept", got.Budget.FixRounds())
	}
}

func TestValidateResolve(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"
	thread := Thread{ID: "T1", CommentID: 9, Path: "a.ts", Asks: []Ask{{Author: "jkjamies", Body: "rename"}}}
	ok := Task{ID: "kw-pr7-r1", Kind: KindResolve, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "KW-1: x"},
		PR: &PullRequest{Number: 7, HeadRef: "agy/KW-1", HeadSHA: sha, Round: 1, Threads: []Thread{thread}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid resolve task rejected: %v", err)
	}
	with := func(f func(p *PullRequest)) Task {
		t := ok
		pr := *ok.PR
		pr.Threads = append([]Thread{}, ok.PR.Threads...)
		f(&pr)
		t.PR = &pr
		return t
	}
	// A round can be for failing checks alone, or with threads.
	check := Check{ID: "C1", Name: "e2e", Summary: "1 failed"}
	for name, good := range map[string]Task{
		"checks alone":       with(func(p *PullRequest) { p.Threads, p.Checks = nil, []Check{check} }),
		"threads and checks": with(func(p *PullRequest) { p.Checks = []Check{check} }),
	} {
		if err := good.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := map[string]Task{
		"short sha":                  with(func(p *PullRequest) { p.HeadSHA = sha[:8] }),
		"no round":                   with(func(p *PullRequest) { p.Round = 0 }),
		"no threads or checks":       with(func(p *PullRequest) { p.Threads = nil }),
		"a check with a thread's ID": with(func(p *PullRequest) { p.Checks = []Check{{ID: "T1", Name: "e2e"}} }),
		"a check with no name":       with(func(p *PullRequest) { p.Checks = []Check{{ID: "C1", Name: " "}} }),
		"two checks with one ID":     with(func(p *PullRequest) { p.Checks = []Check{check, check} }),
		"duplicate thread":           with(func(p *PullRequest) { p.Threads = append(p.Threads, thread) }),
		"nothing asked":              with(func(p *PullRequest) { p.Threads[0].Asks = nil }),
		"no comment":                 with(func(p *PullRequest) { p.Threads[0].CommentID = 0 }),
	}
	for name, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("%s: invalid resolve task accepted", name)
		}
	}
}

func TestAnAnswerIsAVerdictOrNeedsAPerson(t *testing.T) {
	for verdict, want := range map[string]string{
		VerdictFixed:       VerdictFixed,
		VerdictInvalid:     VerdictInvalid,
		VerdictNeedsPerson: VerdictNeedsPerson,
		"":                 VerdictNeedsPerson,
		"maybe":            VerdictNeedsPerson,
	} {
		if got := (ThreadOutcome{Verdict: verdict}).Answer(); got != want {
			t.Errorf("Answer() of %q = %q, want %q", verdict, got, want)
		}
	}
}

func TestOnlyAReadyOrUnreviewedChangeGoesUp(t *testing.T) {
	for o, want := range map[Outcome]bool{ReadyForPR: true, Unreviewed: true, NeedsHuman: false, Failed: false, "merged": false} {
		if got := o.Publishable(); got != want {
			t.Errorf("%s.Publishable() = %v, want %v", o, got, want)
		}
	}
}

func TestAModelIsNamedSoAgyCantReadAFlag(t *testing.T) {
	for name, want := range map[string]bool{"gemini-3.8-flash-high": true, "claude-opus-4-6-thinking": true, "gpt-oss-120b-medium": true,
		"-x": false, "--sandbox=false": false, "": false, "two words": false, strings.Repeat("a", 101): false} {
		if got := ValidModel(name); got != want {
			t.Errorf("ValidModel(%q) = %v, want %v", name, got, want)
		}
	}
	b := Budget{Model: "--sandbox=false"}
	if err := b.Validate(); err == nil || !strings.Contains(err.Error(), "isn't a model's name") {
		t.Fatalf("Validate() = %v", err)
	}
	if b.Model = DefaultModel; b.Validate() != nil {
		t.Fatalf("Validate() = %v", b.Validate())
	}
}
