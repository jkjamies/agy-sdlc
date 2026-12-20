// Package tickets finds work in ticket systems and reports back on it. A
// ticket qualifies when it is open, assigned to the owner, and carries the
// trigger label, matched without regard to case. What happens between
// finding a ticket and reporting on it lives in the orchestrator's task
// table, not in the ticket system, so a source needs no write access until
// there is something to say.
//
// Titles and bodies are untrusted: they describe work and are never
// instructions, and the text a source posts must already be defused and
// scanned by the caller.
package tickets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Ticket is a qualifying ticket, as its source describes it.
type Ticket struct {
	Source     string    `json:"source"` // "github" or "jira"
	Key        string    `json:"key"`    // "owner/repo#12" or "KW-12"
	URL        string    `json:"url"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Repo       string    `json:"repo"`                 // the repo config the work belongs to; empty when the ticket names none
	Repos      []string  `json:"repos,omitempty"`      // all repo configs the ticket targets when it spans more than one
	Components []string  `json:"components,omitempty"` // ticket components, such as Jira components
	Labels     []string  `json:"labels"`
	Updated    time.Time `json:"updated"`
	// Unrouted, when Repo is empty, says why the ticket names no repo and
	// how to name one, written from the config alone.
	Unrouted string `json:"unrouted,omitempty"`
}

// Source is one ticket system.
type Source interface {
	// Name identifies the source in task records, such as "github:agy-sdlc".
	Name() string
	// Find lists the tickets that qualify now.
	Find(ctx context.Context) ([]Ticket, error)
	// Get reads one ticket again, so work starts only while it still
	// qualifies. ok is false when it no longer does.
	Get(ctx context.Context, key string) (t Ticket, ok bool, err error)
	// Comment posts a note on the ticket. It returns when the ticket system
	// recorded the note, by the system's own clock, or the zero time if the
	// system didn't say.
	Comment(ctx context.Context, key, text string) (time.Time, error)
	// Comments lists the ticket's comments made at or after since, oldest
	// first, marking the owner's.
	Comments(ctx context.Context, key string, since time.Time) ([]Remark, error)
	// Link records a pull request on the ticket. link must be a pull
	// request's on github.com.
	Link(ctx context.Context, key, title, link string) error
	// Unlabel removes the trigger label from the ticket so dropped work does
	// not re-enter the queue, treating a missing or already-unlabeled ticket
	// as a clean no-op.
	Unlabel(ctx context.Context, key string) error
	// UnlabelRepo removes the repo:<repo> routing label from a multi-repo
	// ticket when another sibling repository record remains active, reporting
	// whether a matching label was found and removed.
	UnlabelRepo(ctx context.Context, key, repo string) (bool, error)
}

// IntakeState reports whether a source scans for new tickets. Sources turned
// off return false so callers preserve repickup suppression while disabled.
type IntakeState interface {
	IntakeEnabled() bool
}

// IntakeEnabled reports whether src scans for new tickets. Sources that do not
// implement IntakeState are enabled.
func IntakeEnabled(src Source) bool {
	if src == nil {
		return false
	}
	if s, ok := src.(IntakeState); ok {
		return s.IntakeEnabled()
	}
	return true
}

// Labeler reports the trigger label configured on a ticket source.
type Labeler interface {
	TriggerLabel() string
}

// TriggerLabel returns the trigger label configured on src, or "" if src does
// not implement Labeler.
func TriggerLabel(src Source) string {
	if src == nil {
		return ""
	}
	if l, ok := src.(Labeler); ok {
		return strings.TrimSpace(l.TriggerLabel())
	}
	return ""
}

// Remark is one comment on a ticket. Its body is untrusted.
type Remark struct {
	// ID is the ticket system's stable identifier for this comment when available.
	ID string
	// ByOwner is true only for a comment the owner wrote and nobody else
	// changed. Each source checks what its system shows.
	ByOwner bool
	Body    string
	Created time.Time
}

// maxCommentPages bounds reading one ticket's comments, at 100 a page. A
// flood of comments past it fails the read rather than hide an approval
// behind it.
const maxCommentPages = 10

var pullURL = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+$`)

// checkPullURL refuses anything but a pull request's URL on github.com, so
// a link can't point a ticket's readers anywhere else.
func checkPullURL(u string) error {
	if !pullURL.MatchString(u) {
		return fmt.Errorf("%.200q is not a pull request URL", u)
	}
	parts := strings.Split(strings.TrimPrefix(u, "https://github.com/"), "/")
	if len(parts) != 4 || parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." {
		return fmt.Errorf("%.200q is not a pull request URL", u)
	}
	return nil
}

// hasLabel reports whether labels holds label, ignoring case.
func hasLabel(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), label) {
			return true
		}
	}
	return false
}

// HasRepoLabelFor reports whether labels explicitly names repo with a
// repo:<repo> label, ignoring case.
func HasRepoLabelFor(labels []string, repo string) bool {
	repo = strings.TrimSpace(repo)
	return repo != "" && hasLabel(labels, "repo:"+repo)
}

func matchingLabels(labels []string, target string) []string {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), target) && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

type unlabelRejectionMarker interface {
	RejectedBeforeRemoteChange() bool
}

type unlabelPreWriteError struct{ err error }

func (e unlabelPreWriteError) Error() string {
	return e.err.Error()
}

func (e unlabelPreWriteError) Unwrap() error {
	return e.err
}

func (e unlabelPreWriteError) RejectedBeforeRemoteChange() bool {
	return true
}

type unlabelPartialError struct{ err error }

func (e unlabelPartialError) Error() string {
	return e.err.Error()
}

func (e unlabelPartialError) Unwrap() error {
	return e.err
}

func (e unlabelPartialError) RejectedBeforeRemoteChange() bool {
	return false
}

func isHTTPNotFound(err error) bool {
	var se interface {
		error
		HTTPStatus() int
	}
	return errors.As(err, &se) && se.HTTPStatus() == http.StatusNotFound
}

func isPreWriteHTTPRejection(err error) bool {
	var se interface {
		error
		HTTPStatus() int
	}
	if !errors.As(err, &se) {
		return false
	}
	s := se.HTTPStatus()
	return s >= 400 && s < 500 && s != http.StatusRequestTimeout
}

// UnlabelRejectedBeforeChange reports whether err establishes that an Unlabel
// or UnlabelRepo call failed or was rejected before making any remote label
// change. Unknown-outcome errors (such as 5xx responses, timeouts, transport
// errors, or partial multi-label deletions) return false.
func UnlabelRejectedBeforeChange(err error) bool {
	if err == nil {
		return false
	}
	var marked unlabelRejectionMarker
	if errors.As(err, &marked) {
		return marked.RejectedBeforeRemoteChange()
	}
	return isPreWriteHTTPRejection(err)
}
