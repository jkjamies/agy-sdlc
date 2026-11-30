//go:build darwin

package seatbelt

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// This test runs only on a Mac, where it holds the profile to what Seatbelt
// really does: the gate run there proves it, which a Linux CI can't.
func TestTheProfileDeniesWhatItNamesOnAMac(t *testing.T) {
	if !Available() {
		t.Skip("no sandbox-exec on this Mac")
	}
	home := t.TempDir()
	write := func(p, body string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	login := write(filepath.Join(t.TempDir(), "elsewhere", "github-user.json"), "login")
	denied := []string{
		write(filepath.Join(home, ".ssh", "id_ed25519"), "key"),
		write(filepath.Join(home, ".agy-sdlc", "secrets", "github-user.json"), "login"),
		write(filepath.Join(home, ".config", "gh", "hosts.yml"), "token"),
		write(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), "{}"),
		write(filepath.Join(home, "Library", "Keychains", "login.keychain-db"), "db"),
		login,
	}
	notes := write(filepath.Join(home, "notes.txt"), "fine")
	work := t.TempDir()
	profile, err := Profile(Denied(home, login))
	if err != nil {
		t.Fatal(err)
	}
	run := func(script string) (string, error) {
		t.Helper()
		argv, err := Command(profile, []string{"/bin/sh", "-c", script})
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
		return string(out), err
	}
	for _, p := range denied {
		if out, err := run("cat '" + p + "'"); err == nil {
			t.Errorf("read %s under the sandbox: %q", p, out)
		}
	}
	if out, err := run("echo planted > '" + filepath.Join(home, ".ssh", "authorized_keys") + "'"); err == nil {
		t.Errorf("wrote into ~/.ssh under the sandbox: %q", out)
	}
	key := denied[0]
	// A hard link or a clone made from inside would be another name for
	// the key, outside what the profile names.
	if out, err := run("ln '" + key + "' '" + filepath.Join(work, "linked") + "'"); err == nil {
		t.Errorf("linked the key out of ~/.ssh under the sandbox: %q", out)
	}
	if out, err := run("cp -c '" + key + "' '" + filepath.Join(work, "cloned") + "'"); err == nil {
		t.Errorf("cloned the key out of ~/.ssh under the sandbox: %q", out)
	}
	// The same file by the data volume's name, through APFS's firmlinks.
	realKey, err := filepath.EvalSymlinks(key)
	if err != nil {
		t.Fatal(err)
	}
	if onData := "/System/Volumes/Data" + realKey; fileExists(onData) {
		if out, err := run("cat '" + onData + "'"); err == nil {
			t.Errorf("read %s under the sandbox: %q", onData, out)
		}
	} else {
		t.Logf("no data volume spelling of %s to try", realKey)
	}
	if out, err := run("cat '" + notes + "'"); err != nil || out != "fine" {
		t.Errorf("reading the rest of home = %q, %v; it must stay readable", out, err)
	}
	built := filepath.Join(work, "out.txt")
	if out, err := run("echo built > '" + built + "' && cat '" + built + "'"); err != nil || strings.TrimSpace(out) != "built" {
		t.Errorf("writing in the checkout = %q, %v; it must stay writable", out, err)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
