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
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Ticket is a qualifying ticket, as its source describes it.
type Ticket struct {
	Source  string    `json:"source"` // "github" or "jira"
	Key     string    `json:"key"`    // "owner/repo#12" or "KW-12"
	URL     string    `json:"url"`
	Title   string    `json:"title"`
	Body    string    `json:"body"`
	Repo    string    `json:"repo"` // the repo config the work belongs to; empty when the ticket names none
	Labels  []string  `json:"labels"`
	Updated time.Time `json:"updated"`
	// Unrouted, when Repo is empty, says why the ticket names no single repo
	// of its project and how to name one, written from the config alone.
	Unrouted string `json:"unrouted,omitempty"`
}

// Source is one ticket system.
type Source interface {
	// Name identifies the source in task records, such as "github:kodalitywasm".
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
}

// Remark is one comment on a ticket. Its body is untrusted.
type Remark struct {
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
