// Package notify tells the owner something on their Mac, as a macOS
// notification, and posts a ticket's thread and state changes to a
// Microsoft Teams channel through a Power Automate webhook. The agent acts
// on GitHub in the owner's name, and GitHub doesn't tell people about their
// own actions, so this is how the owner hears that a pull request is ready
// or needs them.
package notify

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/platform/proc"
)

// Notice is one thing to tell the owner. Link is opened when they click
// it, and a later notice in the same Group replaces this one.
type Notice struct {
	Subtitle string
	Message  string
	Link     string
	Group    string
}

// script shows its arguments as a notification. They reach it as data, the
// run handler's argv, so nothing in them is ever read as AppleScript.
var script = []string{
	"-e", "on run argv",
	"-e", "display notification (item 3 of argv) with title (item 1 of argv) subtitle (item 2 of argv)",
	"-e", "end run",
}

// Title is every notification's title, so the owner knows whose it is.
const Title = "agy-sdlc"

// How long a subtitle and a message may be. macOS cuts both shorter on
// screen; these keep a ticket's text from filling the process list.
const (
	maxSubtitle = 80
	maxMessage  = 240
)

// defaultTimeout bounds each notifier's try, so a stuck one holds nothing
// up. terminal-notifier waits for the owner's permission the first time it
// runs; cut short, that notification goes through osascript instead, with
// a timeout of its own.
const defaultTimeout = 10 * time.Second

// notifierPaths are where Homebrew puts terminal-notifier, for when it
// isn't on the PATH, as under launchd.
var notifierPaths = []string{"/opt/homebrew/bin/terminal-notifier", "/usr/local/bin/terminal-notifier"}

var groupPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// Mac shows notifications on this Mac. With terminal-notifier installed, a
// click opens the notice's link. Otherwise they go through osascript,
// which macOS files under Script Editor, so a click only opens that.
type Mac struct {
	// Run runs argv with stdin; nil runs it for real. Tests replace it.
	Run func(ctx context.Context, argv []string, stdin string) error
	// Find returns terminal-notifier's path; nil looks on the PATH and
	// where Homebrew puts it.
	Find func() (string, bool)
	// Timeout bounds each notifier's try; 0 or less for defaultTimeout.
	Timeout time.Duration
}

// Notify shows n under Title. Its subtitle and message may hold a ticket's
// or the agent's text, so each is cut short and loses its control
// characters first.
//
// terminal-notifier gets nothing from a ticket in its options. One of them
// runs a shell command when the notification is clicked, and it is never
// passed. The message goes in through its standard input. The subtitle
// can't begin as an option would. The link must be a plain https URL, or
// is left off, and the group is the notice's own pattern.
func (m Mac) Notify(ctx context.Context, n Notice) error {
	run := m.Run
	if run == nil {
		run = runCmd
	}
	subtitle, message := clean(n.Subtitle, maxSubtitle), clean(n.Message, maxMessage)
	if message == "" {
		message = subtitle
	}
	var lastErr error
	if path, ok := m.find(); ok {
		argv := []string{path, "-title", Title, "-subtitle", asText(subtitle)}
		if groupPattern.MatchString(n.Group) {
			argv = append(argv, "-group", Title+"."+n.Group)
		}
		if link, ok := safeLink(n.Link); ok {
			argv = append(argv, "-open", link)
		}
		if lastErr = m.runFor(ctx, run, argv, message); lastErr == nil {
			return nil
		}
	}
	argv := append([]string{"osascript"}, script...)
	argv = append(argv, Title, subtitle, message)
	if err := m.runFor(ctx, run, argv, ""); err != nil {
		return fmt.Errorf("show a notification: %w", errors.Join(lastErr, err))
	}
	return nil
}

// runFor runs one notifier within its own timeout, so the fallback still
// has its time when the first notifier used all of its own.
func (m Mac) runFor(ctx context.Context, run func(context.Context, []string, string) error, argv []string, stdin string) error {
	timeout := m.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return run(ctx, argv, stdin)
}

func (m Mac) find() (string, bool) {
	if m.Find != nil {
		return m.Find()
	}
	if path, err := exec.LookPath("terminal-notifier"); err == nil {
		return path, true
	}
	for _, path := range notifierPaths {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return path, true
		}
	}
	return "", false
}

// safeLink returns link as a plain https URL, or false: no other scheme,
// no user name or password in it, and a host.
func safeLink(link string) (string, bool) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return "", false
	}
	return u.String(), true
}

// asText keeps a value from reading as anything but text to
// terminal-notifier, which reads its arguments as macOS reads settings: a
// leading hyphen would start an option, and a leading bracket, brace,
// parenthesis, angle bracket or quote a property list. The hyphen becomes a
// non-breaking one, which looks the same, and the others get an invisible
// word joiner in front.
func asText(s string) string {
	switch {
	case strings.HasPrefix(s, "-"):
		return "\u2011" + s[1:]
	case s != "" && strings.ContainsRune("[{(<\"", rune(s[0])):
		return "\u2060" + s
	}
	return s
}

func runCmd(ctx context.Context, argv []string, stdin string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = proc.CleanEnv()
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) > 0 {
		// The notifier names what went wrong, such as a script error or a
		// permission it lacks.
		return errors.New(clean(string(out), maxMessage))
	}
	return err
}

// clean turns s into one line of at most limit runes: runs of whitespace,
// control characters and the bidi controls that make text read in another
// order become single spaces, and a cut ends with an ellipsis.
func clean(s string, limit int) string {
	words := strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
	})
	r := []rune(strings.Join(words, " "))
	if len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return string(r)
}
