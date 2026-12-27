package uiverify

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxMaestroYAMLBytes bounds an inline or saved Maestro flow file validated
// before execution.
const MaxMaestroYAMLBytes = 64 * 1024

// ValidateMaestroYAML checks a Maestro YAML flow for unsafe commands before
// execution. It enforces a fail-closed subset of YAML covering ordinary
// block-style Maestro flows and single-line flow mappings/sequences while
// rejecting anchors, aliases, tags, complex keys, malformed/multi-line flow
// collections, and invalid quoted escapes. When allowRunScript is false,
// runScript commands are rejected. File-referencing commands (runFlow,
// takeScreenshot, runScript, file) must never escape the flow directory via
// absolute paths, tilde expansion, backslashes, drive/scheme colons, or ".."
// traversal.
func ValidateMaestroYAML(raw string, allowRunScript bool) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("maestro flow YAML is empty")
	}
	if len(raw) > MaxMaestroYAMLBytes {
		return fmt.Errorf("maestro flow YAML is %d bytes; at most %d", len(raw), MaxMaestroYAMLBytes)
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")

	skipBlockIndent, pendingIndent, parentCmdIndent := -1, -1, -1
	var pendingKey, parentCmd string

	for i, line := range lines {
		lineNo := i + 1
		if hasDisallowedYAMLControl(line) {
			return fmt.Errorf("maestro flow line %d: contains disallowed control character", lineNo)
		}
		indent := leadingSpaces(line)
		if skipBlockIndent >= 0 {
			if strings.TrimSpace(line) == "" || indent > skipBlockIndent {
				continue
			}
			skipBlockIndent = -1
		}
		trimmed, err := stripYAMLComment(line)
		if err != nil {
			return fmt.Errorf("maestro flow line %d: %w", lineNo, err)
		}
		if trimmed == "" || trimmed == "---" || trimmed == "..." {
			pendingKey, pendingIndent = "", -1
			parentCmd, parentCmdIndent = "", -1
			continue
		}
		if pendingKey != "" && indent <= pendingIndent {
			pendingKey, pendingIndent = "", -1
		}
		if parentCmd != "" && indent <= parentCmdIndent {
			parentCmd, parentCmdIndent = "", -1
		}
		if err := rejectUnsupportedYAMLPrefix(trimmed); err != nil {
			return fmt.Errorf("maestro flow line %d: %w", lineNo, err)
		}

		// Strip one or more leading YAML sequence markers ("- " or bare "-").
		item := trimmed
		for {
			if item == "-" {
				item = ""
				break
			}
			if strings.HasPrefix(item, "- ") || strings.HasPrefix(item, "-\t") {
				item = strings.TrimSpace(item[1:])
				continue
			}
			break
		}
		if item == "" {
			continue
		}
		if err := rejectUnsupportedYAMLPrefix(item); err != nil {
			return fmt.Errorf("maestro flow line %d: %w", lineNo, err)
		}
		if item[0] == '{' || item[0] == '[' {
			if pendingKey != "" {
				return fmt.Errorf("maestro flow line %d: %s path must be a clean relative path", lineNo, pendingKey)
			}
			if err := inspectFlowValue(item, "", allowRunScript); err != nil {
				return fmt.Errorf("maestro flow line %d: %w", lineNo, err)
			}
			continue
		}

		key, val, hasColon, err := splitYAMLKeyValue(item)
		if err != nil {
			return fmt.Errorf("maestro flow line %d: %w", lineNo, err)
		}
		if !hasColon {
			scalar, err := decodeYAMLScalar(item)
			if err != nil {
				return fmt.Errorf("maestro flow line %d: %w", lineNo, err)
			}
			if strings.EqualFold(scalar, "runScript") && !allowRunScript {
				return fmt.Errorf("maestro flow line %d: runScript is disallowed unless allow_run_script is enabled", lineNo)
			}
			if pendingKey != "" {
				if !validFlowRelPath(scalar) {
					return fmt.Errorf("maestro flow line %d: %s path must be a clean relative path", lineNo, pendingKey)
				}
				pendingKey, pendingIndent = "", -1
			}
			continue
		}

		if pendingKey == "file" && indent > pendingIndent {
			return fmt.Errorf("maestro flow line %d: file path must be a clean relative path", lineNo)
		}
		if pendingKey != "" && indent > pendingIndent {
			pendingKey, pendingIndent = "", -1
		}
		if err := inspectKeyValue(key, val, parentCmd, allowRunScript); err != nil {
			return fmt.Errorf("maestro flow line %d: %w", lineNo, err)
		}
		if val == "" {
			if isPathCommand(key) {
				pendingKey, pendingIndent = canonicalPathKey(key), indent
			}
			if isContainerCommand(key) {
				parentCmd, parentCmdIndent = canonicalPathKey(key), indent
			}
			continue
		}
		if isBlockScalarIndicator(val) {
			if isPathCommand(key) || (parentCmd != "" && strings.EqualFold(key, "path")) {
				return fmt.Errorf("maestro flow line %d: %s does not allow block scalars", lineNo, canonicalPathKey(key))
			}
			skipBlockIndent = indent
		}
	}
	return nil
}

// HasMaestroAssertion reports whether raw contains at least one explicit
// Maestro assertion command (assertVisible, assertNotVisible, assertTrue,
// assertWithAI, or assertNoDefectsWithAI).
func HasMaestroAssertion(raw string) bool {
	if strings.TrimSpace(raw) == "" || len(raw) > MaxMaestroYAMLBytes {
		return false
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")
	skipBlockIndent := -1
	for _, line := range lines {
		indent := leadingSpaces(line)
		if skipBlockIndent >= 0 {
			if strings.TrimSpace(line) == "" || indent > skipBlockIndent {
				continue
			}
			skipBlockIndent = -1
		}
		trimmed, err := stripYAMLComment(line)
		if err != nil || trimmed == "" || trimmed == "---" || trimmed == "..." {
			continue
		}
		item := trimmed
		for {
			if item == "-" {
				item = ""
				break
			}
			if strings.HasPrefix(item, "- ") || strings.HasPrefix(item, "-\t") {
				item = strings.TrimSpace(item[1:])
				continue
			}
			break
		}
		if item == "" {
			continue
		}
		if item[0] == '{' {
			if flowMappingHasMaestroAssertion(item) {
				return true
			}
			continue
		}
		key, val, hasColon, err := splitYAMLKeyValue(item)
		if err != nil {
			continue
		}
		if !hasColon {
			if scalar, serr := decodeYAMLScalar(item); serr == nil && isMaestroAssertionCmd(scalar) {
				return true
			}
			continue
		}
		if isMaestroAssertionCmd(key) {
			return true
		}
		if isBlockScalarIndicator(val) {
			skipBlockIndent = indent
		}
	}
	return false
}

func flowMappingHasMaestroAssertion(raw string) bool {
	raw = strings.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '{' || raw[len(raw)-1] != '}' {
		return false
	}
	entries, err := splitFlowItems(raw[1 : len(raw)-1])
	if err != nil {
		return false
	}
	for _, entry := range entries {
		key, _, hasColon, err := splitYAMLKeyValue(entry)
		if err == nil && hasColon && isMaestroAssertionCmd(key) {
			return true
		}
	}
	return false
}

func isMaestroAssertionCmd(cmd string) bool {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "assertvisible", "assertnotvisible", "asserttrue", "assertwithai", "assertnodefectswithai":
		return true
	default:
		return false
	}
}

func isPathCommand(key string) bool {
	return strings.EqualFold(key, "runScript") ||
		strings.EqualFold(key, "runFlow") ||
		strings.EqualFold(key, "file") ||
		strings.EqualFold(key, "takeScreenshot")
}

func isContainerCommand(key string) bool {
	return strings.EqualFold(key, "runScript") ||
		strings.EqualFold(key, "runFlow") ||
		strings.EqualFold(key, "takeScreenshot")
}

func canonicalPathKey(key string) string {
	switch {
	case strings.EqualFold(key, "runScript"):
		return "runScript"
	case strings.EqualFold(key, "runFlow"):
		return "runFlow"
	case strings.EqualFold(key, "takeScreenshot"):
		return "takeScreenshot"
	case strings.EqualFold(key, "file"):
		return "file"
	case strings.EqualFold(key, "path"):
		return "path"
	default:
		return "command"
	}
}

func inspectKeyValue(key, val, parentCmd string, allowRunScript bool) error {
	if strings.EqualFold(key, "runScript") && !allowRunScript {
		return errors.New("runScript is disallowed unless allow_run_script is enabled")
	}
	if val == "" {
		return nil
	}
	if err := rejectUnsupportedYAMLPrefix(val); err != nil {
		return err
	}
	if val[0] == '{' || val[0] == '[' {
		if strings.EqualFold(key, "file") || (parentCmd != "" && strings.EqualFold(key, "path")) {
			return fmt.Errorf("%s path must be a clean relative path", canonicalPathKey(key))
		}
		if val[0] == '[' && isPathCommand(key) {
			return fmt.Errorf("%s path must be a clean relative path", canonicalPathKey(key))
		}
		nextParent := parentCmd
		if isContainerCommand(key) {
			nextParent = canonicalPathKey(key)
		}
		return inspectFlowValue(val, nextParent, allowRunScript)
	}
	if isBlockScalarIndicator(val) {
		if isPathCommand(key) || (parentCmd != "" && strings.EqualFold(key, "path")) {
			return fmt.Errorf("%s does not allow block scalars", canonicalPathKey(key))
		}
		return nil
	}
	scalar, err := decodeYAMLScalar(val)
	if err != nil {
		return err
	}
	if isPathCommand(key) || (parentCmd != "" && strings.EqualFold(key, "path")) {
		if !validFlowRelPath(scalar) {
			return fmt.Errorf("%s path must be a clean relative path", canonicalPathKey(key))
		}
	}
	return nil
}

func inspectFlowValue(raw, parentCmd string, allowRunScript bool) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if err := rejectUnsupportedYAMLPrefix(raw); err != nil {
		return err
	}
	switch raw[0] {
	case '{':
		if raw[len(raw)-1] != '}' {
			return errors.New("unterminated or multi-line flow mapping is not supported")
		}
		entries, err := splitFlowItems(raw[1 : len(raw)-1])
		if err != nil {
			return err
		}
		for _, entry := range entries {
			key, val, hasColon, err := splitYAMLKeyValue(entry)
			if err != nil {
				return err
			}
			if !hasColon {
				return errors.New("malformed flow mapping entry")
			}
			if err := inspectKeyValue(key, val, parentCmd, allowRunScript); err != nil {
				return err
			}
		}
		return nil
	case '[':
		if raw[len(raw)-1] != ']' {
			return errors.New("unterminated or multi-line flow sequence is not supported")
		}
		items, err := splitFlowItems(raw[1 : len(raw)-1])
		if err != nil {
			return err
		}
		for _, item := range items {
			if item[0] == '{' || item[0] == '[' {
				if err := inspectFlowValue(item, parentCmd, allowRunScript); err != nil {
					return err
				}
				continue
			}
			scalar, err := decodeYAMLScalar(item)
			if err != nil {
				return err
			}
			if strings.EqualFold(scalar, "runScript") && !allowRunScript {
				return errors.New("runScript is disallowed unless allow_run_script is enabled")
			}
		}
		return nil
	default:
		_, err := decodeYAMLScalar(raw)
		return err
	}
}

func splitFlowItems(body string) ([]string, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return nil, nil
	}
	var (
		items    []string
		start    int
		brace    int
		bracket  int
		inSingle bool
		inDouble bool
	)
	for i := 0; i < len(body); i++ {
		ch := body[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(body) && body[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '{':
			brace++
		case '}':
			brace--
			if brace < 0 {
				return nil, errors.New("unbalanced flow mapping")
			}
		case '[':
			bracket++
		case ']':
			bracket--
			if bracket < 0 {
				return nil, errors.New("unbalanced flow sequence")
			}
		case ',':
			if brace == 0 && bracket == 0 {
				part := strings.TrimSpace(body[start:i])
				if part == "" {
					return nil, errors.New("empty flow collection entry")
				}
				items = append(items, part)
				start = i + 1
			}
		}
	}
	if inSingle || inDouble || brace != 0 || bracket != 0 {
		return nil, errors.New("unterminated flow collection")
	}
	if tail := strings.TrimSpace(body[start:]); tail != "" {
		items = append(items, tail)
	}
	return items, nil
}

func splitYAMLKeyValue(s string) (key, val string, hasColon bool, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", false, nil
	}
	if s[0] == '"' || s[0] == '\'' {
		end, decoded, err := parseQuotedPrefix(s)
		if err != nil {
			return "", "", false, err
		}
		rest := strings.TrimSpace(s[end:])
		if rest == "" {
			return "", "", false, nil
		}
		if rest[0] == ':' {
			return decoded, strings.TrimSpace(rest[1:]), true, nil
		}
		return "", "", false, errors.New("unexpected trailing characters after quoted scalar")
	}
	for i := 0; i < len(s); i++ {
		if s[i] == ':' && (i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t') {
			return strings.TrimSpace(s[:i]), strings.TrimSpace(s[i+1:]), true, nil
		}
	}
	return "", "", false, nil
}

func decodeYAMLScalar(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if s[0] == '"' || s[0] == '\'' {
		end, decoded, err := parseQuotedPrefix(s)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(s[end:]) != "" {
			return "", errors.New("unexpected trailing characters after quoted scalar")
		}
		return decoded, nil
	}
	if s[0] == '{' || s[0] == '[' || s[0] == '}' || s[0] == ']' {
		return "", errors.New("unexpected flow delimiter in scalar")
	}
	return s, nil
}

var simpleYAMLEscapes = map[byte]byte{
	'\\': '\\', '"': '"', '/': '/', ' ': ' ',
	'n': '\n', 'r': '\r', 't': '\t', '0': 0,
	'a': '\a', 'b': '\b', 'v': '\v', 'f': '\f', 'e': 0x1b,
}

func parseQuotedPrefix(s string) (int, string, error) {
	if s[0] == '\'' {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				return i + 1, b.String(), nil
			}
			b.WriteByte(s[i])
		}
		return 0, "", errors.New("unterminated single-quoted string")
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		ch := s[i]
		if ch == '"' {
			return i + 1, b.String(), nil
		}
		if ch != '\\' {
			b.WriteByte(ch)
			continue
		}
		if i+1 >= len(s) {
			return 0, "", errors.New("unterminated escape sequence")
		}
		i++
		if repl, ok := simpleYAMLEscapes[s[i]]; ok {
			b.WriteByte(repl)
			continue
		}
		width := hexEscapeWidth(s[i])
		if width == 0 {
			return 0, "", errors.New("unsupported escape sequence")
		}
		if i+width >= len(s) {
			return 0, "", errors.New("truncated hex escape sequence")
		}
		v, err := strconv.ParseUint(s[i+1:i+1+width], 16, 32)
		if err != nil || !utf8.ValidRune(rune(v)) {
			return 0, "", errors.New("invalid hex escape sequence")
		}
		b.WriteRune(rune(v))
		i += width
	}
	return 0, "", errors.New("unterminated double-quoted string")
}

func hexEscapeWidth(b byte) int {
	switch b {
	case 'x':
		return 2
	case 'u':
		return 4
	case 'U':
		return 8
	default:
		return 0
	}
}

func rejectUnsupportedYAMLPrefix(s string) error {
	if s == "" {
		return nil
	}
	switch s[0] {
	case '&', '*':
		return errors.New("YAML anchors and aliases are not supported")
	case '!':
		return errors.New("YAML explicit tags are not supported")
	case '%':
		return errors.New("YAML directives are not supported")
	case '?':
		if len(s) == 1 || s[1] == ' ' || s[1] == '\t' {
			return errors.New("YAML complex keys are not supported")
		}
	}
	return nil
}

func isBlockScalarIndicator(val string) bool {
	if val == "" || (val[0] != '|' && val[0] != '>') {
		return false
	}
	for i := 1; i < len(val); i++ {
		ch := val[i]
		if ch != '-' && ch != '+' && (ch < '1' || ch > '9') {
			return false
		}
	}
	return true
}

func stripYAMLComment(line string) (string, error) {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inSingle {
			if ch == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if ch == '\\' {
				i++
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '#':
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return strings.TrimSpace(line[:i]), nil
			}
		}
	}
	if inSingle || inDouble {
		return "", errors.New("unterminated quoted string")
	}
	return strings.TrimSpace(line), nil
}

func leadingSpaces(line string) int {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return n
}

func hasDisallowedYAMLControl(s string) bool {
	for _, r := range s {
		if r == '\t' {
			continue
		}
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validFlowRelPath(p string) bool {
	if strings.TrimSpace(p) == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.HasPrefix(p, "-") || strings.Contains(p, "\\") || strings.Contains(p, ":") || hasControlRune(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}
