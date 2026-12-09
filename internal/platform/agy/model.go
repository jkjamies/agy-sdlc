package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Model is a model as agy resolves the name it is given, as it resolves
// gemini-3.8-flash to gemini-3.8-flash-high.
type Model struct {
	ID     string `json:"id"`
	Label  string `json:"label"`  // as agy shows it, such as "Gemini 3.8 Flash (High)"
	Effort string `json:"effort"` // "" for a model without levels
}

// resolveTimeout bounds asking agy which model a run uses, which starts no
// turn.
const resolveTimeout = 30 * time.Second

// Resolve asks agy, in dir, which model a run with r's --model uses. A
// turn's JSON names no model, so this is how a result says which ran:
// agy's /model answers in print mode without a turn, so no quota is spent.
func (r Runner) Resolve(ctx context.Context, dir string) (Model, error) {
	args := []string{"-p", "/model", "--output-format", "json"}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(r.Env...)
	proc.Group(cmd, 5*time.Second)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return Model{}, fmt.Errorf("agy /model: %w", err)
	}
	var answer struct {
		Status  string `json:"status"`
		Command struct {
			Name string `json:"name"`
			Data Model  `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &answer); err != nil {
		return Model{}, fmt.Errorf("agy /model: %w", err)
	}
	if answer.Status != "SUCCESS" || answer.Command.Name != "model" || answer.Command.Data.ID == "" {
		return Model{}, errors.New("agy /model named no model")
	}
	return answer.Command.Data, nil
}

// Models lists the models agy can run, as `agy models` does, in dir: each
// one's ID and label. It starts no turn and spends no quota, but agy asks
// its service, so it needs the network and agy's sign-in. A line that
// doesn't name a model, such as the one saying it is fetching them, is
// skipped.
func (r Runner) Models(ctx context.Context, dir string) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Bin, "models")
	cmd.Dir = dir
	cmd.Env = proc.CleanEnv(r.Env...)
	proc.Group(cmd, 5*time.Second)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("agy models: %w", err)
	}
	var models []Model
	for _, line := range strings.Split(stdout.String(), "\n") {
		id, label, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && task.ValidModel(id) {
			models = append(models, Model{ID: id, Label: strings.TrimSpace(label)})
		}
	}
	if len(models) == 0 {
		return nil, errors.New("agy models listed no models")
	}
	return models, nil
}
