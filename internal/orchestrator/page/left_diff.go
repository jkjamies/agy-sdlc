package page

import "strings"

const (
	disclosureKindPatch   = "patch"
	patchDisclosurePrefix = disclosureKindPatch + "-"

	diffGitPrefix  = "diff --git "
	diffHunkPrefix = "@@"
	diffAddPrefix  = "+"
	diffDelPrefix  = "-"

	diffKindFile = "file"
	diffKindHunk = "hunk"
	diffKindAdd  = "add"
	diffKindDel  = "del"
)

type patchSummary struct {
	Files    int
	Added    int
	Deleted  int
	HasStats bool
}

func patchDisclosureKey(recordID string) string {
	id := strings.ToLower(strings.TrimSpace(recordID))
	if id == "" {
		return disclosureKindPatch
	}
	return patchDisclosurePrefix + id
}

func classifyDiffLine(line string, inHeader bool) (kind string, nextHeader bool) {
	switch {
	case strings.HasPrefix(line, diffGitPrefix):
		return diffKindFile, true
	case strings.HasPrefix(line, diffHunkPrefix):
		return diffKindHunk, false
	case inHeader:
		return diffKindFile, true
	case strings.HasPrefix(line, diffAddPrefix):
		return diffKindAdd, false
	case strings.HasPrefix(line, diffDelPrefix):
		return diffKindDel, false
	default:
		return "", false
	}
}

func summarizePatch(patch string) patchSummary {
	var s patchSummary
	header := false
	for l := range strings.SplitAfterSeq(patch, "\n") {
		if l == "" {
			continue
		}
		var kind string
		kind, header = classifyDiffLine(l, header)
		if strings.HasPrefix(l, diffGitPrefix) {
			s.Files++
		}
		switch kind {
		case diffKindAdd:
			s.Added++
		case diffKindDel:
			s.Deleted++
		}
	}
	s.HasStats = s.Files > 0 || s.Added > 0 || s.Deleted > 0
	return s
}

// diffLine is one line of a patch, and what kind of line it is: a file's
// header, a hunk's, one added or removed, or context, for "".
type diffLine struct{ Kind, Text string }

// diff splits a patch into its lines, each with its kind. A file's header
// runs from its diff --git line to its first hunk, so a removed line that
// starts "--" is still a removed line.
func diff(patch string) []diffLine {
	var lines []diffLine
	header := false
	for l := range strings.SplitAfterSeq(patch, "\n") {
		if l == "" {
			continue
		}
		var kind string
		kind, header = classifyDiffLine(l, header)
		lines = append(lines, diffLine{Kind: kind, Text: plain(l)})
	}
	return lines
}
