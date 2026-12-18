package proc

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCleanEnvKeepsOnlyWhatItLists(t *testing.T) {
	dropped := []string{"GITHUB_TOKEN", "SSH_AUTH_SOCK", "GIT_DIR", "GIT_WORK_TREE", "AWS_SECRET_ACCESS_KEY", "OPENSSL_CONF", "home", "PATHX"}
	for _, k := range dropped {
		t.Setenv(k, "SENTINEL")
	}
	keptCA := []string{"NODE_USE_SYSTEM_CA", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE"}
	for _, k := range keptCA {
		t.Setenv(k, "/etc/certs/"+k)
	}
	keptSDK := []string{"ANDROID_HOME", "ANDROID_SDK_ROOT", "JAVA_HOME", "DEVELOPER_DIR"}
	for _, k := range keptSDK {
		t.Setenv(k, "/opt/sdk/"+k)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	env := CleanEnv("EXTRA=1", "PATH=/override")
	got := map[string][]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = append(got[k], v)
	}
	for _, k := range dropped {
		if _, ok := got[k]; ok {
			t.Errorf("%s passed through; only listed variables may", k)
		}
	}
	if strings.Contains(strings.Join(env, "\n"), "SENTINEL") {
		t.Fatal("a value from a dropped variable leaked")
	}
	for _, k := range keptCA {
		if v := got[k]; len(v) != 1 || v[0] != "/etc/certs/"+k {
			t.Errorf("%s = %v, want [/etc/certs/%s]", k, v, k)
		}
	}
	for _, k := range keptSDK {
		if v := got[k]; len(v) != 1 || v[0] != "/opt/sdk/"+k {
			t.Errorf("%s = %v, want [/opt/sdk/%s]", k, v, k)
		}
	}
	// Extra comes last, so it wins: exec uses a key's last value.
	if p := got["PATH"]; len(p) != 2 || p[0] != "/usr/bin:/bin" || p[1] != "/override" || env[len(env)-1] != "PATH=/override" {
		t.Fatalf("PATH = %v, env ends %q", p, env[len(env)-1])
	}
	if got["EXTRA"] == nil {
		t.Fatal("extra variables are added")
	}
}

// alive reports whether the process with the pid in path still runs.
func alive(t *testing.T, path string) bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return syscall.Kill(pid, 0) == nil
}

// waitDead polls until the process in path is gone, or fails the test.
func waitDead(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 50; i++ {
		if !alive(t, path) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the process outlived its group")
}

// waitFile polls until path exists.
func waitFile(t *testing.T, path string) {
	t.Helper()
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

func TestATimeoutKillsTheWholeGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	// The shell starts a grandchild and waits on it, as a check's script can.
	cmd := exec.CommandContext(ctx, "sh", "-c", `sleep 30 & echo $! > "$1"; wait`, "sh", pidFile)
	Group(cmd, time.Second)
	start := time.Now()
	_ = cmd.Run()
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("Run took %s; the timeout must end it", took)
	}
	waitFile(t, pidFile)
	waitDead(t, pidFile)
}

func TestKillGroupEndsWhatWasLeftBehind(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// The shell exits at once, leaving its grandchild running, as a check
	// that starts a preview server can.
	cmd := exec.CommandContext(context.Background(), "sh", "-c", `sleep 30 >/dev/null 2>&1 & echo $! > "$1"`, "sh", pidFile)
	Group(cmd, time.Second)
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	waitFile(t, pidFile)
	if !alive(t, pidFile) {
		t.Fatal("the leftover process should still run before KillGroup")
	}
	KillGroup(cmd)
	waitDead(t, pidFile)
}

func TestAPipeLeftOpenDoesntHangWait(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// The grandchild keeps stdout open after the shell exits: without a
	// wait delay, Wait would block until it ended.
	cmd := exec.CommandContext(context.Background(), "sh", "-c", `sleep 30 & echo $! > "$1"`, "sh", pidFile)
	var out bytes.Buffer
	cmd.Stdout = &out
	Group(cmd, 300*time.Millisecond)
	start := time.Now()
	_ = cmd.Run()
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("Wait took %s; the wait delay must bound it", took)
	}
	waitFile(t, pidFile)
	KillGroup(cmd)
	waitDead(t, pidFile)
}

func TestKillGroupBeforeStartIsHarmless(t *testing.T) {
	KillGroup(exec.Command("true"))
}

func TestGroupNeedsACommandWithAContext(t *testing.T) {
	// Group's kill runs through cmd.Cancel, which exec allows only on a
	// command made with CommandContext, so a plain one fails to start
	// rather than run without its group's kill.
	cmd := exec.Command("true")
	Group(cmd, time.Second)
	if err := cmd.Run(); err == nil {
		t.Fatal("a command without a context started")
	}
}

func TestCleanEnvResolvesRelativeCAPaths(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	sep := string(filepath.ListSeparator)
	t.Setenv("NODE_EXTRA_CA_CERTS", filepath.Join("certs", "corp.pem"))
	t.Setenv("SSL_CERT_DIR", filepath.Join("certs", "a")+sep+"/etc/ssl/certs")
	env := CleanEnv("CURL_CA_BUNDLE="+filepath.Join("certs", "curl.pem"), "SSL_CERT_FILE=", "BARE")
	got := map[string]string{}
	hasBare := false
	for _, kv := range env {
		if kv == "BARE" {
			hasBare = true
			continue
		}
		if k, v, ok := strings.Cut(kv, "="); ok {
			got[k] = v
		}
	}
	if !hasBare || got["SSL_CERT_FILE"] != "" {
		t.Errorf("hasBare = %v, SSL_CERT_FILE = %q", hasBare, got["SSL_CERT_FILE"])
	}
	wantCert := filepath.Join(wd, "certs", "corp.pem")
	if got["NODE_EXTRA_CA_CERTS"] != wantCert {
		t.Errorf("NODE_EXTRA_CA_CERTS = %q, want %q", got["NODE_EXTRA_CA_CERTS"], wantCert)
	}
	wantDir := filepath.Join(wd, "certs", "a") + sep + "/etc/ssl/certs"
	if got["SSL_CERT_DIR"] != wantDir {
		t.Errorf("SSL_CERT_DIR = %q, want %q", got["SSL_CERT_DIR"], wantDir)
	}
	wantCurl := filepath.Join(wd, "certs", "curl.pem")
	if got["CURL_CA_BUNDLE"] != wantCurl {
		t.Errorf("CURL_CA_BUNDLE = %q, want %q", got["CURL_CA_BUNDLE"], wantCurl)
	}
}
