// Package gitx holds the few git operations the worker performs itself. The
// agent never writes to git: it leaves its change in the working tree, and the
// worker reads and packages it from there.
package gitx

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// Clone makes a shallow clone of one branch into dir.
func Clone(ctx context.Context, url, branch, dir string) error {
	_, err := git(ctx, "", "clone", "--quiet", "--depth", "1", "--branch", branch, "--", url, dir)
	return err
}

// HeadSHA returns the checked-out commit.
func HeadSHA(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "HEAD")
	return strings.TrimSpace(string(out)), err
}

// Changed lists every path that differs from HEAD, untracked files included.
// Both sides of a rename are listed, so a rename out of a protected path is
// still caught.
func Changed(ctx context.Context, dir string) ([]string, error) {
	out, err := git(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var paths []string
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		entry := fields[i]
		if len(entry) < 4 {
			continue
		}
		status, path := entry[:2], entry[3:]
		paths = append(paths, path)
		if status[0] == 'R' || status[0] == 'C' {
			i++ // the next field is the original path
			if i < len(fields) && fields[i] != "" {
				paths = append(paths, fields[i])
			}
		}
	}
	return paths, nil
}

// Patch stages everything and returns a binary diff against base, plus the
// list of changed files.
func Patch(ctx context.Context, dir, base string) ([]byte, []string, error) {
	if _, err := git(ctx, dir, "add", "--all"); err != nil {
		return nil, nil, err
	}
	patch, err := git(ctx, dir, "diff", "--cached", "--binary", base)
	if err != nil {
		return nil, nil, err
	}
	names, err := git(ctx, dir, "diff", "--cached", "--name-only", "-z", base)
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
