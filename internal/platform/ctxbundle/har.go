package ctxbundle

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
)

const redactedValue = "[REDACTED]"

var sensitiveHeaders = map[string]bool{
	"authorization":        true,
	"proxy-authorization":  true,
	"cookie":               true,
	"set-cookie":           true,
	"x-api-key":            true,
	"x-auth-token":         true,
	"x-csrf-token":         true,
	"x-xsrf-token":         true,
	"x-session-token":      true,
	"x-amz-security-token": true,
}

var sensitiveQueryKeys = map[string]bool{
	"token":         true,
	"key":           true,
	"api_key":       true,
	"apikey":        true,
	"secret":        true,
	"auth":          true,
	"password":      true,
	"passwd":        true,
	"sig":           true,
	"signature":     true,
	"session":       true,
	"access_token":  true,
	"id_token":      true,
	"refresh_token": true,
}

// SanitizeHAR scrubs cookies, sensitive HTTP headers, and sensitive query
// parameters from a JSON HAR capture before secret scanning. If raw is not
// valid JSON, it returns (raw, false).
func SanitizeHAR(raw []byte) ([]byte, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return raw, false
	}
	cleaned := sanitizeHARNode(doc)
	out, err := json.MarshalIndent(cleaned, "", "  ")
	if err != nil {
		return raw, false
	}
	return append(out, '\n'), true
}

func sanitizeHARNode(node any) any {
	switch v := node.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			switch strings.ToLower(k) {
			case "cookies":
				out[k] = []any{}
			case "headers":
				out[k] = sanitizeHeaderSlice(val)
			case "querystring":
				out[k] = sanitizeQuerySlice(val)
			case "url":
				if s, ok := val.(string); ok {
					out[k] = scrubURLQuery(s)
				} else {
					out[k] = sanitizeHARNode(val)
				}
			default:
				out[k] = sanitizeHARNode(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, elem := range v {
			out[i] = sanitizeHARNode(elem)
		}
		return out
	default:
		return node
	}
}

func sanitizeHeaderSlice(val any) any {
	arr, ok := val.([]any)
	if !ok {
		return sanitizeHARNode(val)
	}
	out := make([]any, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			out = append(out, sanitizeHARNode(item))
			continue
		}
		cp := make(map[string]any, len(m))
		name, _ := m["name"].(string)
		redact := sensitiveHeaders[strings.ToLower(strings.TrimSpace(name))]
		for k, mv := range m {
			if redact && strings.EqualFold(k, "value") {
				cp[k] = redactedValue
			} else {
				cp[k] = sanitizeHARNode(mv)
			}
		}
		out = append(out, cp)
	}
	return out
}

func sanitizeQuerySlice(val any) any {
	arr, ok := val.([]any)
	if !ok {
		return sanitizeHARNode(val)
	}
	out := make([]any, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			out = append(out, sanitizeHARNode(item))
			continue
		}
		cp := make(map[string]any, len(m))
		name, _ := m["name"].(string)
		redact := sensitiveQueryKeys[strings.ToLower(strings.TrimSpace(name))]
		for k, mv := range m {
			if redact && strings.EqualFold(k, "value") {
				cp[k] = redactedValue
			} else {
				cp[k] = sanitizeHARNode(mv)
			}
		}
		out = append(out, cp)
	}
	return out
}

func scrubURLQuery(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return raw
	}
	q := u.Query()
	changed := false
	for k := range q {
		if sensitiveQueryKeys[strings.ToLower(strings.TrimSpace(k))] {
			q.Set(k, redactedValue)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = q.Encode()
	return u.String()
}
