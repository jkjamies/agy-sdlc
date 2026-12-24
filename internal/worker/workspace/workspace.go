// Package workspace prepares a task's checkout, runs repository setup
// commands, loads and applies resumed checkpoints, prepares 3-way base and
// seed merges, and stages bounded, credential-redacted diff and log files.
// Everything inside the checkout and any loaded checkpoint is untrusted until
// verified.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/platform/gitx"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
	"github.com/jkjamies/agy-sdlc/internal/platform/repoconfig"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

// Timeout and size limits for checkout setup, checkpoint loading, and log
// staging.
const (
	DefaultCheckTimeout = 10 * time.Minute
	LogTailBytes        = 8 * 1024
	MaxStagedLog        = 8 << 20
	// CloneTimeout bounds the clone so a stalled network connection does not
	// hold a worker slot indefinitely.
	CloneTimeout = 10 * time.Minute

	MaxCheckpointResult          = 1 << 20
	MaxCheckpointPatch           = 16 << 20
	MaxCheckpointTail            = 12 * 1024
	MaxCheckpointReview          = 8 << 20
	MaxSeedNote                  = 64 * 1024
	MaxCheckpointEntries         = 512
	MaxConflictSeparatorContexts = 512
	MaxConflictSeparatorWidths   = 16
	AttemptsDir                  = "attempts"
	MaxArchivedPasses            = 10

	DefaultSeedCheckTimeout = 5 * time.Second
)

// Workspace owns checkout setup, merge preparation, checkpoint seed staging,
// command execution, and read-only diff/log directories for one task run.
type Workspace struct {
	Task             task.Task
	Config           repoconfig.Config
	Paths            layout.Paths
	FinalOut         string
	Repo             gitx.Repo
	BaseSHA          string
	MergePrep        gitx.MergePrep
	HasMergePrep     bool
	MergeHeadSHA     string
	MergeBaseSHA     string
	DiffDir          string
	LogDir           string
	ReadOnlyDirs     []string
	Seed             Checkpoint
	SeedVerdict      SeedVerdict
	SeedConflicts    []string
	SeedMarkerless   map[string]gitx.MarkerlessConflict
	SeedSeparators   map[string][]gitx.ConflictSeparator
	PlanTargets      []task.ResolvedPlanTarget
	CloneTimeout     time.Duration
	SeedFetchTimeout time.Duration

	CloneFn            func(ctx context.Context, url, branch string, repo gitx.Repo) error
	PrepareMergeFn     func(ctx context.Context, url, headRef, baseRef, headSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error)
	PrepareSeedMergeFn func(ctx context.Context, url, baseRef, seedCommitSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error)
	FetchSeedFn        func(ctx context.Context, cloneURL, baseRef, seedBaseSHA, currentBaseSHA string) error
	ExecFn             func(ctx context.Context, dir string, env, argv []string, log io.Writer) error
	SandboxFn          func(argv []string) ([]string, error)
	FenceFn            func(label string) string

	MatchProtectedFn func(paths []string) []string
	InspectTreeFn    func(ctx context.Context) (changed, protected []string, err error)
	ScanSecretsFn    func(ctx context.Context, paths []string, extraBases ...string) ([]string, error)
	FindSymlinksFn   func(paths []string) []string
	OnSymlinksFn     func(mappings []gitx.SymlinkMapping)
	OnProgressFn     func(force bool, fn func(*task.Progress))
}

// DefaultPrepareMerge delegates base-sync merge preparation to repo.PrepareMerge.
func DefaultPrepareMerge(ctx context.Context, url, headRef, baseRef, headSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error) {
	return repo.PrepareMerge(ctx, url, headRef, baseRef, headSHA, baseSHA, diffDir, protectedFn)
}

// DefaultPrepareSeedMerge delegates resumed seed-merge preparation to
// repo.PrepareSeedMerge.
func DefaultPrepareSeedMerge(ctx context.Context, url, baseRef, seedCommitSHA, baseSHA, diffDir string, protectedFn func(string) bool, repo gitx.Repo) (gitx.MergePrep, error) {
	return repo.PrepareSeedMerge(ctx, url, baseRef, seedCommitSHA, baseSHA, diffDir, protectedFn)
}

// IsMergeSync reports whether the task is syncing a pull request with its base
// branch.
func (w *Workspace) IsMergeSync() bool {
	return w.Task.PR != nil && w.Task.PR.BaseSHA != ""
}

// ResolvePlanTargets checks each valid PlanTarget in w.Task against w.BaseSHA
// using batched literal-pathspec ls-tree blob lookups and classifies whether
// each planned file is unchanged, modified, deleted/renamed, newly created
// upstream, or still a planned new file.
func (w *Workspace) ResolvePlanTargets(ctx context.Context) ([]task.ResolvedPlanTarget, error) {
	if len(w.Task.PlanTargets) == 0 || w.BaseSHA == "" {
		return nil, nil
	}
	paths := make([]string, 0, len(w.Task.PlanTargets))
	for _, pt := range w.Task.PlanTargets {
		if task.ValidTargetPath(pt.Path) {
			paths = append(paths, pt.Path)
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	entries, err := w.Repo.TargetBlobs(ctx, w.BaseSHA, paths)
	if err != nil {
		return nil, err
	}
	resolved := make([]task.ResolvedPlanTarget, 0, len(paths))
	for _, pt := range w.Task.PlanTargets {
		if !task.ValidTargetPath(pt.Path) {
			continue
		}
		entry := entries[pt.Path]
		rt := task.ResolvedPlanTarget{Target: pt}
		if pt.BlobSHA != "" {
			switch entry.Kind {
			case gitx.TargetBlob:
				rt.CurrentSHA = entry.BlobSHA
				if entry.BlobSHA == pt.BlobSHA {
					rt.Drift = task.DriftUnchanged
				} else {
					rt.Drift = task.DriftModified
				}
			case gitx.TargetNonBlob:
				rt.Drift = task.DriftModified
			default:
				rt.Drift = task.DriftDeleted
			}
		} else {
			switch entry.Kind {
			case gitx.TargetBlob:
				rt.CurrentSHA = entry.BlobSHA
				rt.Drift = task.DriftCreatedUpstream
			case gitx.TargetNonBlob:
				rt.Drift = task.DriftCreatedUpstream
			default:
				rt.Drift = task.DriftPlannedNew
			}
		}
		resolved = append(resolved, rt)
	}
	return resolved, nil
}

// ValidateSandbox checks that every setup and check command can be wrapped
// with Seatbelt before anything runs when SandboxChecks is enabled.
func (w *Workspace) ValidateSandbox() error {
	if !w.Config.SandboxChecks {
		return nil
	}
	if w.SandboxFn == nil {
		return errors.New("the repo config asks for sandbox_checks, and the Seatbelt sandbox is macOS's alone")
	}
	commands := append([]repoconfig.Command{}, w.Config.Setup...)
	for _, ch := range w.Config.Checks {
		commands = append(commands, ch.Command)
	}
	if uv := w.Config.UIVerify; uv != nil && uv.Enabled() {
		commands = append(commands, uv.Build...)
		commands = append(commands, uv.Install...)
		commands = append(commands, uv.Start...)
		commands = append(commands, uv.ReadyCheck...)
		commands = append(commands, uv.Teardown...)
	}
	for _, argv := range commands {
		if _, err := w.SandboxFn(argv); err != nil {
			return fmt.Errorf("sandbox_checks: %w", err)
		}
	}
	return nil
}

// Clone checks out branch and gives up once it has taken CloneTimeout.
func (w *Workspace) Clone(ctx context.Context, branch string) error {
	timeout := w.cloneTimeout()
	errSlow := fmt.Errorf("the clone took longer than %s", timeout)
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, errSlow)
	defer cancel()
	cloneFn := w.CloneFn
	if cloneFn == nil {
		cloneFn = gitx.Clone
	}
	err := cloneFn(ctx, w.Config.CloneURL, branch, w.Repo)
	if err != nil && errors.Is(context.Cause(ctx), errSlow) {
		return fmt.Errorf("%w: %v", errSlow, err)
	}
	return err
}

// RunSetup runs each configured setup command in order inside the checkout.
func (w *Workspace) RunSetup(ctx context.Context) error {
	for i, argv := range w.Config.Setup {
		logName := fmt.Sprintf("setup-%d.log", i+1)
		if w.OnProgressFn != nil {
			w.OnProgressFn(true, func(p *task.Progress) {
				p.Stage = task.StageSetup
				p.CheckIndex = i + 1
				p.CheckTotal = len(w.Config.Setup)
				p.CurrentCheck = fmt.Sprintf("setup-%d", i+1)
				p.ActiveLog = layout.LogsDir + "/" + logName
			})
		}
		if err := w.Exec(ctx, argv, DefaultCheckTimeout, logName); err != nil {
			return fmt.Errorf("setup `%s`: %w", strings.Join(argv, " "), err)
		}
	}
	return nil
}

// PrepareMerge runs the 3-way merge of BaseRef onto HeadSHA, bounded by
// CloneTimeout.
func (w *Workspace) PrepareMerge(ctx context.Context) (gitx.MergePrep, error) {
	timeout := w.cloneTimeout()
	errSlow := fmt.Errorf("preparing the merge took longer than %s", timeout)
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, errSlow)
	defer cancel()
	fn := w.PrepareMergeFn
	if fn == nil {
		fn = DefaultPrepareMerge
	}
	prep, err := fn(ctx, w.Config.CloneURL, w.Task.PR.HeadRef, w.Task.BaseRef, w.Task.PR.HeadSHA, w.Task.PR.BaseSHA, w.DiffDir, w.isProtected, w.Repo)
	if err != nil && errors.Is(context.Cause(ctx), errSlow) {
		return gitx.MergePrep{}, fmt.Errorf("%w: %v", errSlow, err)
	}
	return prep, err
}

// EnsureSeedCommit fetches the saved checkpoint's base commit so a 3-way seed
// merge can run when BaseRef has advanced.
func (w *Workspace) EnsureSeedCommit(ctx context.Context, baseRef, seedBaseSHA, currentBaseSHA string) error {
	timeout := w.cloneTimeout()
	errSlow := fmt.Errorf("fetching the saved patch's base commit took longer than %s", timeout)
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, errSlow)
	defer cancel()
	var err error
	if w.FetchSeedFn != nil {
		err = w.FetchSeedFn(ctx, w.Config.CloneURL, baseRef, seedBaseSHA, currentBaseSHA)
	} else {
		err = w.Repo.EnsureCommit(ctx, w.Config.CloneURL, baseRef, seedBaseSHA, currentBaseSHA)
	}
	if err != nil && errors.Is(context.Cause(ctx), errSlow) {
		return fmt.Errorf("%w: %v", errSlow, err)
	}
	return err
}

// PrepareSeedMerge runs the 3-way merge of a resumed seed commit onto the
// current BaseRef tip, bounded by CloneTimeout.
func (w *Workspace) PrepareSeedMerge(ctx context.Context, baseRef, seedCommitSHA, baseSHA string) (gitx.MergePrep, error) {
	timeout := w.cloneTimeout()
	errSlow := fmt.Errorf("preparing the saved patch merge took longer than %s", timeout)
	ctx, cancel := context.WithTimeoutCause(ctx, timeout, errSlow)
	defer cancel()
	fn := w.PrepareSeedMergeFn
	if fn == nil {
		fn = DefaultPrepareSeedMerge
	}
	prep, err := fn(ctx, w.Config.CloneURL, baseRef, seedCommitSHA, baseSHA, w.DiffDir, w.isProtected, w.Repo)
	if err != nil && errors.Is(context.Cause(ctx), errSlow) {
		return gitx.MergePrep{}, fmt.Errorf("%w: %v", errSlow, err)
	}
	return prep, err
}

// Exec runs a setup command or repository check in the checkout with a
// scrubbed environment pointed at the trusted git directory.
func (w *Workspace) Exec(ctx context.Context, argv []string, timeout time.Duration, logName string) error {
	f, err := w.OpenLog(logName)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	env := proc.CleanEnv(append(envList(w.Config.Env), w.Repo.Env()...)...)
	if w.Config.SandboxChecks {
		wrapped, err := w.SandboxFn(argv)
		if err != nil {
			return err
		}
		argv = wrapped
	}
	execFn := w.ExecFn
	if execFn == nil {
		execFn = ExecCommand
	}
	return execFn(ctx, w.Paths.Checkout, env, argv, f)
}

// EnsureDiffDir binds DiffDir to preset or creates a temporary read-only diff
// directory, adding it to ReadOnlyDirs and returning its cleanup function.
func (w *Workspace) EnsureDiffDir(preset string) (func(), error) {
	return w.ensureScopedDir(preset, &w.DiffDir, MakeDiffDir)
}

// StageReviewDiff writes a scrubbed, rename/copy-aware (-M -C) unified diff
// from baseSHA to treeSHA into w.DiffDir with mode 0400 for review triage.
// It returns an empty ReviewDiff when w.DiffDir is unset.
func (w *Workspace) StageReviewDiff(ctx context.Context, baseSHA, treeSHA string) (gitx.ReviewDiff, error) {
	if w.DiffDir == "" || baseSHA == "" || treeSHA == "" {
		return gitx.ReviewDiff{}, nil
	}
	return w.Repo.WriteReviewDiff(ctx, baseSHA, treeSHA, w.DiffDir)
}

// StageReviewDeltaDiff writes a scrubbed, rename/copy-aware (-M -C) unified
// delta diff from fromSHA to toSHA into w.DiffDir under a separate "delta-"
// prefix so post-fix audit chunks never overwrite or get deleted by "review-"
// chunks.
func (w *Workspace) StageReviewDeltaDiff(ctx context.Context, fromSHA, toSHA string) (gitx.ReviewDiff, error) {
	if w.DiffDir == "" || fromSHA == "" || toSHA == "" {
		return gitx.ReviewDiff{}, nil
	}
	return w.Repo.WriteNamedReviewDiff(ctx, fromSHA, toSHA, w.DiffDir, "delta")
}

// EnsureLogDir binds LogDir to preset or creates a temporary read-only log
// directory, adding it to ReadOnlyDirs and returning its cleanup function.
func (w *Workspace) EnsureLogDir(preset string) (func(), error) {
	return w.ensureScopedDir(preset, &w.LogDir, MakeLogDir)
}

func (w *Workspace) ensureScopedDir(preset string, dst *string, mk func() (string, error)) (func(), error) {
	if preset != "" {
		*dst = preset
		if !slices.Contains(w.ReadOnlyDirs, preset) {
			w.ReadOnlyDirs = append(slices.Clone(w.ReadOnlyDirs), preset)
		}
		return func() {}, nil
	}
	dir, err := mk()
	if err != nil {
		return nil, err
	}
	*dst = dir
	w.ReadOnlyDirs = append(slices.Clone(w.ReadOnlyDirs), dir)
	return func() { _ = os.RemoveAll(dir) }, nil
}

// MakeDiffDir creates a task-scoped directory under /tmp (falling back to the
// OS temp directory) with resolved symlinks and 0700 permissions for staging
// read-only unified diff chunks.
func MakeDiffDir() (string, error) {
	return makeScopedDir("agy-diff-*")
}

// MakeLogDir creates a task-scoped directory under /tmp (falling back to the
// OS temp directory) with resolved symlinks and 0700 permissions for staging
// read-only check logs and CI check outputs.
func MakeLogDir() (string, error) {
	return makeScopedDir("agy-logs-*")
}

// MakeContextDir creates a task-scoped directory under /tmp (falling back to
// the OS temp directory) with resolved symlinks and 0700 permissions for
// staging read-only hydrated context attachments.
func MakeContextDir() (string, error) {
	return makeScopedDir("agy-ctx-*")
}

func makeScopedDir(pattern string) (string, error) {
	raw, err := os.MkdirTemp("/tmp", pattern)
	if err != nil {
		raw, err = os.MkdirTemp("", pattern)
		if err != nil {
			return "", err
		}
	}
	if err := os.Chmod(raw, layout.DirMode); err != nil {
		_ = os.RemoveAll(raw)
		return "", err
	}
	if resolved, rerr := filepath.EvalSymlinks(raw); rerr == nil {
		return resolved, nil
	}
	return raw, nil
}

// RecoverInterruptedOut restores out.prev into outDir if a previous atomic
// checkpoint swap crashed between moving outDir aside and moving out.stage in.
func RecoverInterruptedOut(stateDir, outDir string) error {
	_, err := os.Lstat(outDir)
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect output directory: %w", err)
	}
	prevOut := filepath.Join(stateDir, "out.prev")
	info, err := os.Lstat(prevOut)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect interrupted checkpoint backup: %w", err)
	}
	if !info.IsDir() {
		return nil
	}
	if err := os.Rename(prevOut, outDir); err != nil {
		return fmt.Errorf("restore interrupted checkpoint: %w", err)
	}
	return nil
}

// PrepareResumeDirs clears the checkout and non-out, non-attempts state entries
// while keeping p.Out and archived passes intact and creating an isolated
// out.stage/logs directory.
func PrepareResumeDirs(p layout.Paths) (string, error) {
	if err := os.RemoveAll(p.Checkout); err != nil {
		return "", fmt.Errorf("clear old task files: %w", err)
	}
	entries, err := os.ReadDir(p.State)
	if err != nil {
		return "", fmt.Errorf("read task state directory: %w", err)
	}
	keep := filepath.Base(p.Out)
	for _, entry := range entries {
		if entry.Name() == keep || entry.Name() == AttemptsDir {
			continue
		}
		if err := os.RemoveAll(filepath.Join(p.State, entry.Name())); err != nil {
			return "", fmt.Errorf("clear old task files: %w", err)
		}
	}
	stageOut := filepath.Join(p.State, "out.stage")
	if err := os.MkdirAll(filepath.Join(stageOut, layout.LogsDir), layout.DirMode); err != nil {
		return "", fmt.Errorf("create output directory: %w", err)
	}
	return stageOut, nil
}

// PrepareCleanDirs clears the checkout and all task state entries except
// archived passes under AttemptsDir, then creates p.Out/logs.
func PrepareCleanDirs(p layout.Paths) error {
	if err := os.RemoveAll(p.Checkout); err != nil {
		return fmt.Errorf("clear old task files: %w", err)
	}
	entries, err := os.ReadDir(p.State)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read task state directory: %w", err)
	}
	for _, entry := range entries {
		if entry.Name() == AttemptsDir {
			continue
		}
		if err := os.RemoveAll(filepath.Join(p.State, entry.Name())); err != nil {
			return fmt.Errorf("clear old task files: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Join(p.Out, layout.LogsDir), layout.DirMode); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	return nil
}

// ArchivePass snapshots a finished pass's result.json and regular log files
// from srcOut into <stateDir>/attempts/<seq>/ and prunes older archives beyond
// MaxArchivedPasses.
func ArchivePass(stateDir, srcOut string, resultBytes []byte) (string, error) {
	attemptsRoot := filepath.Join(stateDir, AttemptsDir)
	if err := os.MkdirAll(attemptsRoot, layout.DirMode); err != nil {
		return "", fmt.Errorf("create attempts directory: %w", err)
	}
	nextSeq, err := nextAttemptSeq(attemptsRoot)
	if err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(attemptsRoot, ".stage-*")
	if err != nil {
		return "", fmt.Errorf("stage archived pass: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := os.Chmod(stage, layout.DirMode); err != nil {
		return "", fmt.Errorf("chmod archived pass: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(stage, layout.LogsDir), layout.DirMode); err != nil {
		return "", fmt.Errorf("create archived logs directory: %w", err)
	}
	if len(resultBytes) == 0 && srcOut != "" {
		outRoot, oerr := os.OpenRoot(srcOut)
		if oerr == nil {
			resultBytes, _ = readRegularInRoot(outRoot, layout.ResultFile, MaxCheckpointResult)
			_ = outRoot.Close()
		}
	}
	if len(resultBytes) == 0 {
		return "", errors.New("no result.json to archive")
	}
	if err := os.WriteFile(filepath.Join(stage, layout.ResultFile), resultBytes, layout.FileMode); err != nil {
		return "", fmt.Errorf("write archived result.json: %w", err)
	}
	if srcOut != "" {
		copyLogsToArchive(srcOut, filepath.Join(stage, layout.LogsDir))
		ArchiveVerifyDir(filepath.Join(srcOut, "verify"), filepath.Join(stage, "verify"))
		ArchiveReproDir(filepath.Join(srcOut, "repro"), filepath.Join(stage, "repro"))
	}
	dst := filepath.Join(attemptsRoot, fmt.Sprintf("%04d", nextSeq))
	if err := os.Rename(stage, dst); err != nil {
		return "", fmt.Errorf("commit archived pass: %w", err)
	}
	committed = true
	pruneArchivedPasses(attemptsRoot, MaxArchivedPasses)
	return dst, nil
}

func nextAttemptSeq(attemptsRoot string) (int, error) {
	entries, err := os.ReadDir(attemptsRoot)
	if err != nil {
		return 0, fmt.Errorf("read attempts directory: %w", err)
	}
	highest := 0
	for _, entry := range entries {
		if seq, ok := parseAttemptSeq(entry.Name()); ok && seq > highest {
			highest = seq
		}
	}
	return highest + 1, nil
}

func parseAttemptSeq(name string) (int, bool) {
	if name == "" || strings.Trim(name, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(name)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func copyLogsToArchive(srcOut, dstLogs string) {
	outRoot, err := os.OpenRoot(srcOut)
	if err != nil {
		return
	}
	defer outRoot.Close()
	info, err := outRoot.Lstat(layout.LogsDir)
	if err != nil || !info.IsDir() {
		return
	}
	logsRoot, err := outRoot.OpenRoot(layout.LogsDir)
	if err != nil {
		return
	}
	defer logsRoot.Close()
	entries, err := fs.ReadDir(logsRoot.FS(), ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		data, ok := readRegularInRoot(logsRoot, name, MaxStagedLog)
		if !ok {
			continue
		}
		_ = os.WriteFile(filepath.Join(dstLogs, name), data, layout.FileMode)
	}
}

func pruneArchivedPasses(attemptsRoot string, limit int) {
	entries, err := os.ReadDir(attemptsRoot)
	if err != nil {
		return
	}
	type numbered struct {
		seq  int
		name string
	}
	var dirs []numbered
	for _, entry := range entries {
		if seq, ok := parseAttemptSeq(entry.Name()); ok {
			dirs = append(dirs, numbered{seq: seq, name: entry.Name()})
		}
	}
	if len(dirs) <= limit {
		return
	}
	sort.Slice(dirs, func(i, j int) bool { return dirs[i].seq < dirs[j].seq })
	for _, old := range dirs[:len(dirs)-limit] {
		_ = os.RemoveAll(filepath.Join(attemptsRoot, old.name))
	}
}

// CommitCheckpointDir atomically replaces finalOut with stageOut via prevOut,
// restoring prevOut if moving stageOut into place fails.
func CommitCheckpointDir(stageOut, finalOut, prevOut string) error {
	_ = os.RemoveAll(prevOut)
	hadFinal := true
	if _, err := os.Lstat(finalOut); errors.Is(err, fs.ErrNotExist) {
		hadFinal = false
	}
	if hadFinal {
		if err := os.Rename(finalOut, prevOut); err != nil {
			return err
		}
	}
	if err := os.Rename(stageOut, finalOut); err != nil {
		if hadFinal {
			_ = os.Rename(prevOut, finalOut)
		}
		return err
	}
	_ = os.RemoveAll(prevOut)
	return nil
}

// OpenLog opens a mode-0600 log file under Paths.Out/logs for writing.
func (w *Workspace) OpenLog(name string) (*os.File, error) {
	return os.OpenFile(filepath.Join(w.Paths.Out, layout.LogsDir, name), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, layout.FileMode)
}

// WriteLog writes b to Paths.Out/logs/name with mode 0600.
func (w *Workspace) WriteLog(name string, b []byte) {
	_ = os.WriteFile(filepath.Join(w.Paths.Out, layout.LogsDir, name), b, layout.FileMode)
}

// InstructionFiles lists the configured repository instruction files that
// resolve to regular files inside Paths.Checkout.
func (w *Workspace) InstructionFiles() []string {
	osRoot, err := os.OpenRoot(w.Paths.Checkout)
	if err != nil {
		return nil
	}
	defer osRoot.Close()
	var present []string
	for _, f := range w.Config.InstructionFiles {
		if _, tInfo, ok := evalRelInRoot(osRoot, f, 0); !ok || !tInfo.Mode().IsRegular() {
			continue
		}
		present = append(present, f)
	}
	return present
}

const maxCheckoutSymlinkHops = 40

func evalRelInRoot(osRoot *os.Root, rel string, hops int) (string, fs.FileInfo, bool) {
	clean := filepath.ToSlash(rel)
	if hops > maxCheckoutSymlinkHops || strings.HasPrefix(clean, "/") || strings.IndexByte(clean, 0) >= 0 {
		return "", nil, false
	}
	segs := strings.Split(clean, "/")
	var built []string
	for i, seg := range segs {
		switch seg {
		case "", ".":
			continue
		case "..":
			if len(built) == 0 {
				return "", nil, false
			}
			built = built[:len(built)-1]
			continue
		}
		if strings.TrimRight(strings.ToLower(seg), ". ") == ".git" {
			return "", nil, false
		}
		built = append(built, seg)
		prefix := strings.Join(built, "/")
		info, err := osRoot.Lstat(prefix)
		if err != nil {
			return "", nil, false
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			if hops == maxCheckoutSymlinkHops {
				return "", nil, false
			}
			rawTarget, rerr := osRoot.Readlink(prefix)
			if rerr != nil {
				return "", nil, false
			}
			target := filepath.ToSlash(rawTarget)
			if target == "" || strings.HasPrefix(target, "/") || strings.IndexByte(target, 0) >= 0 {
				return "", nil, false
			}
			joined := target
			if idx := strings.LastIndexByte(prefix, '/'); idx > 0 {
				joined = prefix[:idx] + "/" + target
			}
			if i+1 < len(segs) {
				joined += "/" + strings.Join(segs[i+1:], "/")
			}
			return evalRelInRoot(osRoot, joined, hops+1)
		}
		if i+1 < len(segs) && !info.IsDir() {
			return "", nil, false
		}
	}
	finalRel := "."
	if len(built) > 0 {
		finalRel = strings.Join(built, "/")
	}
	info, err := osRoot.Lstat(finalRel)
	if err != nil {
		return "", nil, false
	}
	return finalRel, info, true
}

// WriteAtomic writes b through a mode-0600 temporary file and rename so a
// reader never observes a half-written file.
func WriteAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// WriteTempPatch writes patch to a mode-0600 temporary file under dir and
// returns its path.
func WriteTempPatch(dir string, patch []byte) (string, error) {
	f, err := os.CreateTemp(dir, "seed-*.patch")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_, werr := f.Write(patch)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, layout.FileMode)
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return "", werr
	}
	return tmp, nil
}

// ExecCommand runs argv without a shell, in its own process group. A timeout
// kills the whole group, and so does a normal exit, so nothing a check started
// outlives it.
func ExecCommand(ctx context.Context, dir string, env, argv []string, log io.Writer) error {
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = env
	if log == nil {
		log = io.Discard
	}
	cmd.Stdout, cmd.Stderr = log, log
	proc.Group(cmd, 10*time.Second)
	err := cmd.Run()
	proc.KillGroup(cmd)
	return err
}

func (w *Workspace) cloneTimeout() time.Duration {
	if w.CloneTimeout > 0 {
		return w.CloneTimeout
	}
	return CloneTimeout
}

func (w *Workspace) matchProtected(paths []string) []string {
	if w.MatchProtectedFn != nil {
		return w.MatchProtectedFn(paths)
	}
	return w.Config.Protected(paths)
}

func (w *Workspace) isProtected(path string) bool {
	return len(w.matchProtected([]string{path})) > 0
}

func envList(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, k := range keys {
		env = append(env, k+"="+m[k])
	}
	return env
}
