// Package notify tells the owner something on their Mac, as a macOS
// notification. The agent acts on GitHub in the owner's name, and GitHub
// doesn't tell people about their own actions, so this is how the owner
// hears that a pull request is ready or needs them.
package notify

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode"

	"github.com/jkjamies/agy-sdlc/internal/proc"
)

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

// timeout bounds one notification, so a stuck osascript holds nothing up.
const timeout = 10 * time.Second

// Mac shows notifications through osascript.
type Mac struct {
	// Run runs argv; nil runs it for real. Tests replace it.
	Run func(ctx context.Context, argv []string) error
}

// Notify shows subtitle and message under Title. Either may hold a ticket's
// or the agent's text, so each is cut short and loses its control
// characters first.
func (m Mac) Notify(ctx context.Context, subtitle, message string) error {
	argv := append([]string{"osascript"}, script...)
	argv = append(argv, Title, clean(subtitle, maxSubtitle), clean(message, maxMessage))
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	run := m.Run
	if run == nil {
		run = runCmd
	}
	if err := run(ctx, argv); err != nil {
		return fmt.Errorf("show a notification: %w", err)
	}
	return nil
}

func runCmd(ctx context.Context, argv []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = proc.CleanEnv()
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) > 0 {
		// osascript names what went wrong, such as a script error.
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
