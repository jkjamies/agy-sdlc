package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
	"github.com/jkjamies/agy-sdlc/internal/worker/run"
)

// MirrorQueue is implemented by remote queues capable of streaming a claimed
// task's git bundle and shallow boundary SHAs from the orchestrator.
type MirrorQueue interface {
	FetchMirror(claim, dstPath string) ([]string, error)
}

func (w Worker) configureMirrorDeps(ctx context.Context, q Queue, claim string, t task.Task, deps *run.Deps) (func(), error) {
	copies := gitx.Copies{Dir: filepath.Join(w.Layout.State, "copies"), Locks: w.locks()}
	if t.MirrorKey == "" {
		// Through a copy of the repo kept between runs, so a run fetches what
		// changed rather than cloning it all again.
		deps.Clone = copies.Clone
		return func() {}, nil
	}
	pinnedSHA, err := pinnedTaskSHA(t)
	if err != nil {
		return nil, err
	}
	if mq, ok := q.(MirrorQueue); ok && claim != "" {
		return w.configureSocketMirrorDeps(ctx, mq, claim, pinnedSHA, deps)
	}
	key := t.MirrorKey
	deps.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
		return copies.CloneOffline(ctx, key, url, branch, pinnedSHA, repo)
	}
	deps.PrepareMerge = func(ctx context.Context, _, _, _, headSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error) {
		return copies.PrepareMergeOffline(ctx, key, headSHA, baseSHA, diffDir, protectedFn, repo)
	}
	deps.PrepareSeedMerge = func(ctx context.Context, _, _, seedCommitSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error) {
		return copies.PrepareSeedMergeOffline(ctx, key, seedCommitSHA, baseSHA, diffDir, protectedFn, repo)
	}
	deps.EnsureCommit = func(ctx context.Context, _, _, commitSHA, currentBaseSHA string, repo gitx.Repo) error {
		return copies.EnsureCommitOffline(ctx, key, commitSHA, currentBaseSHA, repo)
	}
	return func() {}, nil
}

func (w Worker) configureSocketMirrorDeps(ctx context.Context, mq MirrorQueue, claim, pinnedSHA string, deps *run.Deps) (func(), error) {
	tmpRoot := filepath.Join(w.Layout.State, "tmp")
	if err := os.MkdirAll(tmpRoot, layout.DirMode); err != nil {
		return nil, err
	}
	stageDir, err := os.MkdirTemp(tmpRoot, "mirror-*")
	if err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.RemoveAll(stageDir) }
	bundlePath := filepath.Join(stageDir, "task.bundle")
	shallowSHAs, err := mq.FetchMirror(claim, bundlePath)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("fetch mirror bundle: %w", err)
	}
	unpackedDir := filepath.Join(stageDir, "mirror.git")
	if err := gitx.UnpackBundle(ctx, bundlePath, shallowSHAs, unpackedDir); err != nil {
		cleanup()
		return nil, fmt.Errorf("unpack mirror bundle: %w", err)
	}
	_ = os.Remove(bundlePath)
	deps.Clone = func(ctx context.Context, url, branch string, repo gitx.Repo) error {
		return gitx.CloneOfflineFromDir(ctx, unpackedDir, url, branch, pinnedSHA, repo)
	}
	deps.PrepareMerge = func(ctx context.Context, _, _, _, headSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error) {
		return repo.PrepareMergeOffline(ctx, unpackedDir, headSHA, baseSHA, diffDir, protectedFn)
	}
	deps.PrepareSeedMerge = func(ctx context.Context, _, _, seedCommitSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error) {
		return repo.PrepareSeedMergeOffline(ctx, unpackedDir, seedCommitSHA, baseSHA, diffDir, protectedFn)
	}
	deps.EnsureCommit = func(ctx context.Context, _, _, commitSHA, currentBaseSHA string, repo gitx.Repo) error {
		return repo.EnsureCommitOffline(ctx, unpackedDir, commitSHA, currentBaseSHA)
	}
	return cleanup, nil
}

func pinnedTaskSHA(t task.Task) (string, error) {
	if t.Kind == task.KindResolve {
		if t.PR == nil || t.PR.HeadSHA == "" {
			return "", errors.New("mirrored resolve task is missing pr.head_sha")
		}
		return t.PR.HeadSHA, nil
	}
	if t.BaseSHA == "" {
		return "", errors.New("mirrored new task is missing base_sha")
	}
	return t.BaseSHA, nil
}
