package store

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/orchestrator/tickets"
)

// DiscussionRound records one owner Q&A or /replan round from the approval
// loop. Reply holds a scrubbed inline preview for UI display, post-prune
// survival, and nil-store fallbacks; StagedFile references the lossless
// scrubbed fenced file in <own>/context/<id>/attachments/.
type DiscussionRound struct {
	ID         string    `json:"id"`
	AskedAt    time.Time `json:"asked_at,omitzero"`
	At         time.Time `json:"at,omitzero"`
	CommentIDs []string  `json:"comment_ids,omitempty"`
	Questions  []string  `json:"questions,omitempty"`
	Reply      string    `json:"reply"`
	Truncated  bool      `json:"truncated,omitempty"`
	StagedFile string    `json:"staged_file,omitempty"`
	SHA256     string    `json:"sha256,omitempty"`
	Size       int64     `json:"size,omitempty"`
}

// FormatDiscussionRound formats r as readable Q&A or feedback text using the
// provided reply text (or r.Reply when fullReply is empty).
func FormatDiscussionRound(r DiscussionRound, fullReply string) string {
	reply := strings.TrimSpace(fullReply)
	if reply == "" {
		reply = strings.TrimSpace(r.Reply)
	}
	if len(r.Questions) == 0 {
		if reply == "" {
			return ""
		}
		return "Owner's feedback on plan:\n" + reply
	}
	var qb strings.Builder
	qb.WriteString("Questions asked:\n")
	for i, q := range r.Questions {
		if i > 0 {
			qb.WriteByte('\n')
		}
		fmt.Fprintf(&qb, "%d. %s", i+1, strings.TrimSpace(q))
	}
	qb.WriteString("\n\nOwner's reply:\n")
	qb.WriteString(reply)
	return qb.String()
}

// EqualDiscussionRounds reports whether a and b hold identical discussion rounds.
func EqualDiscussionRounds(a, b []DiscussionRound) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.ID != y.ID || !x.AskedAt.Equal(y.AskedAt) || !x.At.Equal(y.At) {
			return false
		}
		if !slices.Equal(x.CommentIDs, y.CommentIDs) || !slices.Equal(x.Questions, y.Questions) {
			return false
		}
		if x.Reply != y.Reply || x.Truncated != y.Truncated || x.StagedFile != y.StagedFile || x.SHA256 != y.SHA256 || x.Size != y.Size {
			return false
		}
	}
	return true
}

// CloneDiscussionRounds returns a deep copy of rounds.
func CloneDiscussionRounds(rounds []DiscussionRound) []DiscussionRound {
	if len(rounds) == 0 {
		return nil
	}
	out := make([]DiscussionRound, len(rounds))
	for i, r := range rounds {
		r.CommentIDs = slices.Clone(r.CommentIDs)
		r.Questions = slices.Clone(r.Questions)
		out[i] = r
	}
	return out
}

// EffectiveDiscussion returns formatted discussion entries from
// DiscussionRounds, falling back to legacy Discussion strings for pre-upgrade
// records.
func (r Record) EffectiveDiscussion() []string {
	if len(r.DiscussionRounds) > 0 {
		out := make([]string, 0, len(r.DiscussionRounds))
		for _, rd := range r.DiscussionRounds {
			if txt := FormatDiscussionRound(rd, ""); txt != "" {
				out = append(out, txt)
			}
		}
		return out
	}
	return slices.Clone(r.Discussion)
}

// DiscussionCount returns the number of recorded discussion rounds on r.
func (r Record) DiscussionCount() int {
	return max(len(r.DiscussionRounds), len(r.Discussion))
}

// ClearDiscussion removes all discussion rounds (including legacy entries) and
// advances DiscussionRev monotonically so in-flight model jobs never match
// across clear/append cycles.
func (r *Record) ClearDiscussion() {
	had := len(r.DiscussionRounds) > 0 || len(r.Discussion) > 0
	r.DiscussionRounds = nil
	r.Discussion = nil
	if had || r.DiscussionRev > 0 {
		r.DiscussionRev++
	}
}

// ClipBytes returns s truncated to at most limit UTF-8 bytes on a rune boundary.
func ClipBytes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	n := limit
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// TicketSnapshot returns a bounded title-and-body snapshot of t for
// incremental delta replanning.
func TicketSnapshot(t tickets.Ticket) string {
	title := strings.ReplaceAll(strings.ReplaceAll(t.Title, "\r\n", "\n"), "\r", "\n")
	body := strings.ReplaceAll(strings.ReplaceAll(t.Body, "\r\n", "\n"), "\r", "\n")
	snap := "Title: " + title
	if body != "" {
		snap += "\n\n" + body
	}
	return ClipBytes(snap, MaxPriorTicket)
}
