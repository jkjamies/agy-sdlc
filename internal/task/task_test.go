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
		func() Task { t := ok; t.Kind = KindResolve; return t }(), // arrives in Step 2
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
