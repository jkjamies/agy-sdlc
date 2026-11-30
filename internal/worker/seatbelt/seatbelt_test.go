package seatbelt

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheOwnersSecretsAreDenied(t *testing.T) {
	got := Denied("/Users/me", "/Users/me/elsewhere/github-user.json", "")
	for _, want := range []string{
		"/Users/me/.ssh", "/Users/me/.config/gh", "/Users/me/.gemini", "/Users/me/Library/Keychains",
		"/Users/me/.agy-sdlc/secrets", "/Users/me/elsewhere/github-user.json",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("Denied() = %q; it leaves out %s", got, want)
		}
	}
	if slices.Contains(got, "") {
		t.Errorf("Denied() = %q; an empty path denies nothing and mustn't be there", got)
	}
}

func TestTheProfileOnlyDenies(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	profile, err := Profile([]string{filepath.Join(link, "secret"), `/odd/"quoted"\path`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(profile, "(version 1)\n(allow default)\n") {
		t.Fatalf("profile = %q", profile)
	}
	// Nothing is allowed but by default, so no rule's order matters.
	if n := strings.Count(profile, "(allow"); n != 1 {
		t.Fatalf("profile = %q; it has %d allows, and must have only (allow default)", profile, n)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"(deny file*\n", // every file operation, linking and cloning too
		`(subpath "` + filepath.Join(link, "secret") + `")`,                         // as given
		`(subpath "` + filepath.Join(resolved, "secret") + `")`,                     // as it resolves, though it doesn't exist yet
		`(subpath "/System/Volumes/Data` + filepath.Join(resolved, "secret") + `")`, // as the data volume spells it
		`(subpath "/odd/\"quoted\"\\path")`,
		`(deny mach-lookup (global-name "com.apple.SecurityServer"))`,
	} {
		if !strings.Contains(profile, want) {
			t.Errorf("profile = %q; want %s", profile, want)
		}
	}
	if _, err := Profile([]string{"/odd\npath"}); err == nil {
		t.Error("a path with a line break was written into the profile")
	}
	if _, err := Profile([]string{"/odd\x00path"}); err == nil {
		t.Error("a path with a null byte was written into the profile")
	}
}

func TestEachPathIsDeniedOnBothSidesOfTheFirmlinks(t *testing.T) {
	for _, tc := range []struct{ given, other string }{
		{"/Users/me/.ssh", "/System/Volumes/Data/Users/me/.ssh"},
		{"/System/Volumes/Data/Users/me/.ssh", "/Users/me/.ssh"},
	} {
		profile, err := Profile([]string{tc.given})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{tc.given, tc.other} {
			if !strings.Contains(profile, `(subpath "`+want+`")`) {
				t.Errorf("Profile(%s) = %q; want %s denied too", tc.given, profile, want)
			}
		}
		if n := strings.Count(profile, "(subpath"); n != 2 {
			t.Errorf("Profile(%s) = %q; want each name once, %d rules", tc.given, profile, n)
		}
	}
}

func TestACommandRunsUnderTheProfile(t *testing.T) {
	argv, err := Command("(version 1)", []string{"npm", "run", "build"})
	if err != nil || !slices.Equal(argv, []string{Exec, "-p", "(version 1)", "npm", "run", "build"}) {
		t.Fatalf("Command() = %q, %v", argv, err)
	}
	// sandbox-exec has no "--", so a command like an option would be its own.
	if _, err := Command("(version 1)", []string{"-f", "/tmp/other.sb", "sh"}); err == nil {
		t.Error("a command starting with - was handed to sandbox-exec")
	}
	if _, err := Command("(version 1)", nil); err == nil {
		t.Error("an empty command was accepted")
	}
}
