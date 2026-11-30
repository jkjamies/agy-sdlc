package gitx

import (
	"os"
	"strings"
)

// sshEnv passes through what an SSH clone needs and nothing else.
func sshEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); k == "SSH_AUTH_SOCK" || k == "SSH_AGENT_PID" {
			env = append(env, kv)
		}
	}
	return env
}
