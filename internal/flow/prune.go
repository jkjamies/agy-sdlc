package flow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/store"
	"github.com/jkjamies/agy-sdlc/internal/task"
)

// Prune clears what a finished record's tasks left, and says what it
// cleared: each task's state and outputs under the outputs root, and in the
// publisher's own state its records, its planned rounds and the pull
// request's resolver record. The record itself stays, so a finished ticket
// never starts again. Only a name a task ID can have is touched, under the
// roots Dirs names, and a link is removed, never followed.
func (d Dirs) Prune(rec store.Record) ([]string, error) {
	// A root left empty would put every path below in the working folder.
	if !filepath.IsAbs(d.Own) || !filepath.IsAbs(d.Outputs.State) {
		return nil, fmt.Errorf("pruning takes absolute roots, not %q and %q", d.Own, d.Outputs.State)
	}
	ids := map[string]bool{}
	add := func(id string) {
		if task.ValidID(id) {
			ids[strings.ToLower(id)] = true
		}
	}
	add(rec.ID)
	add(rec.Task.ID)
	for _, r := range rec.Runs {
		add(r.TaskID)
	}
	// Every fix round of its pull request, by the names its rounds leave,
	// the ones its kept runs no longer name too.
	if rec.PR > 0 && repoconfig.ValidName(rec.Task.Repo) {
		prefix := strings.ToLower(fmt.Sprintf("%s-pr%d-r", rec.Task.Repo, rec.PR))
		for _, dir := range []string{d.Outputs.State, d.tasks(), filepath.Join(d.Own, "published")} {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				name := strings.TrimSuffix(strings.TrimSuffix(e.Name(), ".attempts.json"), ".json")
				if seq, ok := strings.CutPrefix(name, prefix); ok && seq != "" && strings.Trim(seq, "0123456789") == "" {
					add(name)
				}
			}
		}
	}
	var paths []string
	for id := range ids {
		paths = append(paths, d.Outputs.For(id).State, filepath.Join(d.tasks(), id+".json"), filepath.Join(d.tasks(), id+".attempts.json"), d.record(id))
	}
	if rec.PR > 0 && repoconfig.ValidName(rec.Task.Repo) {
		paths = append(paths, d.pr(rec.Task.Repo, rec.PR))
	}
	slices.Sort(paths)
	var cleared []string
	var errs []error
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			errs = append(errs, err)
			continue
		}
		cleared = append(cleared, p)
	}
	return cleared, errors.Join(errs...)
}
