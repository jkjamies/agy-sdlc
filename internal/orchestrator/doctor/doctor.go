// Package doctor checks that a machine is ready to run the framework, and
// says how to fix what isn't. Each check reads files and asks programs
// where they are; none changes anything. The orchestrator's doctor command
// runs them alongside injected runtime checkers, and so does its page.
package doctor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/jkjamies/agy-sdlc/internal/platform/agentrt"
	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// Status is how a check came out.
type Status = agentrt.CheckStatus

// The ways a check comes out.
const (
	OK   Status = agentrt.CheckOK   // works as it should
	Warn Status = agentrt.CheckWarn // works, but something is off
	Fail Status = agentrt.CheckFail // won't work until it is fixed
)

// Result is one check's outcome.
type Result = agentrt.CheckResult

// Checker runs a group of runtime- or environment-specific readiness checks.
type Checker interface {
	Check(ctx context.Context) []Result
}

// CheckerFunc adapts a function to Checker.
type CheckerFunc func(ctx context.Context) []Result

// Check calls f(ctx).
func (f CheckerFunc) Check(ctx context.Context) []Result { return f(ctx) }

// Run executes each non-nil checker in order and returns all check results.
func Run(ctx context.Context, checkers ...Checker) []Result {
	var out []Result
	for _, c := range checkers {
		if c != nil {
			out = append(out, c.Check(ctx)...)
		}
	}
	return out
}

// Failed reports whether any result failed.
func Failed(results []Result) bool {
	return slices.ContainsFunc(results, func(r Result) bool { return r.Status == Fail })
}

func ok(name, detail string) Result { return Result{Name: name, Status: OK, Detail: detail} }

// Program checks that name is on the path. A program that is missing fails,
// or with optional only warns, with fix as how to install it.
func Program(name, fix string, optional bool) Result {
	path, err := exec.LookPath(name)
	if err == nil {
		return ok(name, path)
	}
	status := Fail
	if optional {
		status = Warn
	}
	return Result{Name: name, Status: status, Detail: "not found on the path", Fix: fix}
}

// fold makes a path compare as macOS's disks do, without regard to case.
func fold(p string) string { return foldFor(runtime.GOOS, p) }

func foldFor(goos, p string) string {
	if goos == "darwin" {
		return strings.ToLower(p)
	}
	return p
}

// Inside reports whether path, as spelled, is dir or below it, without
// regard to case on macOS, as its disks compare names. Both are absolute.
func Inside(path, dir string) bool {
	rel, err := filepath.Rel(fold(filepath.Clean(dir)), fold(filepath.Clean(path)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Private checks that path is a directory only its owner can use, as the
// framework's folders must be: a real one, not a link, this user's, with
// no access for others. One that is missing passes: it is made so.
func Private(path string) Result {
	const name = "folder"
	info, err := os.Lstat(path)
	switch {
	case os.IsNotExist(err):
		return ok(name, path+": not made yet, and made private when it is")
	case err != nil:
		return Result{Name: name, Status: Fail, Detail: err.Error()}
	case info.Mode()&os.ModeSymlink != 0:
		return Result{Name: name, Status: Fail, Detail: path + " is a link", Fix: "make it a folder of its own: a link sends what goes there elsewhere"}
	case !info.IsDir():
		return Result{Name: name, Status: Fail, Detail: path + " is not a directory", Fix: "move it aside"}
	}
	if st, isUnix := info.Sys().(*syscall.Stat_t); isUnix && int(st.Uid) != os.Getuid() {
		return Result{Name: name, Status: Fail, Detail: path + " belongs to another user", Fix: "use a folder of your own"}
	}
	if info.Mode().Perm()&layout.PrivatePermMask != 0 {
		return Result{Name: name, Status: Warn, Detail: fmt.Sprintf("other users can reach %s (mode %o)", path, info.Mode().Perm()),
			Fix: "chmod 700 " + path}
	}
	return ok(name, path+": private")
}
