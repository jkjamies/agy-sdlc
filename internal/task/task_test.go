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
	if got.Kind != KindNew || got.Budget.MaxFixRounds != 2 || time.Duration(got.Budget.AgentTimeout) != 20*time.Minute {
		t.Fatalf("defaults not applied: %+v", got)
	}
}

func TestValidate(t *testing.T) {
	ok := Task{ID: "T-1", Kind: KindNew, Repo: "r", BaseRef: "main", Ticket: Ticket{Title: "x"}, Budget: Budget{MaxFixRounds: 2}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid task rejected: %v", err)
	}
	bad := []Task{
		func() Task { t := ok; t.ID = "../escape"; return t }(), // the ID becomes a directory name
		func() Task { t := ok; t.Repo = ""; return t }(),
		func() Task { t := ok; t.Ticket = Ticket{}; return t }(),
		func() Task { t := ok; t.Budget.MaxFixRounds = 9; return t }(),
		func() Task { t := ok; t.Kind = KindResolve; return t }(), // arrives in Step 2
	}
	for i, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("case %d: invalid task accepted: %+v", i, b)
		}
	}
}
