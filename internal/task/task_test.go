package task

import (
	"os"
	"path/filepath"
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
	bad := map[string]Task{
		"short sha":        with(func(p *PullRequest) { p.HeadSHA = sha[:8] }),
		"no round":         with(func(p *PullRequest) { p.Round = 0 }),
		"no threads":       with(func(p *PullRequest) { p.Threads = nil }),
		"duplicate thread": with(func(p *PullRequest) { p.Threads = append(p.Threads, thread) }),
		"nothing asked":    with(func(p *PullRequest) { p.Threads[0].Asks = nil }),
		"no comment":       with(func(p *PullRequest) { p.Threads[0].CommentID = 0 }),
	}
	for name, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("%s: invalid resolve task accepted", name)
		}
	}
}
