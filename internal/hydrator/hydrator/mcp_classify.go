package hydrator

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jkjamies/agy-sdlc/internal/platform/ctxbundle"
)

const maxMCPDescriptionRunes = 160

var (
	urlTokenRE = regexp.MustCompile(`(?i)https?://[^\s<>"'` + "`" + `]+`)

	readOnlyNamePrefixes = []string{
		"get_", "list_", "search_", "lookup_", "read_", "describe_", "answer_",
		"query_", "fetch_", "find_", "inspect_", "show_", "view_",
	}

	mutatingNameTokens = map[string]bool{
		"write": true, "create": true, "update": true, "delete": true, "remove": true, "drop": true, "edit": true,
		"post": true, "put": true, "patch": true, "publish": true, "execute": true, "run": true, "cancel": true,
		"archive": true, "start": true, "submit": true, "reply": true, "approve": true, "reopen": true, "resolve": true,
		"rename": true, "reindex": true, "connect": true, "disconnect": true, "assign": true, "set": true,
		"mutate": true, "modify": true,
	}

	mutatingDescRE = regexp.MustCompile(`\b(` +
		`writ(e|es|ing)|creat(e|es|ing)|updat(e|es|ing)|delet(e|es|ing)|` +
		`remov(e|es|ing)|drop(s|ping)?|edit(s|ing)?|post(s|ing)?|put(s|ting)?|` +
		`patch(es|ing)?|publish(es|ing)?|execut(e|es|ing)|run(s|ning)?|cancel(s|ing|ling)?|` +
		`archiv(e|es|ing)|start(s|ing)?|submit(s|ting)?|repl(y|ies|ying)|` +
		`approv(e|es|ing)|reopen(s|ing)?|resolv(e|es|ing)|renam(e|es|ing)|` +
		`reindex(es|ing)?|(?:dis)?connect(s|ing)?|assign(s|ing)?|sets?|` +
		`mutat(e|es|ing)|modif(y|ies|ying)` +
		`)\b`)
)

// ClassifyReadOnlyHint conservatively classifies an MCP tool as read-looking
// from its name and description; ambiguous or mutating tools return false.
func ClassifyReadOnlyHint(toolName, description string) bool {
	lowerName := strings.ToLower(strings.TrimSpace(toolName))
	if lowerName == "" {
		return false
	}
	matched := false
	for _, p := range readOnlyNamePrefixes {
		if strings.HasPrefix(lowerName, p) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	for _, tok := range strings.FieldsFunc(lowerName, func(r rune) bool {
		return r == '_' || r == '-' || r == '.'
	}) {
		if mutatingNameTokens[tok] {
			return false
		}
	}
	lowerDesc := strings.ToLower(description)
	return !mutatingDescRE.MatchString(lowerDesc)
}

func sanitizeMCPDescription(raw string) (clipped, full string, withheld bool) {
	if rules := credentialURLRules(raw); len(rules) > 0 {
		w := withheldRules(rules)
		return w, w, true
	}
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, raw)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		w := withheldRules(rules)
		return w, w, true
	}
	cleaned = urlTokenRE.ReplaceAllStringFunc(cleaned, ctxbundle.StripURLQuery)
	if rules := credentialURLRules(cleaned); len(rules) > 0 {
		w := withheldRules(rules)
		return w, w, true
	}
	return clipRunes(cleaned, maxMCPDescriptionRunes), cleaned, false
}

func clipRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	i := 0
	for n := range maxRunes - 1 {
		_ = n
		_, w := utf8.DecodeRuneInString(s[i:])
		if w == 0 {
			break
		}
		i += w
	}
	return s[:i] + "…"
}
