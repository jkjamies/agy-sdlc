// Package launchd describes a launchd agent of the user's, the way macOS
// keeps a program running while they are logged in: the property list that
// says what to run, and the launchctl commands that load and unload it.
//
// It only writes and names things; the caller runs the commands, so the
// package is the same on every system and tested on any.
package launchd

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Job is a program launchd runs for the user: at login, and again after it
// fails, though not after it stops cleanly.
type Job struct {
	Label   string            // such as agy-sdlc.orchestrator
	Program []string          // the program's absolute path, then its arguments
	Env     map[string]string // its whole environment beyond launchd's own
	Dir     string            // its working directory, absolute
	Log     string            // where its output goes, absolute
}

// Throttle is launchd's ThrottleInterval: the least time between two
// starts of the job. So a job that fails at once, on a broken config say,
// fails once a minute rather than in a loop, while one that fails after
// running longer than that starts again at once.
const Throttle = 60

// Plist is the job's property list, for ~/Library/LaunchAgents. The job
// keeps launchd's own umask, as a terminal's would be, since the repos'
// checks run under it too and may expect it; what must be private is made
// so by its own mode.
func (j Job) Plist() ([]byte, error) {
	if err := j.check(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString(xml.Header)
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	key := func(k string) { b.WriteString("\t<key>" + k + "</key>\n") }
	str := func(indent, s string) {
		b.WriteString(indent + "<string>")
		_ = xml.EscapeText(&b, []byte(s))
		b.WriteString("</string>\n")
	}
	key("Label")
	str("\t", j.Label)
	key("ProgramArguments")
	b.WriteString("\t<array>\n")
	for _, a := range j.Program {
		str("\t\t", a)
	}
	b.WriteString("\t</array>\n")
	if len(j.Env) > 0 {
		key("EnvironmentVariables")
		b.WriteString("\t<dict>\n")
		names := make([]string, 0, len(j.Env))
		for k := range j.Env {
			names = append(names, k)
		}
		slices.Sort(names)
		for _, k := range names {
			b.WriteString("\t\t<key>")
			_ = xml.EscapeText(&b, []byte(k))
			b.WriteString("</key>\n")
			str("\t\t", j.Env[k])
		}
		b.WriteString("\t</dict>\n")
	}
	key("WorkingDirectory")
	str("\t", j.Dir)
	key("StandardOutPath")
	str("\t", j.Log)
	key("StandardErrorPath")
	str("\t", j.Log)
	key("RunAtLoad")
	b.WriteString("\t<true/>\n")
	key("KeepAlive")
	b.WriteString("\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	key("ThrottleInterval")
	b.WriteString("\t<integer>" + strconv.Itoa(Throttle) + "</integer>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes(), nil
}

// check refuses a job launchd would run other than as written: no label, a
// relative path, or text a property list can't hold.
func (j Job) check() error {
	if !labelPattern(j.Label) {
		return fmt.Errorf("the label %q must be letters, digits, dots and dashes", j.Label)
	}
	if len(j.Program) == 0 || !filepath.IsAbs(j.Program[0]) {
		return errors.New("a job's program must be an absolute path")
	}
	for _, p := range []string{j.Dir, j.Log} {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("%q must be an absolute path", p)
		}
	}
	all := append(append([]string{j.Dir, j.Log}, j.Program...), envText(j.Env)...)
	for _, s := range all {
		for _, r := range s {
			// XML 1.0 can't hold most control characters, and a line
			// break in a path or an argument is a mistake, not meant.
			if unicode.IsControl(r) || r == unicode.ReplacementChar {
				return fmt.Errorf("%q can't be written into a property list", s)
			}
		}
	}
	return nil
}

func envText(env map[string]string) []string {
	var out []string
	for k, v := range env {
		out = append(out, k, v)
	}
	return out
}

func labelPattern(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-')
	}) < 0
}

// Program is the program a job's property list runs: the first of its
// ProgramArguments, as Plist writes them.
func Program(plist []byte) (string, error) {
	d := xml.NewDecoder(bytes.NewReader(plist))
	d.Strict = false
	var lastKey string
	inArgs := false
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return "", errors.New("the job's property list names no program")
		} else if err != nil {
			return "", fmt.Errorf("read the job's property list: %w", err)
		}
		if end, ok := tok.(xml.EndElement); ok && end.Name.Local == "array" {
			// An empty ProgramArguments names no program; a string after it
			// is another key's.
			inArgs = false
			continue
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch start.Name.Local {
		case "key":
			var k string
			if err := d.DecodeElement(&k, &start); err != nil {
				return "", err
			}
			lastKey, inArgs = k, false
		case "array":
			inArgs = lastKey == "ProgramArguments"
		case "string":
			var v string
			if err := d.DecodeElement(&v, &start); err != nil {
				return "", err
			}
			if inArgs {
				if v == "" {
					return "", errors.New("the job's property list names an empty program")
				}
				return v, nil
			}
		}
	}
}

// Path is where the job's property list goes, in home.
func Path(home, label string) string {
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist")
}

// Domain is the user's GUI session, where their agents run.
func Domain(uid int) string { return "gui/" + strconv.Itoa(uid) }

// Bootstrap is the launchctl command that loads the job at plist and starts
// it.
func Bootstrap(uid int, plist string) []string {
	return []string{"launchctl", "bootstrap", Domain(uid), plist}
}

// Bootout is the launchctl command that stops the job and unloads it.
func Bootout(uid int, label string) []string {
	return []string{"launchctl", "bootout", Domain(uid) + "/" + label}
}
