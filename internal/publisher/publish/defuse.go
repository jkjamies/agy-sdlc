package publish

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/secretscan"
)

// Everything published here quotes text that people or the agent wrote: the
// ticket's title, the agent's summary and notes, CodeRabbit's findings, file
// paths. That text must not act on GitHub, now or later, when GitHub copies a
// pull request's title, or its whole description, into a merge or squash
// commit on the default branch. So, in quoted text:
//   - mentions are broken, so nobody is paged and no bot is commanded:
//     "@coderabbitai ignore", for one, would skip CodeRabbit's review;
//   - closing keywords are broken, so merging can't close an unrelated issue;
//   - skip directives such as "[skip ci]" lose their brackets, so they can't
//     switch the checks off;
//   - quoted blocks go in code blocks and spans, where GitHub doesn't render
//     links or images.
// Every text is also scanned for credentials before it is posted.

var (
	keyPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._#/-]{0,99}$`)
	issuePattern = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?#[0-9]+$`)
	// A plain https URL: no user info, spaces, quotes, brackets or parentheses.
	urlPattern        = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?(/[A-Za-z0-9._~%/?#=&+:-]*)?$`)
	pullURLPattern    = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+$`)
	commentURLPattern = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+#issuecomment-[0-9]+$`)
	pullURLSpan       = regexp.MustCompile(`https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+`)
	closingKeyword    = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)(?:\s*:\s*|\s+)(?:#[0-9]+|[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+|gh-[0-9]+|https?://(?:www\.)?github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/issues/[0-9]+)\b`)
	skipDirective     = regexp.MustCompile(`(?i)\[\s*(skip[ -]ci|ci[ -]skip|no[ -]ci|skip[ -]actions|actions[ -]skip)\s*\]`)
)

// IsPullURL reports whether u is a plain pull request URL on github.com.
func IsPullURL(u string) bool {
	if !pullURLPattern.MatchString(u) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(u, "https://github.com/"), "/")
	return len(parts) == 4 && parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".."
}

func clipQuote(s string) string { return clipTo(s, maxQuote) }

func clipTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return clip(s, n) + "\n(cut)"
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// CheckOutgoing refuses texts that look like they hold a credential.
func CheckOutgoing(texts ...string) error {
	var found []string
	for _, t := range texts {
		found = append(found, secretscan.Found(t)...)
	}
	if len(found) > 0 {
		return fmt.Errorf("refusing to post text that looks like it holds a credential (%s)", strings.Join(dedupe(found), ", "))
	}
	return nil
}

// none stands in for empty text, which code blocks and spans can't hold.
const none = "(none)"

// Scrub replaces text that looks like it holds a credential before a caller
// shortens or stores it, so cutting a string cannot split a token past a scan.
func Scrub(s string) string { return scrub(s) }

func scrub(s string) string {
	if len(secretscan.Found(s)) > 0 {
		return withheld
	}
	return s
}

func defuseLead(s string) string {
	matches := pullURLSpan.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return defuse(s)
	}
	var b strings.Builder
	pos := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		u := s[start:end]
		if !pullLinkBoundary(s, start, end) || !IsPullURL(u) {
			continue
		}
		b.WriteString(defuse(s[pos:start]))
		b.WriteString(u)
		pos = end
	}
	b.WriteString(defuse(s[pos:]))
	return b.String()
}

func pullLinkBoundary(s string, start, end int) bool {
	leftOK := start == 0 || s[start-1] == ' ' || (s[start-1] == '(' && (start == 1 || s[start-2] == ' '))
	if !leftOK {
		return false
	}
	i := end
	for i < len(s) && strings.ContainsRune(".,;:!?)", rune(s[i])) {
		i++
	}
	return i == len(s) || s[i] == ' '
}

// defuse makes quoted text inert on GitHub, as described at the top of this
// file. Zero-width spaces keep it readable.
func defuse(s string) string {
	s = strings.ReplaceAll(s, "@", "@\u200b")
	s = skipDirective.ReplaceAllStringFunc(s, func(m string) string {
		return "(" + strings.TrimSpace(m[1:len(m)-1]) + ")"
	})
	return closingKeyword.ReplaceAllStringFunc(s, func(m string) string {
		_, size := utf8.DecodeRuneInString(m)
		return m[:size] + "\u200b" + m[size:]
	})
}

// commitSubject keeps every square bracket out of commit messages.
func commitSubject(s string) string {
	return strings.NewReplacer("[", "(", "]", ")").Replace(oneLine(s))
}

// codeBlock fences text so GitHub renders it literally, wrapping long prose
// lines at maxCodeBlockWidth visible columns before defusing. The fence is
// longer than any run of backticks in the text, so the text can't close it.
func codeBlock(text string) string {
	return renderCodeBlock(text, true)
}

// fencedBlock fences exact line-oriented text (such as ProtectedSummary paths)
// without line-wrapping.
func fencedBlock(text string) string {
	return renderCodeBlock(text, false)
}

func renderCodeBlock(text string, wrap bool) string {
	text = normalizeNewlines(strings.TrimSpace(text))
	if text == "" {
		text = none
	}
	if wrap {
		text = wrapCodeBlock(text, maxCodeBlockWidth)
	}
	text = defuse(text)
	fence := strings.Repeat("`", max(3, longestRun(text, '`')+1))
	return fence + "text\n" + text + "\n" + fence + "\n"
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func wrapCodeBlock(text string, width int) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, wrapLine(line, width)...)
	}
	return strings.Join(out, "\n")
}

func wrapLine(line string, width int) []string {
	if strings.TrimRight(line, " \t") == "" {
		return []string{""}
	}
	if visibleWidth(line) <= width {
		return []string{line}
	}
	indentLen := 0
	for indentLen < len(line) && (line[indentLen] == ' ' || line[indentLen] == '\t') {
		indentLen++
	}
	leading := line[:indentLen]
	rest := line[indentLen:]
	firstIndent := leading
	contIndent := leading
	body := rest
	if marker, after, ok := listMarker(rest); ok {
		firstIndent = leading + marker
		contIndent = leading + strings.Repeat(" ", visibleWidth(marker))
		body = after
	}
	return wrapWords(body, width, firstIndent, contIndent)
}

func listMarker(rest string) (string, string, bool) {
	if len(rest) >= 3 && (rest[0] == '-' || rest[0] == '*' || rest[0] == '+') && (rest[1] == ' ' || rest[1] == '\t') {
		i := 1
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		if i < len(rest) {
			return rest[:i], rest[i:], true
		}
		return "", "", false
	}
	d := 0
	for d < len(rest) && d < 4 && rest[d] >= '0' && rest[d] <= '9' {
		d++
	}
	if d > 0 && d+1 < len(rest) && (rest[d] == '.' || rest[d] == ')') && (rest[d+1] == ' ' || rest[d+1] == '\t') {
		i := d + 1
		for i < len(rest) && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		if i < len(rest) {
			return rest[:i], rest[i:], true
		}
	}
	return "", "", false
}

func splitWords(s string) []string {
	var words []string
	start := -1
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' {
			if start >= 0 {
				words = append(words, s[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		words = append(words, s[start:])
	}
	return words
}

func wrapWords(body string, width int, firstIndent, contIndent string) []string {
	if width <= 0 || visibleWidth(contIndent) >= width/2 || visibleWidth(firstIndent) >= width {
		return []string{firstIndent + body}
	}
	words := splitWords(body)
	if len(words) == 0 {
		return []string{strings.TrimRight(firstIndent, " \t")}
	}
	// Cap wrapped output so repeated continuation indentation cannot expand a
	// line beyond 2x its unwrapped byte length.
	maxBytes := 2 * (len(firstIndent) + len(body))
	var out []string
	var cur strings.Builder
	cur.WriteString(firstIndent)
	curWidth := visibleWidth(firstIndent)
	totalBytes := 0
	hasWord := false
	for _, w := range words {
		ww := visibleWidth(w)
		if !hasWord {
			cur.WriteString(w)
			curWidth += ww
			hasWord = true
			continue
		}
		if curWidth+1+ww <= width {
			cur.WriteByte(' ')
			cur.WriteString(w)
			curWidth += 1 + ww
			continue
		}
		line := cur.String()
		totalBytes += len(line) + 1 // +1 for the joining newline
		if totalBytes+len(contIndent)+len(w) > maxBytes {
			return []string{firstIndent + body}
		}
		out = append(out, line)
		cur.Reset()
		cur.WriteString(contIndent)
		cur.WriteString(w)
		curWidth = visibleWidth(contIndent) + ww
		hasWord = true
	}
	if hasWord {
		line := cur.String()
		if totalBytes+len(line) > maxBytes {
			return []string{firstIndent + body}
		}
		out = append(out, line)
	}
	return out
}

func visibleWidth(s string) int {
	w := 0
	for _, r := range s {
		switch r {
		case '\u200b':
			// Zero-width space inserted by defuse takes no visible column.
		case '\t':
			w += 4
		default:
			w++
		}
	}
	return w
}

func writeWrappedLines(b *strings.Builder, line string, width int, firstIndent, contIndent string) {
	for _, wl := range wrapWords(line, width, firstIndent, contIndent) {
		b.WriteString(wl)
		b.WriteByte('\n')
	}
}

func writeIndentedBlock(b *strings.Builder, text, indent string, width int) {
	for _, nl := range strings.Split(normalizeNewlines(text), "\n") {
		if strings.TrimRight(nl, " \t") == "" {
			b.WriteByte('\n')
			continue
		}
		for _, wl := range wrapLine(indent+nl, width) {
			b.WriteString(wl)
			b.WriteByte('\n')
		}
	}
}

// codeSpan is codeBlock for one line of text.
func codeSpan(text string) string {
	text = defuse(oneLine(text))
	if text == "" {
		text = none
	}
	fence := strings.Repeat("`", longestRun(text, '`')+1)
	return fence + " " + text + " " + fence
}

// cell is codeSpan for a table cell. A pipe ends a cell even inside a code
// span, unless it is escaped.
func cell(text string) string { return strings.ReplaceAll(codeSpan(text), "|", `\|`) }

func longestRun(s string, c rune) int {
	longest, run := 0, 0
	for _, r := range s {
		if r == c {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// truncateDefused defuses s and bounds the result to n bytes, appending "…"
// when shortened. Defusing runs on the final truncated text so truncation
// cannot split a non-matching token (such as "Fixes #123abc") into a live
// GitHub closing instruction ("Fixes #123…") or exceed n bytes.
func truncateDefused(s string, n int) string {
	if d := defuse(s); len(d) <= n {
		return d
	}
	cut := min(len(s)-1, max(0, n-len("…")))
	for cut > 0 {
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		if d := defuse(s[:cut] + "…"); len(d) <= n {
			return d
		}
		cut--
	}
	return "…"
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
