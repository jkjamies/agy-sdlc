package publish

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/jkjamies/agy-sdlc/internal/platform/coderabbit"
	"github.com/jkjamies/agy-sdlc/internal/platform/task"
)

const (
	maxAuthoredSummaryBytes      = 4 << 10
	maxAuthoredTemplateBodyBytes = 12 << 10
)

// AuthorRequest holds the bounded, untrusted inputs handed to an optional
// fast-model PR authoring pass.
type AuthorRequest struct {
	Model        string
	TicketKey    string
	TicketSource string
	TicketTitle  string
	TriageKind   string
	AgentSummary string
	FilesChanged []string
	DiffStat     string
	Template     *PRTemplate
}

// AuthoredPR is the structured output emitted by an optional PR authoring pass
// before defusing and trusted rendering by publish.
type AuthoredPR struct {
	Title        string `json:"title"`
	Summary      string `json:"summary"`
	TemplateBody string `json:"template_body,omitempty"`
}

// AuthorJSONSchema constrains optional fast-model PR authoring output.
const AuthorJSONSchema = `{
  "type": "object",
  "required": ["title", "summary"],
  "properties": {
    "title": { "type": "string" },
    "summary": { "type": "string" },
    "template_body": { "type": "string" }
  }
}
`

// ParseAuthoredPR parses and sanitizes a JSON PR authoring response.
// Credential-bearing raw fields fail immediately so callers can fall back to
// deterministic PR text instead of publishing withheld placeholders.
func ParseAuthoredPR(raw string) (AuthoredPR, error) {
	var a AuthoredPR
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return AuthoredPR{}, fmt.Errorf("parse authored PR: %w", err)
	}
	if err := CheckOutgoing(a.Title, a.Summary, a.TemplateBody); err != nil {
		return AuthoredPR{}, err
	}
	return SanitizeAuthoredPR(a), nil
}

var (
	checkedBoxRE     = regexp.MustCompile(`(?m)^((?:\s*(?:>|[-*+]|\d+[.)]))*\s*(?:[-*+]|\d+[.)])\s+)\[[xX]\]`)
	signOffLineRE    = regexp.MustCompile(`(?im)^(?:\s*(?:>|[-*+]|\d+[.)]))*\s*(?:signed-off-by|reviewed-by|approved-by|acked-by|tested-by)\s*:.*(?:\n|$)`)
	htmlCommentRE    = regexp.MustCompile(`<!--[\s\S]*?-->`)
	closingLineRefRE = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s+#\d+\b`)
)

// SanitizeAuthoredPR force-unchecks all markdown checkboxes, strips fake
// sign-off trailers and HTML comments (and neutralizes unterminated <!--),
// neutralizes auto-closing keywords and @mentions via defuse, scrubs secrets,
// and enforces strict size bounds.
func SanitizeAuthoredPR(a AuthoredPR) AuthoredPR {
	rawTitle := scrub(oneLine(a.Title))
	if len(rawTitle) > maxTitleBytes {
		a.Title = truncateDefused(rawTitle, maxTitleBytes)
	} else {
		a.Title = defuse(rawTitle)
	}
	a.Summary = sanitizeAuthoredMarkdown(a.Summary, maxAuthoredSummaryBytes)
	a.TemplateBody = sanitizeAuthoredMarkdown(a.TemplateBody, maxAuthoredTemplateBodyBytes)
	return a
}

func sanitizeAuthoredMarkdown(raw string, limit int) string {
	s := normalizeNewlines(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	// Strip complete HTML comments and neutralize any unterminated "<!--".
	s = htmlCommentRE.ReplaceAllString(s, "")
	s = neutralizeHTMLComment(s)
	// Strip fake human sign-off/approval lines.
	s = signOffLineRE.ReplaceAllString(s, "")
	// Never check human checklist boxes on the owner's behalf.
	s = checkedBoxRE.ReplaceAllString(s, "${1}[ ]")
	// Only trusted writeTicketLink may emit GitHub auto-closing keywords.
	s = closingLineRefRE.ReplaceAllString(s, "(ticket ref)")
	// Neutralize @mentions, skip directives, and remaining closing keywords once (idempotently).
	s = strings.ReplaceAll(strings.TrimSpace(scrub(s)), "@\u200b", "@")
	if len(s) > limit {
		return truncateDefused(s, limit)
	}
	return defuse(s)
}

// TitleWithOverride returns a sanitized override title when non-empty (keeping
// Jira key linking intact), or falls back to Title(t).
func TitleWithOverride(t task.Task, override string) string {
	raw := strings.ReplaceAll(oneLine(scrub(override)), "@\u200b", "@")
	if raw == "" {
		return Title(t)
	}
	if t.Ticket.Source == task.SourceJira && keyPattern.MatchString(t.Ticket.Key) {
		truncated := truncateDefused(raw, maxTitleBytes)
		if containsKey(truncated, t.Ticket.Key) {
			return truncated
		}
		suffix := " (" + t.Ticket.Key + ")"
		return truncateDefused(raw, maxTitleBytes-len(suffix)) + suffix
	}
	return truncateDefused(raw, maxTitleBytes)
}

// BodyWithAuthor renders a pull request description wrapped with the trusted
// AgentMarker, Banner, verified ticket link, worker checks, UI verification,
// review summary, and footer. When authored is nil (or empty after
// sanitization), output matches Body byte-for-byte.
func BodyWithAuthor(t task.Task, res task.Result, nonBlocking []coderabbit.Finding, blocking []string, maxRounds int, draft bool, authored *AuthoredPR) string {
	if authored == nil {
		return Body(t, res, nonBlocking, blocking, maxRounds, draft)
	}
	clean := SanitizeAuthoredPR(*authored)
	if clean.TemplateBody == "" && clean.Summary == "" {
		return Body(t, res, nonBlocking, blocking, maxRounds, draft)
	}

	var b strings.Builder
	b.WriteString(AgentMarker + "\n" + Banner + "\n\n")
	writeTicketLink(&b, t)

	if clean.TemplateBody != "" {
		b.WriteString(clean.TemplateBody + "\n")
	} else {
		b.WriteString("### Summary\n\n")
		b.WriteString(clean.Summary + "\n")
	}

	b.WriteString("\n### How the worker verified it\n\n")
	writeVerificationChecks(&b, res.Rounds)
	writeUIVerificationSection(&b, res.UIVerification)

	blocks := func(severity string) bool {
		for _, s := range blocking {
			if strings.EqualFold(strings.TrimSpace(s), severity) {
				return true
			}
		}
		return false
	}
	unreviewed := res.Outcome == task.Unreviewed
	bypassed := !unreviewed && res.HasBypassedBlocking()
	findings := classifyFindings(res, nonBlocking, blocks, bypassed)
	heldPaths := !unreviewed && res.HasProtectedFiles()

	writeReviewSection(&b, res, findings, blocking, blocks, unreviewed, bypassed)
	writeBodyFooter(&b, t, res, maxRounds, draft, unreviewed, bypassed, heldPaths)
	return b.String()
}
