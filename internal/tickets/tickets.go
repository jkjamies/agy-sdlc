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
	Repo    string    `json:"repo"` // the repo config the work belongs to
	Labels  []string  `json:"labels"`
	Updated time.Time `json:"updated"`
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
	// Comment posts a note on the ticket.
	Comment(ctx context.Context, key, text string) error
	// Comments lists the ticket's comments made at or after since, oldest
	// first, marking the owner's.
	Comments(ctx context.Context, key string, since time.Time) ([]Remark, error)
	// Link records a pull request on the ticket.
	Link(ctx context.Context, key, title, url string) error
}

// Remark is one comment on a ticket. Its body is untrusted.
type Remark struct {
	ByOwner bool
	Body    string
	Created time.Time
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
