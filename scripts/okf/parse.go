package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type actorEvent struct {
	by string
	at string
}

func parseActorEvent(n *yaml.Node) (by, at string, ok bool) {
	if n == nil || n.Kind != yaml.MappingNode {
		return "", "", false
	}
	byNode, hasBy := lookupField(n, "by")
	atNode, hasAt := lookupField(n, "at")
	byVal, byOK := scalarString(byNode)
	atVal, atOK := scalarDateOrString(atNode)
	if !hasBy || !byOK || byVal == "" || !hasAt || !atOK || atVal == "" {
		return byVal, atVal, false
	}
	return byVal, atVal, true
}

func parseVerifiedEvents(rel string, n *yaml.Node, errf func(code, rel, msg string)) ([]actorEvent, bool) {
	if n == nil {
		return nil, false
	}
	switch n.Kind {
	case yaml.MappingNode:
		checkAllowedKeys("E4", rel, "verified", n, allowedActorEventKeys, errf)
		by, at, _ := parseActorEvent(n)
		return []actorEvent{{by: by, at: at}}, true
	case yaml.SequenceNode:
		if len(n.Content) == 0 {
			return nil, false
		}
		events := make([]actorEvent, 0, len(n.Content))
		for _, item := range n.Content {
			if item.Kind != yaml.MappingNode {
				events = append(events, actorEvent{})
				continue
			}
			checkAllowedKeys("E4", rel, "verified", item, allowedActorEventKeys, errf)
			by, at, _ := parseActorEvent(item)
			events = append(events, actorEvent{by: by, at: at})
		}
		return events, true
	default:
		return nil, false
	}
}

func checkAllowedKeys(code, rel, where string, mapping *yaml.Node, allowed map[string]bool, errf func(code, rel, msg string)) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k := mapping.Content[i].Value
		if !allowed[k] {
			if where == "frontmatter" || where == "root index.md" {
				errf(code, rel, fmt.Sprintf("unknown frontmatter key '%s'", k))
			} else {
				errf(code, rel, fmt.Sprintf("unknown key '%s' in %s", k, where))
			}
		}
	}
}

func isValidStringList(n *yaml.Node) bool {
	if n == nil || n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return false
	}
	for _, item := range n.Content {
		s, ok := scalarString(item)
		if !ok || s == "" {
			return false
		}
	}
	return true
}

func extractFrontmatter(content string) (frontmatter, body string, hasOpen, hasClose bool) {
	if !strings.HasPrefix(content, "---\n") {
		if content == "---" {
			return "", "", true, false
		}
		return "", content, false, false
	}
	rest := content[4:]
	if strings.HasPrefix(rest, "---\n") {
		return "", rest[4:], true, true
	}
	if rest == "---" {
		return "", "", true, true
	}
	if idx := strings.Index(rest, "\n---\n"); idx >= 0 {
		return rest[:idx], rest[idx+5:], true, true
	}
	if strings.HasSuffix(rest, "\n---") {
		idx := len(rest) - 4
		return rest[:idx], "", true, true
	}
	return "", content, true, false
}

func parseYAMLMapping(fm string) (*yaml.Node, error) {
	dec := yaml.NewDecoder(strings.NewReader(fm))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("frontmatter must be a YAML mapping")
		}
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("frontmatter must contain a single YAML document")
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("frontmatter must be a YAML mapping")
	}
	if dupKey := findDuplicateKey(doc.Content[0]); dupKey != "" {
		return nil, fmt.Errorf("duplicate YAML key '%s'", dupKey)
	}
	return doc.Content[0], nil
}

func findDuplicateKey(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	if n.Kind == yaml.MappingNode {
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			if seen[k] {
				return k
			}
			seen[k] = true
			if dup := findDuplicateKey(n.Content[i+1]); dup != "" {
				return dup
			}
		}
		return ""
	}
	for _, child := range n.Content {
		if dup := findDuplicateKey(child); dup != "" {
			return dup
		}
	}
	return ""
}

func lookupField(mapping *yaml.Node, key string) (*yaml.Node, bool) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil, false
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1], true
		}
	}
	return nil, false
}

func scalarString(n *yaml.Node) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", false
	}
	return strings.TrimSpace(n.Value), true
}

func scalarDateOrString(n *yaml.Node) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || (n.Tag != "!!str" && n.Tag != "!!timestamp") {
		return "", false
	}
	return strings.TrimSpace(n.Value), true
}

func isNonNegativeIntScalar(n *yaml.Node) bool {
	if n == nil || n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
		return false
	}
	v, err := strconv.Atoi(strings.TrimSpace(n.Value))
	return err == nil && v >= 0
}

func isValidHTTPURL(raw string) bool {
	if strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func isValidISODate(s string) bool {
	if len(s) != 10 {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func isValidISOTimestamp(s string) bool {
	if isValidISODate(s) {
		return true
	}
	if len(s) != 20 {
		return false
	}
	_, err := time.Parse("2006-01-02T15:04:05Z", s)
	return err == nil
}

func parseISOTimeStart(s string) (time.Time, error) {
	if len(s) == 10 {
		return time.Parse("2006-01-02", s)
	}
	return time.Parse("2006-01-02T15:04:05Z", s)
}

func parseISOTimeEnd(s string) (time.Time, error) {
	if len(s) == 10 {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			return time.Time{}, err
		}
		return t.Add(23*time.Hour + 59*time.Minute + 59*time.Second), nil
	}
	return time.Parse("2006-01-02T15:04:05Z", s)
}
func collectBundlePaths(bundleAbs string) (dirs, files, badSymlinks []string, err error) {
	err = filepath.WalkDir(bundleAbs, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.Type()&fs.ModeSymlink != 0 {
			if strings.HasSuffix(d.Name(), ".md") && isRegularFile(p) {
				files = append(files, p)
				return nil
			}
			badSymlinks = append(badSymlinks, p)
			return nil
		}
		if d.IsDir() {
			if p != bundleAbs && d.Name() == ".git" {
				return filepath.SkipDir
			}
			dirs = append(dirs, p)
			return nil
		}
		if strings.HasSuffix(d.Name(), ".md") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	sort.Strings(dirs)
	sort.Strings(files)
	sort.Strings(badSymlinks)
	return dirs, files, badSymlinks, nil
}
func normalizeNewlines(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func relSlash(base, target string) string {
	r, err := filepath.Rel(base, target)
	if err != nil {
		return filepath.ToSlash(target)
	}
	return filepath.ToSlash(r)
}

func isWithinDir(baseDir, target string) bool {
	baseClean := filepath.Clean(baseDir)
	targetClean := filepath.Clean(target)
	return targetClean == baseClean || strings.HasPrefix(targetClean, baseClean+string(filepath.Separator))
}

func isWithinDirResolved(baseDir, target string) bool {
	if !isWithinDir(baseDir, target) {
		return false
	}
	realBase, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return false
	}
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return false
	}
	return isWithinDir(realBase, realTarget)
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func isRegularFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}
