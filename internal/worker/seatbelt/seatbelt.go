// Package seatbelt runs a repo's setup and checks inside macOS's own
// sandbox, Seatbelt, through sandbox-exec. They run code the agent wrote, as
// the worker's user, which on a single-user Mac is the owner, so out of it
// they could read the owner's credentials. The profile here allows
// everything but what it denies: any use of the owner's secrets, gh's
// config, ~/.ssh, agy's settings and the keychains' files, and asking the
// login keychain's server for anything.
//
// It keeps a check from reading those itself; it doesn't wall the check in.
// With everything else allowed, the network, other programs, launchd and the
// rest of the home folder stay open, so a check bent on it can still leave a
// program for something outside the sandbox to run, or ask a running app to
// run one, and that program can read them.
//
// The profile denies on top of (allow default): a rule that names a path
// overrides the default, which is how Apple's own profiles are built, a
// default with rules over it.
package seatbelt

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/layout"
)

// Exec is where macOS keeps sandbox-exec.
const Exec = "/usr/bin/sandbox-exec"

// Denied lists what a sandboxed command may neither read nor write: in the
// home directory, ~/.ssh, gh's config, ~/.gemini, where agy keeps its
// settings and permissions, the keychains and the framework's own secrets
// folder; and each of secrets, such as the owner's login wherever it is.
func Denied(home string, secrets ...string) []string {
	paths := []string{
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".config", "gh"),
		filepath.Join(home, ".gemini"),
		filepath.Join(home, "Library", "Keychains"),
		filepath.Join(home, layout.HomeDirName, "secrets"),
	}
	for _, s := range secrets {
		if s != "" {
			paths = append(paths, s)
		}
	}
	return paths
}

// Profile is a Seatbelt profile that allows everything but any use of the
// denied paths, and anything below them: reading, writing, linking or
// cloning them, every file operation there is. Nor may anything ask the
// login keychain's server for anything.
//
// Each path is denied under every name it has: as given; as it resolves on
// disk, since Seatbelt matches what a path resolves to, and a temporary
// folder's /var is /private/var; and on the data volume, where APFS's
// firmlinks put /Users and the rest of what the owner writes, with no link
// for a resolver to follow. A path it can't write into a profile, such as one
// with a control character, is an error rather than a rule left out.
func Profile(denied []string) (string, error) {
	var b strings.Builder
	b.WriteString("(version 1)\n(allow default)\n(deny file*\n")
	seen := map[string]bool{}
	for _, p := range denied {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		resolved, err := resolve(abs)
		if err != nil {
			return "", err
		}
		for _, q := range []string{abs, resolved, onData(resolved), offData(resolved)} {
			if seen[q] {
				continue
			}
			seen[q] = true
			s, err := quote(q)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "    (subpath %s)\n", s)
		}
	}
	// The server that reads the login keychain for a program that asks;
	// denying its files alone would leave it to read them. Other keychain
	// services, such as the data protection keychain's, are left alone.
	b.WriteString(")\n(deny mach-lookup (global-name \"com.apple.SecurityServer\"))\n")
	return b.String(), nil
}

// dataVolume is where APFS keeps what the owner writes, firmlinked into the
// root: /Users is /System/Volumes/Data/Users, and so on.
const dataVolume = "/System/Volumes/Data"

// onData is p as the data volume spells it.
func onData(p string) string {
	if p == dataVolume || strings.HasPrefix(p, dataVolume+"/") {
		return p
	}
	return dataVolume + p
}

// offData is p as the root spells it, when the data volume spells it.
func offData(p string) string {
	if rest, ok := strings.CutPrefix(p, dataVolume+"/"); ok {
		return "/" + rest
	}
	return p
}

// Command is argv run under profile.
func Command(profile string, argv []string) ([]string, error) {
	if len(argv) == 0 {
		return nil, errors.New("empty command")
	}
	// sandbox-exec reads its own options up to the command, and takes
	// no "--" to end them.
	if strings.HasPrefix(argv[0], "-") {
		return nil, fmt.Errorf("the command %q starts with -, which sandbox-exec would read as its own option", argv[0])
	}
	return append([]string{Exec, "-p", profile}, argv...), nil
}

// resolve is abs with its links resolved, as far as it exists: a part that
// doesn't exist yet can't be a link.
func resolve(abs string) (string, error) {
	var rest []string
	for p := abs; ; p = filepath.Dir(p) {
		resolved, err := filepath.EvalSymlinks(p)
		if err == nil {
			return filepath.Join(append([]string{resolved}, rest...)...), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if filepath.Dir(p) == p {
			return abs, nil
		}
		rest = append([]string{filepath.Base(p)}, rest...)
	}
}

// quote writes s as a profile's string.
func quote(s string) (string, error) {
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%q can't be written into a sandbox profile", s)
		}
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`, nil
}

// Available reports whether sandbox-exec is here to run.
func Available() bool {
	info, err := os.Stat(Exec)
	return err == nil && info.Mode().IsRegular()
}
