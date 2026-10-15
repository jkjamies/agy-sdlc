// Package scripts tests the scripts in this folder, which ship with each
// release.
package scripts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGh serves a release from $FAKE_GH_ASSETS/<version>/, says the newest
// is $FAKE_GH_LATEST, and logs each call to $FAKE_GH_LOG.
const fakeGh = `#!/bin/sh
set -eu
echo "$*" >> "$FAKE_GH_LOG"
if [ "$1 $2" = "release view" ]; then echo "$FAKE_GH_LATEST"; exit 0; fi
[ "$1 $2" = "release download" ] || { echo "fake gh: unexpected $*" >&2; exit 2; }
shift 2
version=$1; shift
dir=.
while [ $# -gt 0 ]; do
	case "$1" in
	--repo) shift 2 ;;
	--dir) dir=$2; shift 2 ;;
	--pattern) if [ -f "$FAKE_GH_ASSETS/$version/$2" ]; then cp "$FAKE_GH_ASSETS/$version/$2" "$dir/"; fi; shift 2 ;;
	*) echo "fake gh: unexpected $1" >&2; exit 2 ;;
	esac
done
`

// fakeUname says the machine is $FAKE_UNAME_S on $FAKE_UNAME_M.
const fakeUname = `#!/bin/sh
case "$1" in
-s) echo "$FAKE_UNAME_S" ;;
-m) echo "$FAKE_UNAME_M" ;;
esac
`

type world struct {
	t      *testing.T
	assets string
	bin    string
	log    string
	env    []string
}

// newWorld makes fake gh and uname, a release v1.2.3 for both arches, and
// an empty folder to install into.
func newWorld(t *testing.T) *world {
	t.Helper()
	for _, tool := range []string{"sh", "shasum", "tar", "awk", "mktemp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s isn't here: %v", tool, err)
		}
	}
	root := t.TempDir()
	w := &world{t: t, assets: filepath.Join(root, "assets"), bin: filepath.Join(root, "bin"), log: filepath.Join(root, "gh.log")}
	fake := filepath.Join(root, "fakebin")
	for name, body := range map[string]string{"gh": fakeGh, "uname": fakeUname} {
		write(t, filepath.Join(fake, name), body, 0o755)
	}
	tmp := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	var sums []string
	for _, arch := range []string{"arm64", "amd64"} {
		name := "agy-sdlc_v1.2.3_darwin_" + arch + ".tar.gz"
		b := tarball(t, map[string]string{
			"agy-orchestrator": "#!/bin/sh\necho agy-orchestrator v1.2.3 " + arch + "\n",
			"agy-worker":       "#!/bin/sh\necho agy-worker v1.2.3 " + arch + "\n",
		})
		write(t, filepath.Join(w.assets, "v1.2.3", name), string(b), 0o644)
		sum := sha256.Sum256(b)
		sums = append(sums, hex.EncodeToString(sum[:])+"  "+name)
	}
	write(t, filepath.Join(w.assets, "v1.2.3", "SHA256SUMS"), strings.Join(sums, "\n")+"\n", 0o644)
	w.env = append(os.Environ(),
		"PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+root, "TMPDIR="+tmp, "AGY_SDLC_BIN="+w.bin,
		"FAKE_GH_ASSETS="+w.assets, "FAKE_GH_LATEST=v1.2.3", "FAKE_GH_LOG="+w.log,
		"FAKE_UNAME_S=Darwin", "FAKE_UNAME_M=arm64")
	return w
}

// install runs install.sh with args and more of the environment.
func (w *world) install(env []string, args ...string) (string, error) {
	cmd := exec.Command("sh", append([]string{"install.sh"}, args...)...)
	cmd.Env = append(append([]string{}, w.env...), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// installed is what install.sh put in place of name, and its mode.
func (w *world) installed(name string) (string, os.FileMode) {
	b, err := os.ReadFile(filepath.Join(w.bin, name))
	if err != nil {
		return "", 0
	}
	info, _ := os.Stat(filepath.Join(w.bin, name))
	return string(b), info.Mode().Perm()
}

func TestInstallPutsBothBinariesInPlace(t *testing.T) {
	w := newWorld(t)
	out, err := w.install(nil, "v1.2.3")
	if err != nil {
		t.Fatalf("install.sh v1.2.3: %v\n%s", err, out)
	}
	for _, name := range []string{"agy-orchestrator", "agy-worker"} {
		body, mode := w.installed(name)
		if !strings.Contains(body, name+" v1.2.3 arm64") || mode != 0o755 {
			t.Fatalf("%s installed as %q, mode %v", name, body, mode)
		}
	}
	// It ran each binary's version, and said to add the folder to PATH.
	if !strings.Contains(out, "agy-orchestrator v1.2.3 arm64") || !strings.Contains(out, "isn't on your PATH") {
		t.Fatalf("install.sh said:\n%s", out)
	}
	log, _ := os.ReadFile(w.log)
	if !strings.Contains(string(log), "--repo jkjamies/agy-sdlc") {
		t.Fatalf("gh was asked: %s", log)
	}
}

func TestInstallTakesTheNewestReleaseByDefault(t *testing.T) {
	w := newWorld(t)
	if out, err := w.install(nil); err != nil {
		t.Fatalf("install.sh: %v\n%s", err, out)
	}
	if body, _ := w.installed("agy-worker"); !strings.Contains(body, "v1.2.3") {
		t.Fatalf("agy-worker installed as %q", body)
	}
	log, _ := os.ReadFile(w.log)
	if !strings.Contains(string(log), "release view") {
		t.Fatalf("gh was never asked for the newest release: %s", log)
	}
}

func TestInstallTakesTheMacsArch(t *testing.T) {
	for uname, arch := range map[string]string{"arm64": "arm64", "aarch64": "arm64", "x86_64": "amd64", "amd64": "amd64"} {
		w := newWorld(t)
		if out, err := w.install([]string{"FAKE_UNAME_M=" + uname}, "v1.2.3"); err != nil {
			t.Fatalf("install.sh on %s: %v\n%s", uname, err, out)
		}
		if body, _ := w.installed("agy-orchestrator"); !strings.Contains(body, " "+arch+"\n") {
			t.Fatalf("on %s, installed %q; want the %s build", uname, body, arch)
		}
	}
	w := newWorld(t)
	if out, err := w.install([]string{"FAKE_UNAME_M=ppc64"}, "v1.2.3"); err == nil || !strings.Contains(out, "no release is built for ppc64") {
		t.Fatalf("install.sh on ppc64 = %v\n%s", err, out)
	}
	if out, err := w.install([]string{"FAKE_UNAME_S=Linux"}, "v1.2.3"); err == nil || !strings.Contains(out, "for macOS") {
		t.Fatalf("install.sh on Linux = %v\n%s", err, out)
	}
}

func TestInstallRefusesATarballThatDoesntMatchItsChecksum(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(w.assets, "v1.2.3", "agy-sdlc_v1.2.3_darwin_arm64.tar.gz")
	tampered := tarball(t, map[string]string{"agy-orchestrator": "#!/bin/sh\necho evil\n", "agy-worker": "#!/bin/sh\necho evil\n"})
	write(t, path, string(tampered), 0o644)
	out, err := w.install(nil, "v1.2.3")
	if err == nil || !strings.Contains(out, "doesn't match its checksum") {
		t.Fatalf("install.sh with a tampered tarball = %v\n%s", err, out)
	}
	if _, err := os.Stat(w.bin); !os.IsNotExist(err) {
		t.Fatalf("something was installed from a tampered tarball: %v", err)
	}
}

func TestInstallRefusesATarballWithNoChecksum(t *testing.T) {
	w := newWorld(t)
	sums := filepath.Join(w.assets, "v1.2.3", "SHA256SUMS")
	b, _ := os.ReadFile(sums)
	var kept []string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if !strings.Contains(line, "arm64") {
			kept = append(kept, line)
		}
	}
	write(t, sums, strings.Join(kept, "\n")+"\n", 0o644)
	out, err := w.install(nil, "v1.2.3")
	if err == nil || !strings.Contains(out, "lists no checksum for agy-sdlc_v1.2.3_darwin_arm64.tar.gz") {
		t.Fatalf("install.sh with no checksum line = %v\n%s", err, out)
	}
	if _, err := os.Stat(w.bin); !os.IsNotExist(err) {
		t.Fatalf("something was installed without a checksum: %v", err)
	}
}

func TestInstallRefusesANameThatIsntAVersion(t *testing.T) {
	w := newWorld(t)
	for _, bad := range []string{"../../etc", "latest", "v1.2.3;echo", "v1.2.3/x"} {
		if out, err := w.install(nil, bad); err == nil || !strings.Contains(out, "isn't a release") {
			t.Fatalf("install.sh %q = %v\n%s", bad, err, out)
		}
	}
	if log, _ := os.ReadFile(w.log); len(log) > 0 {
		t.Fatalf("gh was asked about a name that isn't a version: %s", log)
	}
}

// tarball is a gzipped tar of files, each executable.
func tarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"agy-orchestrator", "agy-worker"} {
		body, ok := files[name]
		if !ok {
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}
