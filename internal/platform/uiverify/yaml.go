package uiverify

import (
	"errors"
	"fmt"
	"strings"
)

// MaxMaestroYAMLBytes bounds an inline or saved Maestro flow file validated
// before execution.
const MaxMaestroYAMLBytes = 64 * 1024

// ValidateMaestroYAML checks a Maestro YAML flow for unsafe commands before
// execution. When allowRunScript is false, runScript commands are rejected.
// File-referencing commands (runFlow, takeScreenshot, runScript) must never
// escape the flow directory via absolute paths, tilde expansion, backslashes,
// or ".." traversal.
func ValidateMaestroYAML(raw string, allowRunScript bool) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("maestro flow YAML is empty")
	}
	if len(raw) > MaxMaestroYAMLBytes {
		return fmt.Errorf("maestro flow YAML is %d bytes; at most %d", len(raw), MaxMaestroYAMLBytes)
	}
	for i, line := range strings.Split(raw, "\n") {
		trimmed := stripYAMLComment(line)
		if trimmed == "" {
			continue
		}
		item := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
		key, val, hasColon := strings.Cut(item, ":")
		if !hasColon {
			continue
		}
		key = strings.TrimSpace(key)
		val = unquoteYAMLValue(strings.TrimSpace(val))
		switch {
		case strings.EqualFold(key, "runScript"):
			if !allowRunScript {
				return fmt.Errorf("maestro flow line %d: runScript is disallowed unless allow_run_script is enabled", i+1)
			}
			if val != "" && !validFlowRelPath(val) {
				return fmt.Errorf("maestro flow line %d: runScript path %q must be a clean relative path", i+1, val)
			}
		case strings.EqualFold(key, "runFlow"), strings.EqualFold(key, "file"):
			if val != "" && !validFlowRelPath(val) {
				return fmt.Errorf("maestro flow line %d: %s path %q must be a clean relative path", i+1, key, val)
			}
		case strings.EqualFold(key, "takeScreenshot"):
			if val != "" && !validFlowRelPath(val) {
				return fmt.Errorf("maestro flow line %d: takeScreenshot path %q must be a clean relative path", i+1, val)
			}
		}
	}
	return nil
}

func stripYAMLComment(line string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				return strings.TrimSpace(line[:i])
			}
		}
	}
	return strings.TrimSpace(line)
}

func unquoteYAMLValue(v string) string {
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return v[1 : len(v)-1]
		}
	}
	return v
}

func validFlowRelPath(p string) bool {
	if strings.TrimSpace(p) == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") || strings.Contains(p, "\\") || hasControlRune(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}
