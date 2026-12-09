package ctxbundle

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	rawURLPattern      = regexp.MustCompile(`https://[^\s<>"'` + "`" + `]+`)
	schemeStartPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://`)
)

// URLUserinfo reports whether raw is a URL with embedded credentials or contains
// any inline scheme://user@ URL.
func URLUserinfo(raw string) bool {
	if strings.IndexByte(raw, '@') < 0 {
		return false
	}
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.User != nil {
		return true
	}
	for _, span := range schemeStartPattern.FindAllStringIndex(raw, -1) {
		rest := raw[span[1]:]
		if end := strings.IndexFunc(rest, isAuthorityBoundary); end >= 0 {
			rest = rest[:end]
		}
		if authorityHasUserinfo(raw[span[0]:span[1]], rest) {
			return true
		}
	}
	return false
}

func isAuthorityBoundary(r rune) bool {
	return r <= ' ' || r == 0x7f || strings.ContainsRune("/?#<>\"`\\", r)
}

func authorityHasUserinfo(scheme, auth string) bool {
	tryAt := func(at int) bool {
		if at < 0 {
			return false
		}
		host := trimTrailingHostJunk(auth[at+1:])
		if host == "" {
			return false
		}
		u, err := url.Parse(scheme + auth[:at+1] + host)
		return err == nil && u.User != nil
	}
	first := strings.IndexByte(auth, '@')
	if tryAt(first) {
		return true
	}
	if last := strings.LastIndexByte(auth, '@'); last > first {
		return tryAt(last)
	}
	return false
}

func trimOptionalPort(s string, portStart int) int {
	if portStart >= len(s) || s[portStart] != ':' {
		return portStart
	}
	end := portStart + 1
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end > portStart+1 {
		return end
	}
	return portStart
}

func trimTrailingHostJunk(host string) string {
	if strings.HasPrefix(host, "[") {
		closeIdx := strings.IndexByte(host, ']')
		if closeIdx < 0 {
			return ""
		}
		return host[:trimOptionalPort(host, closeIdx+1)]
	}
	if idx := strings.IndexAny(host, "()[]'\",;!?"); idx >= 0 {
		host = host[:idx]
	}
	if colon := strings.IndexByte(host, ':'); colon >= 0 {
		return host[:trimOptionalPort(host, colon)]
	}
	return host
}

func scrubUserinfo(s string) string {
	if URLUserinfo(s) {
		return "[credential withheld: url-userinfo]"
	}
	return s
}

// StripMarkdownCode removes fenced code blocks (``` or ~~~) and inline backtick
// code spans from text so reference and URL extractors ignore code examples.
// Stripped regions are replaced with newlines or spaces so adjacent tokens do
// not merge. This is a lightweight linear scanner, not a full CommonMark parser.
func StripMarkdownCode(text string) string {
	if !strings.ContainsAny(text, "`~") {
		return text
	}
	return stripInlineCodeSpans(stripFencedCodeBlocks(text))
}

func stripFencedCodeBlocks(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	inFence := false
	var fenceChar byte
	var fenceLen int
	var fenceQuotes int

	pos := 0
	for pos < len(text) {
		nl := strings.IndexByte(text[pos:], '\n')
		var line, lineEnd string
		if nl < 0 {
			line = text[pos:]
			pos = len(text)
		} else {
			line = text[pos : pos+nl]
			lineEnd = "\n"
			pos += nl + 1
		}
		trimmedCR := strings.TrimSuffix(line, "\r")

		if inFence {
			body, ok := stripQuoteDepth(trimmedCR, fenceQuotes)
			if !ok {
				inFence = false
			} else {
				if isClosingFence(body, fenceChar, fenceLen) {
					inFence = false
				}
				b.WriteString(lineEnd)
				continue
			}
		}

		body, quotes := stripLeadingQuotes(trimmedCR)
		if ch, n, ok := parseOpeningFence(body); ok {
			inFence = true
			fenceChar = ch
			fenceLen = n
			fenceQuotes = quotes
			b.WriteString(lineEnd)
			continue
		}

		b.WriteString(line)
		b.WriteString(lineEnd)
	}
	return b.String()
}

func skipUpToSpaces(s string, maxSpaces int) string {
	n := 0
	for n < len(s) && n < maxSpaces && s[n] == ' ' {
		n++
	}
	return s[n:]
}

func stripLeadingQuotes(s string) (string, int) {
	depth := 0
	for {
		t := skipUpToSpaces(s, 3)
		if len(t) == 0 || t[0] != '>' {
			return s, depth
		}
		depth++
		s = t[1:]
		if len(s) > 0 && s[0] == ' ' {
			s = s[1:]
		}
	}
}

func stripQuoteDepth(s string, want int) (string, bool) {
	for range want {
		t := skipUpToSpaces(s, 3)
		if len(t) == 0 || t[0] != '>' {
			return "", false
		}
		s = t[1:]
		if len(s) > 0 && s[0] == ' ' {
			s = s[1:]
		}
	}
	return s, true
}

func parseOpeningFence(s string) (byte, int, bool) {
	t := skipUpToSpaces(s, 3)
	if len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return 0, 0, false
	}
	ch := t[0]
	n := 0
	for n < len(t) && t[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(t[n:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(s string, ch byte, minLen int) bool {
	t := skipUpToSpaces(s, 3)
	n := 0
	for n < len(t) && t[n] == ch {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.Trim(t[n:], " \t") == ""
}

type backtickRun struct {
	start int
	end   int
}

func stripInlineCodeSpans(text string) string {
	if strings.IndexByte(text, '`') < 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))

	for paraStart := 0; paraStart < len(text); {
		paraEnd := nextParagraphEnd(text, paraStart)
		stripInlineParagraph(&b, text[paraStart:paraEnd])
		paraStart = paraEnd
	}
	return b.String()
}

func stripInlineParagraph(b *strings.Builder, para string) {
	if strings.IndexByte(para, '`') < 0 {
		b.WriteString(para)
		return
	}
	runsByLen := map[int][]backtickRun{}
	for i := 0; i < len(para); {
		if para[i] != '`' {
			i++
			continue
		}
		end := i
		for end < len(para) && para[end] == '`' {
			end++
		}
		n := end - i
		runsByLen[n] = append(runsByLen[n], backtickRun{start: i, end: end})
		i = end
	}

	nextIdx := make(map[int]int, len(runsByLen))
	for i := 0; i < len(para); {
		if para[i] != '`' {
			b.WriteByte(para[i])
			i++
			continue
		}
		if isOddBackslashes(para, i) {
			b.WriteByte('`')
			i++
			continue
		}
		runEnd := i
		for runEnd < len(para) && para[runEnd] == '`' {
			runEnd++
		}
		n := runEnd - i
		runs := runsByLen[n]
		idx := nextIdx[n]
		for idx < len(runs) && runs[idx].start < runEnd {
			idx++
		}
		nextIdx[n] = idx
		if idx < len(runs) {
			closer := runs[idx]
			nextIdx[n] = idx + 1
			if strings.IndexByte(para[runEnd:closer.start], '\n') >= 0 {
				b.WriteByte('\n')
			} else {
				b.WriteByte(' ')
			}
			i = closer.end
			continue
		}
		b.WriteString(para[i:runEnd])
		i = runEnd
	}
}

func isOddBackslashes(s string, pos int) bool {
	n := 0
	for i := pos - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

func nextParagraphEnd(text string, start int) int {
	pos := start
	for pos < len(text) {
		nl := strings.IndexByte(text[pos:], '\n')
		if nl < 0 {
			return len(text)
		}
		lineEnd := pos + nl + 1
		if pos > start && isBlankLine(text[pos:pos+nl]) {
			return pos
		}
		pos = lineEnd
	}
	return len(text)
}

func isBlankLine(line string) bool {
	for i := 0; i < len(line); i++ {
		if line[i] != ' ' && line[i] != '\t' && line[i] != '\r' {
			return false
		}
	}
	return true
}

var commonHTMLTagNames = map[string]bool{
	"a": true, "b": true, "br": true, "code": true, "div": true,
	"em": true, "hr": true, "i": true, "img": true, "li": true,
	"ol": true, "p": true, "pre": true, "span": true, "strong": true,
	"sub": true, "sup": true, "table": true, "td": true, "th": true,
	"tr": true, "ul": true,
}

// IsPlaceholderURL reports whether raw looks like a documentation placeholder or
// template URL (such as trailing /... or /… ellipsis segments, or <...> / {...}
// template placeholders) rather than a concrete URL.
func IsPlaceholderURL(raw string) bool {
	s := strings.TrimSpace(raw)
	if s == "" {
		return false
	}
	trimmed := trimNonDotTrailing(s)
	if hasTemplatePlaceholder(trimmed) {
		return true
	}
	pathPart := trimmed
	if i := strings.IndexByte(pathPart, '#'); i >= 0 {
		pathPart = pathPart[:i]
	}
	if i := strings.IndexByte(pathPart, '?'); i >= 0 {
		pathPart = pathPart[:i]
	}
	return hasEllipsisPlaceholder(pathPart)
}

func trimNonDotTrailing(s string) string {
	for len(s) >= 2 && s[0] == '(' && s[len(s)-1] == ')' {
		s = s[1 : len(s)-1]
	}
	for len(s) > 0 {
		last := s[len(s)-1]
		if strings.ContainsRune(",;:!?]\"'", rune(last)) {
			s = s[:len(s)-1]
			continue
		}
		if last == ')' && strings.Count(s, ")") > strings.Count(s, "(") {
			s = s[:len(s)-1]
			continue
		}
		if last == '>' && strings.Count(s, ">") > strings.Count(s, "<") {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

func hasEllipsisPlaceholder(pathPart string) bool {
	return strings.HasSuffix(pathPart, "...") ||
		strings.HasSuffix(pathPart, "…") ||
		strings.Contains(pathPart, "/.../") ||
		strings.Contains(pathPart, "/…/")
}

func hasTemplatePlaceholder(s string) bool {
	return hasDelimitedPlaceholder(s, '<', '>') || hasDelimitedPlaceholder(s, '{', '}')
}

func hasDelimitedPlaceholder(s string, openCh, closeCh byte) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != openCh {
			continue
		}
		end := strings.IndexByte(s[i+1:], closeCh)
		if end <= 0 {
			continue
		}
		inner := s[i+1 : i+1+end]
		if !strings.ContainsAny(inner, " \t\r\n") && strings.IndexByte(inner, openCh) < 0 {
			return true
		}
	}
	return false
}

func hasAdjacentAnglePlaceholder(raw, rest string) bool {
	if len(rest) < 3 || rest[0] != '<' {
		return false
	}
	if rest[1] == '/' || rest[1] == '!' || rest[1] == '?' {
		return false
	}
	closeIdx := strings.IndexByte(rest[1:], '>')
	if closeIdx <= 0 {
		return false
	}
	inner := rest[1 : 1+closeIdx]
	if strings.ContainsAny(inner, " \t\r\n<\"'") || strings.Contains(inner, "://") {
		return false
	}
	after := rest[closeIdx+2:]
	if len(after) > 0 && (after[0] == '/' || after[0] == '?' || after[0] == '&' || after[0] == '=') {
		return true
	}
	last := raw[len(raw)-1]
	if last != '/' && last != '=' && last != '-' && last != '_' && last != '#' && last != ':' {
		return false
	}
	tagName := strings.TrimSuffix(inner, "/")
	return !commonHTMLTagNames[strings.ToLower(tagName)]
}

// ExtractURLs extracts deduplicated https:// URLs from text, ignoring Markdown
// fenced code blocks, inline backtick spans, and placeholder/template URLs, and
// stripping trailing punctuation.
func ExtractURLs(text string) []string {
	stripped := StripMarkdownCode(text)
	spans := rawURLPattern.FindAllStringIndex(stripped, -1)
	if len(spans) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, span := range spans {
		raw := stripped[span[0]:span[1]]
		if hasAdjacentAnglePlaceholder(raw, stripped[span[1]:]) || IsPlaceholderURL(raw) {
			continue
		}
		cleaned := trimURL(raw)
		if cleaned == "" || seen[cleaned] || IsPlaceholderURL(cleaned) {
			continue
		}
		u, err := url.Parse(cleaned)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
			continue
		}
		seen[cleaned] = true
		out = append(out, cleaned)
	}
	return out
}

func trimURL(raw string) string {
	s := raw
	for len(s) > 0 {
		last := s[len(s)-1]
		if strings.ContainsRune(".,;:!?]>\"'", rune(last)) {
			s = s[:len(s)-1]
			continue
		}
		if last == ')' && strings.Count(s, ")") > strings.Count(s, "(") {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

// StripURLQuery removes any query string and fragment from a URL so short-lived
// signed parameters such as ?jwt=... are never stored, cached, or logged.
func StripURLQuery(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if i := strings.IndexAny(trimmed, "?#"); i >= 0 {
		trimmed = trimmed[:i]
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
