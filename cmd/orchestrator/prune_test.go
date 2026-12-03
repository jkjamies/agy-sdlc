package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/store"
)

func TestServesOrchestratorPrunesTheOutputs(t *testing.T) {
	e, _ := setupEnv(t, "")
	o, release, err := e.build()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if o.PruneAfter != 14*24*time.Hour || o.Prune == nil {
		t.Fatalf("PruneAfter = %s; the default is 14 days", o.PruneAfter)
	}
	// A finished record's task state, where the worker's outputs are.
	state := filepath.Join(e.outputs, "kw-1", "out")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := o.Prune(store.Record{ID: "KW-1", State: store.Merged}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(state)); !os.IsNotExist(err) {
		t.Fatalf("the record's task state is still there: %v", err)
	}
}
