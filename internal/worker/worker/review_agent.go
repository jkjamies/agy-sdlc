package worker

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/agy"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// reviewAgentWithDirs configures a separate, read-only agy runner for
// adversarial code review in slot 1..slots using agy.ReadOnlySlotSettings and
// agy.ReviewSchema.
func (w Worker) reviewAgentWithDirs(t task.Task, cfg repoconfig.Config, slot, slots int, readOnlyDirs []string) (agy.Runner, error) {
	settings, err := agy.ReadOnlySlotSettings(w.Layout.Work, w.Layout.State, t.ID, slot, slots, readOnlyDirs...)
	if err != nil {
		return agy.Runner{}, err
	}
	schemaDir := filepath.Join(w.Layout.State, "schemas")
	if err := os.MkdirAll(schemaDir, layout.DirMode); err != nil {
		return agy.Runner{}, err
	}
	schemaPath := filepath.Join(schemaDir, fmt.Sprintf("slot-%d-agy-review.json", slot))
	if err := os.WriteFile(schemaPath, []byte(agy.ReviewSchema), layout.FileMode); err != nil {
		return agy.Runner{}, err
	}
	model := cmp.Or(t.ReviewModel, task.DefaultReviewModel)
	return agy.Runner{
		Bin:         "agy",
		Model:       model,
		Timeout:     time.Duration(t.Budget.AgentTimeout),
		MaxDuration: t.Budget.Duration(),
		SchemaPath:  schemaPath,
		Settings:    settings,
		Sandbox:     w.Sandbox,
		Env:         envFrom(cfg.Env),
	}, nil
}
