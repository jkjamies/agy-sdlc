package secretscan

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var pemBlockRE = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----|$)`)

type byteSpan struct {
	start int
	end   int
	rules []string
}

// RedactLines redacts credentials from s line-by-line while preserving
// non-sensitive lines such as compiler errors and test output. Every rule
// match (including multi-line PEM blocks, unterminated PEM blocks to EOF, and
// multi-line base64 private key bodies) is expanded to its enclosing line
// boundaries and merged before replacement so no continuation line survives.
// A final full-string re-scan falls back to withholding the entire text if any
// match still remains. Only rule names are ever returned or embedded in
// redaction markers.
func RedactLines(s string) (string, []string) {
	allRules := Found(s)
	if len(allRules) == 0 {
		return s, nil
	}

	b := []byte(s)
	var spans []byteSpan
	for _, r := range rules {
		spans = addRuleSpans(s, b, r.re, r.name, spans)
	}
	spans = addRuleSpans(s, b, pemBlockRE, privateKey, spans)
	return redactSpans(s, allRules, spans)
}

func addRuleSpans(s string, b []byte, re *regexp.Regexp, ruleName string, spans []byteSpan) []byteSpan {
	lastStart, lastEnd := -1, -1
	for _, idx := range re.FindAllIndex(b, -1) {
		if idx[1] <= lastEnd {
			continue
		}
		if idx[0] <= lastEnd {
			lastEnd = lineEndFrom(s, lastStart, idx[1])
			spans[len(spans)-1].end = lastEnd
			continue
		}
		start := lineStartFrom(s, max(lastEnd, 0), idx[0])
		end := lineEndFrom(s, start, idx[1])
		spans = append(spans, byteSpan{start: start, end: end, rules: []string{ruleName}})
		lastStart, lastEnd = start, end
	}
	return spans
}

func redactSpans(s string, allRules []string, spans []byteSpan) (string, []string) {
	if len(spans) == 0 {
		return fmt.Sprintf("[credential withheld: %s]", strings.Join(allRules, ", ")), allRules
	}

	slices.SortFunc(spans, func(a, b byteSpan) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return a.end - b.end
	})
	merged := make([]byteSpan, 0, len(spans))
	for _, sp := range spans {
		if n := len(merged); n > 0 && sp.start <= merged[n-1].end {
			if sp.end > merged[n-1].end {
				merged[n-1].end = sp.end
			}
			merged[n-1].rules = append(merged[n-1].rules, sp.rules...)
			continue
		}
		merged = append(merged, sp)
	}

	var out strings.Builder
	var matched []string
	cursor := 0
	for _, sp := range merged {
		out.WriteString(s[cursor:sp.start])
		rnames := names(sp.rules)
		matched = append(matched, rnames...)
		fmt.Fprintf(&out, "[REDACTED: %s]", strings.Join(rnames, ", "))
		cursor = sp.end
	}
	out.WriteString(s[cursor:])
	res := out.String()

	// Defense in depth: guarantee no secret survives span redaction.
	if rem := Found(res); len(rem) > 0 {
		combined := names(append(matched, rem...))
		return fmt.Sprintf("[credential withheld: %s]", strings.Join(combined, ", ")), combined
	}
	return res, names(append(matched, allRules...))
}

func lineStartFrom(s string, floor, pos int) int {
	if nl := strings.LastIndexByte(s[floor:pos], '\n'); nl >= 0 {
		return floor + nl + 1
	}
	return floor
}

func lineEndFrom(s string, start, end int) int {
	for end > start && (s[end-1] == '\n' || s[end-1] == '\r') {
		end--
	}
	if end < len(s) {
		if nl := strings.IndexByte(s[end:], '\n'); nl >= 0 {
			end += nl
		} else {
			end = len(s)
		}
	}
	return end
}
