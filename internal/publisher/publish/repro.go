package publish

import (
	"fmt"
	"strings"
)

// ReproNotReproducedNote builds a defused, credential-scrubbed text-only
// ticket comment explaining that pre-planning bug reproduction on base_branch
// did not reproduce the reported issue. Binary media (screenshots and video)
// stays local on the owner's dashboard because it cannot be reliably scanned
// for secrets.
func ReproNotReproducedNote(baseBranch, baseSHA string, stepsTried []string, observed string, screenshotCount int, hasVideo bool) string {
	var b strings.Builder
	ref := strings.TrimSpace(baseBranch)
	if ref == "" {
		ref = "base branch"
	}
	shortSHA := strings.TrimSpace(baseSHA)
	if len(shortSHA) > 12 {
		shortSHA = shortSHA[:12]
	}
	if shortSHA != "" {
		fmt.Fprintf(&b, "The agent could not reproduce this bug on `%s` (`%s`) during automated pre-planning reproduction, so planning is paused waiting for your input.\n\n",
			cell(ref), cell(shortSHA))
	} else {
		fmt.Fprintf(&b, "The agent could not reproduce this bug on `%s` during automated pre-planning reproduction, so planning is paused waiting for your input.\n\n",
			cell(ref))
	}
	if len(stepsTried) > 0 {
		b.WriteString("**Steps tried:**\n")
		for _, st := range stepsTried {
			if clean := defuse(oneLine(scrub(st))); clean != "" {
				fmt.Fprintf(&b, "- %s\n", clean)
			}
		}
		b.WriteString("\n")
	}
	if obs := strings.TrimSpace(observed); obs != "" {
		b.WriteString("**Observed behavior:**\n\n")
		b.WriteString(codeBlock(clipQuote(scrub(obs))))
		b.WriteString("\n")
	}
	switch {
	case screenshotCount > 0 && hasVideo:
		fmt.Fprintf(&b, "_Local evidence: %d screenshot(s) and a screen recording are saved on your local dashboard. Binary media stays local because it cannot be reliably scanned for secrets—please review or upload them manually if needed._\n\n", screenshotCount)
	case screenshotCount > 0:
		fmt.Fprintf(&b, "_Local evidence: %d screenshot(s) are saved on your local dashboard. Binary media stays local because it cannot be reliably scanned for secrets—please review or upload them manually if needed._\n\n", screenshotCount)
	case hasVideo:
		b.WriteString("_Local evidence: a screen recording is saved on your local dashboard. Binary media stays local because it cannot be reliably scanned for secrets—please review or upload it manually if needed._\n\n")
	default:
		b.WriteString("_Any reproduction artifacts stay on your local dashboard because binary media cannot be reliably scanned for secrets._\n\n")
	}
	b.WriteString("Reply with updated reproduction steps, edit the ticket, or attach updated files to trigger a fresh reproduction pass, or use **Retry repro** / **Plan without repro** from the local dashboard or CLI.\n")
	return TicketNote(strings.TrimSpace(b.String()), "")
}
