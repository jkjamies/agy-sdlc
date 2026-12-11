package flow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// PruneTarget identifies the record, task IDs, repository, and pull request
// whose worker outputs and publisher state should be cleared.
type PruneTarget struct {
	RecordID string
	TaskID   string
	RunIDs   []string
	Repo     string
	PR       int
	PRURL    string
}

// Prune clears what a finished record's tasks left, and says what it
// cleared: each task's state and outputs under the outputs root, and in the
// publisher's own state its records, its planned rounds and the pull
// request's resolver record. The record itself stays, so a finished ticket
// never starts again. Only a name a task ID can have is touched, under the
// roots Dirs names, and a link is removed, never followed.
func (d Dirs) Prune(target PruneTarget) ([]string, error) {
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
	add(target.RecordID)
	add(target.TaskID)
	for _, id := range target.RunIDs {
		add(id)
	}
	// Every fix round of its pull request, by the names its rounds leave,
	// the ones its kept runs no longer name too. When PRURL identifies a
	// specific origin/repository, prune only that PR identity's scoped rounds
	// (plus legacy unscoped rounds only when the legacy checkpoint matches).
	if target.PR > 0 && repoconfig.ValidName(target.Repo) {
		var prefixes []string
		addUnscoped := func() {
			legacy := task.LegacyRoundTaskPrefix(target.Repo, target.PR)
			prefixes = append(prefixes, legacy)
			if bounded := task.RoundTaskPrefix(target.Repo, "", "", "", target.PR); bounded != legacy {
				prefixes = append(prefixes, bounded)
			}
		}
		if origin, owner, repo, ok := parsePRURLIdentity(target.PRURL); ok {
			prefixes = append(prefixes, task.RoundTaskPrefix(target.Repo, origin, owner, repo, target.PR))
			if legacyMatchesPRIdentity(d.pr(target.Repo, target.PR), origin, prFullName(owner, repo)) {
				addUnscoped()
			}
		} else {
			addUnscoped()
		}
		for _, dir := range []string{d.Outputs.State, d.tasks(), filepath.Join(d.Own, "published")} {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				name := strings.TrimSuffix(strings.TrimSuffix(e.Name(), ".attempts.json"), ".json")
				for _, prefix := range prefixes {
					if seq, ok := strings.CutPrefix(name, prefix); ok && seq != "" && strings.Trim(seq, "0123456789") == "" {
						add(name)
						break
					}
				}
			}
		}
	}
	var paths []string
	for id := range ids {
		paths = append(paths, d.Outputs.For(id).State, filepath.Join(d.tasks(), id+".json"), filepath.Join(d.tasks(), id+".attempts.json"), d.record(id))
	}
	if target.PR > 0 && repoconfig.ValidName(target.Repo) {
		if origin, owner, repo, ok := parsePRURLIdentity(target.PRURL); ok {
			paths = append(paths, d.prScoped(target.Repo, origin, owner, repo, target.PR))
			if legacy := d.pr(target.Repo, target.PR); legacyMatchesPRIdentity(legacy, origin, prFullName(owner, repo)) {
				paths = append(paths, legacy)
			}
		} else {
			paths = append(paths, d.pr(target.Repo, target.PR))
		}
	}
	slices.Sort(paths)
	var cleared []string
	var errs []error
	cleared = append(cleared, d.prunePlans(target.RecordID, &errs)...)
	cleared = append(cleared, d.pruneContext(target.RecordID, &errs)...)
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
	slices.Sort(cleared)
	return cleared, errors.Join(errs...)
}

// ClearReset removes plan logs, archived pass directories, and saved
// checkpoints under d.Outputs.State for a record explicitly reset by the owner.
// Plan logs and non-active task directories are cleared first so a cleanup
// failure stops before removing the active task's saved checkpoint.
func (d Dirs) ClearReset(target PruneTarget) error {
	if !filepath.IsAbs(d.Outputs.State) {
		return fmt.Errorf("clearing reset state takes an absolute outputs root, not %q", d.Outputs.State)
	}
	ids := map[string]bool{}
	add := func(id string) {
		if task.ValidID(id) {
			ids[strings.ToLower(id)] = true
		}
	}
	add(target.RecordID)
	add(target.TaskID)
	for _, id := range target.RunIDs {
		add(id)
	}
	var errs []error
	d.prunePlans(target.RecordID, &errs)
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	d.pruneContext(target.RecordID, &errs)
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	stateRoot, err := os.OpenRoot(d.Outputs.State)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer stateRoot.Close()
	activeID := strings.ToLower(target.TaskID)
	var others []string
	hasActive := false
	for id := range ids {
		if activeID != "" && id == activeID {
			hasActive = true
			continue
		}
		others = append(others, id)
	}
	slices.Sort(others)
	for _, id := range others {
		if err := removeInRoot(stateRoot, id); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if hasActive {
		return removeInRoot(stateRoot, activeID)
	}
	return nil
}

func removeInRoot(root *os.Root, name string) error {
	if _, err := root.Lstat(name); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return root.RemoveAll(name)
}

func (d Dirs) prunePlans(recordID string, errs *[]error) []string {
	if !task.ValidID(recordID) {
		return nil
	}
	stateRoot, err := os.OpenRoot(d.Outputs.State)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return nil
	}
	defer stateRoot.Close()
	info, err := stateRoot.Lstat(layout.PlansDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return nil
	}
	if !info.IsDir() {
		return nil
	}
	plansRoot, err := stateRoot.OpenRoot(layout.PlansDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return nil
	}
	defer plansRoot.Close()
	f, err := plansRoot.Open(".")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return nil
	}
	entries, err := f.ReadDir(-1)
	_ = f.Close()
	if err != nil {
		*errs = append(*errs, err)
	}
	plansDir := filepath.Join(d.Outputs.State, layout.PlansDir)
	planPrefix := strings.ToLower(recordID)
	planFiles := []string{
		planPrefix + ".progress.json",
		planPrefix + "-hydrate.steps.log",
		planPrefix + "-route.steps.log",
		planPrefix + "-triage.steps.log",
		planPrefix + "-plan.steps.log",
	}
	var cleared []string
	for _, e := range entries {
		if !slices.Contains(planFiles, strings.ToLower(e.Name())) {
			continue
		}
		if err := plansRoot.RemoveAll(e.Name()); err != nil {
			*errs = append(*errs, err)
			continue
		}
		cleared = append(cleared, filepath.Join(plansDir, e.Name()))
	}
	return cleared
}

func (d Dirs) pruneContext(recordID string, errs *[]error) []string {
	if !task.ValidID(recordID) || !filepath.IsAbs(d.Own) {
		return nil
	}
	ownRoot, err := os.OpenRoot(d.Own)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return nil
	}
	defer ownRoot.Close()
	info, err := ownRoot.Lstat("context")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return nil
	}
	if !info.IsDir() {
		return nil
	}
	ctxRoot, err := ownRoot.OpenRoot("context")
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return nil
	}
	defer ctxRoot.Close()
	name := strings.ToLower(recordID)
	if _, err := ctxRoot.Lstat(name); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			*errs = append(*errs, err)
		}
		return nil
	}
	if err := ctxRoot.RemoveAll(name); err != nil {
		*errs = append(*errs, err)
		return nil
	}
	return []string{filepath.Join(d.Own, "context", name)}
}
