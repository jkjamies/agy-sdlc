package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const profile = `mode: set
github.com/jkjamies/agy-sdlc/internal/a/a.go:1.1,2.2 3 1
github.com/jkjamies/agy-sdlc/internal/a/a.go:3.1,4.2 1 0
github.com/jkjamies/agy-sdlc/internal/b/b.go:1.1,2.2 2 0
github.com/jkjamies/agy-sdlc/internal/b/b.go:1.1,2.2 2 1
github.com/jkjamies/agy-sdlc/cmd/c/main.go:1.1,2.2 4 0
`

func write(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCoverageIsSummedByPackage(t *testing.T) {
	pkgs, err := read(strings.NewReader(profile))
	if err != nil {
		t.Fatal(err)
	}
	// a: 3 of 4; b's one block, reported twice, covered once; c: none.
	if pkgs["internal/a"] != (counts{4, 3}) || pkgs["internal/b"] != (counts{2, 2}) || pkgs["cmd/c"] != (counts{4, 0}) {
		t.Fatalf("read() = %+v", pkgs)
	}
	if got := total(pkgs); got != 50 {
		t.Fatalf("total = %v, want 50", got)
	}
	for _, bad := range []string{"", "no mode\n", "mode: set\nnot a line\n", "mode: set\na.go:1.1,2.2 x 1\n", "mode: set\n"} {
		if _, err := read(strings.NewReader(bad)); err == nil {
			t.Errorf("read(%q) took it", bad)
		}
	}
}

func TestAFloorHoldsAndOnlyRises(t *testing.T) {
	p := write(t, "cover.out", profile)
	var out strings.Builder
	ok := write(t, "coverage.json", `{"linux": {"total": 50, "packages": {"internal/a": 75, "internal/b": 100, "cmd/c": 0}}}`)
	if err := run(p, ok, "linux", false, &out); err != nil {
		t.Fatalf("at its floors = %v\n%s", err, out.String())
	}
	for name, floors := range map[string]string{
		"a package under its floor": `{"linux": {"total": 50, "packages": {"internal/a": 75.1, "internal/b": 100, "cmd/c": 0}}}`,
		"a package with no floor":   `{"linux": {"total": 50, "packages": {"internal/a": 75, "internal/b": 100}}}`,
		"the total under its floor": `{"linux": {"total": 50.1, "packages": {"internal/a": 75, "internal/b": 100, "cmd/c": 0}}}`,
		"no floors for the system":  `{"darwin": {"total": 50, "packages": {"internal/a": 75, "internal/b": 100, "cmd/c": 0}}}`,
	} {
		if err := run(p, write(t, "coverage.json", floors), "linux", false, &out); err == nil {
			t.Errorf("%s passed", name)
		}
	}
	// -update raises a floor, never lowers one, gives a new package its
	// own and drops one gone.
	fp := write(t, "coverage.json", `{"linux": {"total": 60, "packages": {"internal/a": 70, "internal/b": 100, "gone": 90}}, "darwin": {"total": 99, "packages": {"x": 99}}}`)
	if err := run(p, fp, "linux", true, &out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(fp)
	for _, want := range []string{`"total": 60`, `"internal/a": 75`, `"internal/b": 100`, `"cmd/c": 0`, `"x": 99`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("after -update, the floors = %s; want %s", b, want)
		}
	}
	if strings.Contains(string(b), "gone") {
		t.Errorf("a package gone kept its floor: %s", b)
	}
	if err := run(filepath.Join(t.TempDir(), "missing"), fp, "linux", false, &out); err == nil || !strings.Contains(err.Error(), "go test -coverprofile") {
		t.Errorf("a missing profile = %v", err)
	}
}

func TestTheFirstFloorsAreWrittenAndABadFileIsSaid(t *testing.T) {
	p := write(t, "cover.out", profile)
	fp := filepath.Join(t.TempDir(), "coverage.json")
	var out strings.Builder
	if err := run(p, fp, "darwin", true, &out); err != nil {
		t.Fatal(err)
	}
	if err := run(p, fp, "darwin", false, &out); err != nil {
		t.Errorf("at the floors just written = %v", err)
	}
	if err := run(p, write(t, "coverage.json", "{"), "darwin", false, &out); err == nil {
		t.Error("a floors file that isn't JSON passed")
	}
	if err := run(p, filepath.Join(t.TempDir(), "missing.json"), "darwin", false, &out); err == nil {
		t.Error("no floors file passed")
	}
	if err := run(write(t, "cover.out", "nonsense"), fp, "darwin", false, &out); err == nil {
		t.Error("a profile that isn't one passed")
	}
	if got := (counts{}).percent(); got != 100 {
		t.Errorf("empty counts percent = %v, want 100", got)
	}
}
