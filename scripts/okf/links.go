package main

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
)

func normalizeRefLabel(label string) string {
	return strings.ToLower(strings.Join(strings.Fields(label), " "))
}

func checkMarkdownLinks(bundleAbs, rel, body string, errf func(code, rel, msg string)) (targets []string, checked int) {
	noFences := stripCodeFenceBlocks(body)
	defs := make(map[string]string)
	var defOrder []string
	for _, m := range mdRefDefPattern.FindAllStringSubmatch(noFences, -1) {
		norm := normalizeRefLabel(m[1])
		dest := m[2]
		if dest == "" {
			dest = m[3]
		}
		if norm == "" || dest == "" {
			continue
		}
		if _, exists := defs[norm]; !exists {
			defs[norm] = dest
			defOrder = append(defOrder, norm)
		}
	}

	withoutDefs := mdRefDefPattern.ReplaceAllString(noFences, "")
	stripped := stripInlineCodeSpans(withoutDefs)
	seen := make(map[string]bool)
	validateTarget := func(target string, emitErr bool) {
		if strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") {
			return
		}
		checked++
		if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
			if emitErr && !isValidHTTPURL(target) {
				errf("E7", rel, fmt.Sprintf("external link '%s' is not a valid URL", target))
			}
			return
		}
		pathPart, _, _ := strings.Cut(target, "#")
		if !strings.HasPrefix(pathPart, "/") {
			if emitErr {
				errf("E7", rel, fmt.Sprintf("relative/shorthand link '%s' is not allowed; use bundle-absolute path '/...' from okf root", pathPart))
			}
			return
		}
		if strings.Contains(pathPart, "..") {
			if emitErr {
				errf("E7", rel, fmt.Sprintf("link '%s' must not contain '..'", pathPart))
			}
			return
		}
		fullTarget := filepath.Join(bundleAbs, filepath.FromSlash(pathPart))
		if !isRegularFile(fullTarget) || !isWithinDirResolved(bundleAbs, fullTarget) {
			if emitErr {
				errf("E7", rel, fmt.Sprintf("bundle-absolute link %s does not resolve", pathPart))
			}
			return
		}
		relTarget := strings.TrimPrefix(pathPart, "/")
		if !seen[relTarget] {
			seen[relTarget] = true
			targets = append(targets, relTarget)
		}
	}

	for _, m := range mdLinkPattern.FindAllStringSubmatch(stripped, -1) {
		target := m[1]
		if target == "" {
			target = m[2]
		}
		validateTarget(target, true)
	}

	if len(defs) > 0 {
		checkedDefs := make(map[string]bool, len(defs))
		withoutInline := mdLinkPattern.ReplaceAllString(stripped, "")
		for _, m := range mdRefLinkPattern.FindAllStringSubmatch(withoutInline, -1) {
			rawLabel := m[1]
			if strings.Contains(m[0], "][") && !strings.HasSuffix(m[0], "[]") {
				rawLabel = m[2]
			}
			norm := normalizeRefLabel(rawLabel)
			if dest, ok := defs[norm]; ok {
				validateTarget(dest, !checkedDefs[norm])
				checkedDefs[norm] = true
			}
		}
		for _, norm := range defOrder {
			if !checkedDefs[norm] {
				validateTarget(defs[norm], true)
			}
		}
	}
	return targets, checked
}

// validateDisclosureHops enforces the 3-hop progressive-disclosure rule from /index.md
// for JIT agent operational lookup:
//  1. Structural index depth: each directory level adds one index hop (/index.md -> /dir/index.md -> ... -> concept),
//     so a concept path may have at most maxDisclosureHops segments.
//  2. Index-tree reachability: BFS shortest path from root index.md expanding only index.md files
//     must reach every concept in <= maxDisclosureHops hops.
func validateDisclosureHops(conceptRels []string, linkGraph map[string][]string, rep *bundleReport, errf func(code, rel, msg string)) {
	dist := make(map[string]int, len(linkGraph))
	if _, hasRoot := linkGraph["index.md"]; hasRoot {
		dist["index.md"] = 0
		queue := []string{"index.md"}
		for len(queue) > 0 {
			curr := queue[0]
			queue = queue[1:]
			if filepath.Base(curr) != "index.md" {
				continue
			}
			nextDist := dist[curr] + 1
			for _, next := range linkGraph[curr] {
				if _, visited := dist[next]; !visited {
					dist[next] = nextDist
					queue = append(queue, next)
				}
			}
		}
	}

	for _, rel := range conceptRels {
		indexHops := strings.Count(rel, "/") + 1
		effectiveHops := indexHops
		if hops, reachable := dist[rel]; reachable && hops > effectiveHops {
			effectiveHops = hops
		}
		rep.HopCounts[effectiveHops]++
		if effectiveHops > rep.MaxHopDepth {
			rep.MaxHopDepth = effectiveHops
		}

		if indexHops > maxDisclosureHops {
			errf("E7", rel, fmt.Sprintf("concept is %d index hops from /index.md (exceeds %d-hop progressive-disclosure limit)", indexHops, maxDisclosureHops))
			continue
		}
		if hops, reachable := dist[rel]; !reachable {
			errf("E7", rel, "concept is not reachable from /index.md through markdown index links")
		} else if hops > maxDisclosureHops {
			errf("E7", rel, fmt.Sprintf("concept is %d index hops from /index.md (exceeds %d-hop progressive-disclosure limit)", hops, maxDisclosureHops))
		}
	}
}
func stripCodeFenceBlocks(md string) string {
	var buf bytes.Buffer
	inFence := false
	var fenceChar byte
	fenceLen := 0
	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if ch, n := leadingFenceRun(trimmed); n >= 3 {
				inFence = true
				fenceChar = ch
				fenceLen = n
				continue
			}
			buf.WriteString(line)
			buf.WriteByte('\n')
			continue
		}
		if isClosingFence(trimmed, fenceChar, fenceLen) {
			inFence = false
			fenceChar = 0
			fenceLen = 0
		}
	}
	return buf.String()
}

func stripInlineCodeSpans(md string) string {
	var buf bytes.Buffer
	for idx, line := range strings.Split(md, "\n") {
		if idx > 0 {
			buf.WriteByte('\n')
		}
		i := 0
		for i < len(line) {
			if line[i] != '`' {
				buf.WriteByte(line[i])
				i++
				continue
			}
			runLen := 0
			for i+runLen < len(line) && line[i+runLen] == '`' {
				runLen++
			}
			closeIdx := findClosingBacktickRun(line, i+runLen, runLen)
			if closeIdx < 0 {
				buf.WriteString(line[i : i+runLen])
				i += runLen
				continue
			}
			i = closeIdx + runLen
		}
	}
	return buf.String()
}

func findClosingBacktickRun(line string, start, wantLen int) int {
	for i := start; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		runLen := 0
		for i+runLen < len(line) && line[i+runLen] == '`' {
			runLen++
		}
		if runLen == wantLen {
			return i
		}
		i += runLen
	}
	return -1
}

func leadingFenceRun(s string) (byte, int) {
	if len(s) < 3 {
		return 0, 0
	}
	ch := s[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	return ch, n
}

func isClosingFence(s string, fenceChar byte, minLen int) bool {
	if len(s) < minLen {
		return false
	}
	n := 0
	for n < len(s) && s[n] == fenceChar {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.TrimSpace(s[n:]) == ""
}
