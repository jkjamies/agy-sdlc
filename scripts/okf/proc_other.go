//go:build !unix

package main

import (
	"os/exec"
	"time"
)

func groupCmd(cmd *exec.Cmd, waitDelay time.Duration) {
	cmd.WaitDelay = waitDelay
}
