// Package gitx holds the git operations the worker performs itself. The agent
// never writes to git: it leaves its change in the working tree, and the worker
// reads and packages it from there.
//
// The agent can write anything in the work tree, including a .git file or
// directory there, and the worker's git runs outside agy's sandbox. So the git
// directory lives outside the work tree, where the agent can't write, every
// command names it explicitly, and system and global config are ignored.
package gitx

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/jkjamies/agy-sdlc/internal/proc"
)

// Repo is a checkout whose git directory is kept outside the work tree.
type Repo struct {
	GitDir   string
	WorkTree string
}

// Env makes a child process (a check, or the CodeRabbit CLI) use the trusted
// git directory rather than whatever the work tree's .git now points at.
func (r Repo) Env() []string {
	return append([]string{"GIT_DIR=" + r.GitDir, "GIT_WORK_TREE=" + r.WorkTree}, safeEnv...)
}

var safeEnv = []string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}

// safeArgs switch off every way a config file could make git run a program
// while the worker inspects the tree.
var safeArgs = []string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}

// diffArgs make diff output independent of config and attributes.
var diffArgs = []string{"--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/"}

func run(ctx context.Context, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, safeArgs...), args...)...)
	cmd.Env = env
	proc.Group(cmd, 5*time.Second)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func (r Repo) git(ctx context.Context, args ...string) ([]byte, error) {
	full := append([]string{"--git-dir=" + r.GitDir, "--work-tree=" + r.WorkTree}, args...)
	return run(ctx, proc.CleanEnv(safeEnv...), full...)
}

// Clone makes a shallow clone of one branch, with the git directory at
// r.GitDir. It keeps the inherited environment so SSH agent auth still works.
func Clone(ctx context.Context, url, branch string, r Repo) error {
	env := append(proc.CleanEnv(safeEnv...), sshEnv()...)
	_, err := run(ctx, env, "clone", "--quiet", "--depth", "1", "--branch", branch,
		"--separate-git-dir="+r.GitDir, "--", url, r.WorkTree)
	return err
}

// HeadSHA returns the commit HEAD points at in the trusted git directory.
func (r Repo) HeadSHA(ctx context.Context) (string, error) {
	out, err := r.git(ctx, "rev-parse", "HEAD")
	return strings.TrimSpace(string(out)), err
}

// Changed lists every path that differs from base: committed, staged and
// unstaged changes to tracked files, plus untracked files that aren't
// ignored. It measures against the same base as Patch. Renames are split into
// a deletion and an addition, so both paths are listed. Ignored files are not
// listed; the run checks protected paths on disk as well, for that reason.
func (r Repo) Changed(ctx context.Context, base string) ([]string, error) {
	tracked, err := r.git(ctx, append(append([]string{"diff"}, diffArgs...), "--name-only", "-z", "--no-renames", base)...)
	if err != nil {
		return nil, err
	}
	untracked, err := r.git(ctx, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var paths []string
	for _, p := range strings.Split(string(tracked)+string(untracked), "\x00") {
		if p != "" && !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// Patch stages everything and returns a binary diff against base, plus the
// list of changed files.
func (r Repo) Patch(ctx context.Context, base string) ([]byte, []string, error) {
	if _, err := r.git(ctx, "add", "--all"); err != nil {
		return nil, nil, err
	}
	patch, err := r.git(ctx, append(append([]string{"diff", "--cached"}, diffArgs...), "--binary", base)...)
	if err != nil {
		return nil, nil, err
	}
	names, err := r.git(ctx, append(append([]string{"diff", "--cached"}, diffArgs...), "--name-only", "-z", "--no-renames", base)...)
	if err != nil {
		return nil, nil, err
	}
	var files []string
	for _, n := range strings.Split(string(names), "\x00") {
		if n != "" {
			files = append(files, n)
		}
	}
	return patch, files, nil
}

// Blob returns a file's content at rev, or nil when rev has no file at path.
func (r Repo) Blob(ctx context.Context, rev, path string) ([]byte, error) {
	// Literal pathspecs, so a path such as ":/x" or ":(glob)*" is a name.
	out, err := r.git(ctx, "--literal-pathspecs", "ls-tree", "-z", "--full-tree", rev, "--", path)
	if err != nil {
		return nil, err
	}
	// Each entry is "<mode> <type> <object>\t<path>".
	meta, _, ok := strings.Cut(string(out), "\t")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 3 || fields[1] != "blob" {
		return nil, nil
	}
	return r.git(ctx, "cat-file", "blob", fields[2])
}

// Reach checks that url can be read, and has branch, the way Clone reads it:
// with the SSH agent alone, and none of the user's git config.
func Reach(ctx context.Context, url, branch string) error {
	env := append(proc.CleanEnv(safeEnv...), sshEnv()...)
	out, err := run(ctx, env, "ls-remote", "--", url, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) == "" {
		return fmt.Errorf("%s has no branch %s", url, branch)
	}
	return nil
}
