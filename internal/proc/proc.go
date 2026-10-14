// Package proc starts external processes the worker does not trust to clean
// up after themselves: each runs in its own process group, a timeout kills the
// whole group, and a child that keeps a pipe open can't hang the worker.
package proc

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Group puts cmd in its own process group and kills the whole group when
// cmd's context is done. waitDelay bounds how long Wait lingers on pipes a
// child kept open after the context ended. cmd must come from
// exec.CommandContext: exec refuses to start one with a kill of its own
// otherwise.
func Group(cmd *exec.Cmd, waitDelay time.Duration) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = waitDelay
}

// KillGroup kills anything still running in cmd's process group after cmd
// itself exited, such as a preview server a check started and left behind.
func KillGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = killGroup(cmd)
	}
}

func killGroup(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// keep lists the variables a scrubbed environment passes through. Everything
// else is dropped, including SSH_AUTH_SOCK and any tokens, so a process that
// runs code the agent wrote can't borrow the user's credentials from it.
var keep = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"TMPDIR": true, "TERM": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
}

// CleanEnv returns the scrubbed current environment plus extra.
func CleanEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && keep[k] {
			env = append(env, kv)
		}
	}
	return append(env, extra...)
}
