package publish

import (
	"path"
	"slices"
	"strings"
)

// MaxPRTemplates caps how many multi-template files are read from BaseSHA.
const MaxPRTemplates = 16

// MaxPRTemplateBytes caps the size of a single PR template read from BaseSHA.
const MaxPRTemplateBytes = 16 << 10

// PRTemplate represents one GitHub native pull request template discovered
// read-only from a repository's BaseSHA commit.
type PRTemplate struct {
	Path    string
	Name    string
	Content string
}

// MatchTemplatePaths filters a sorted list of repo-relative tree paths down to
// GitHub native PR templates (case-insensitive):
//   - multi-template directories: .github/PULL_REQUEST_TEMPLATE/*.md,
//     docs/PULL_REQUEST_TEMPLATE/*.md, PULL_REQUEST_TEMPLATE/*.md
//   - single default templates: .github/pull_request_template.md,
//     docs/pull_request_template.md, pull_request_template.md
//
// Results are deduplicated, sorted, and capped at MaxPRTemplates.
func MatchTemplatePaths(treeFiles []string) []string {
	var multi, single []string
	for _, raw := range treeFiles {
		p := strings.TrimPrefix(strings.TrimSpace(raw), "./")
		if p == "" || strings.Contains(p, "\\") || strings.HasPrefix(p, "/") {
			continue
		}
		lp := strings.ToLower(p)
		switch {
		case isSinglePRTemplate(lp):
			single = append(single, p)
		case isMultiPRTemplate(lp):
			multi = append(multi, p)
		}
	}
	slices.Sort(single)
	slices.Sort(multi)
	out := make([]string, 0, len(single)+len(multi))
	out = append(out, single...)
	out = append(out, multi...)
	if len(out) > MaxPRTemplates {
		out = out[:MaxPRTemplates]
	}
	return out
}

func isSinglePRTemplate(lp string) bool {
	return lp == ".github/pull_request_template.md" ||
		lp == "docs/pull_request_template.md" ||
		lp == "pull_request_template.md"
}

func isMultiPRTemplate(lp string) bool {
	if !strings.HasSuffix(lp, ".md") {
		return false
	}
	for _, prefix := range []string{
		".github/pull_request_template/",
		"docs/pull_request_template/",
		"pull_request_template/",
	} {
		if rest, ok := strings.CutPrefix(lp, prefix); ok && rest != "" && !strings.Contains(rest, "/") {
			return true
		}
	}
	return false
}

// SelectPRTemplate chooses the best matching PR template for ticketKind
// (triage kind such as "bugfix", "feature", "docs", "test", "deps", "refactor")
// with an optional repo-config override path or filename.
//
// When a repo has multiple templates and none matches ticketKind or a generic
// default name, it returns (PRTemplate{}, false) so publishing falls back to
// its built-in layout instead of forcing a mismatched template (such as a bug
// template on a feature PR).
func SelectPRTemplate(templates []PRTemplate, ticketKind, override string) (PRTemplate, bool) {
	if len(templates) == 0 {
		return PRTemplate{}, false
	}
	if ov := strings.TrimSpace(override); ov != "" {
		lov := strings.ToLower(strings.TrimPrefix(ov, "./"))
		for _, tpl := range templates {
			if strings.EqualFold(tpl.Path, lov) || strings.EqualFold(path.Base(tpl.Path), lov) || strings.EqualFold(tpl.Name, lov) {
				return tpl, true
			}
		}
		return PRTemplate{}, false
	}
	if len(templates) == 1 {
		return templates[0], true
	}

	kind := strings.ToLower(strings.TrimSpace(ticketKind))
	keywords := templateKeywordsForKind(kind)
	if len(keywords) > 0 {
		bestScore := 0
		var best PRTemplate
		for _, tpl := range templates {
			score := scoreTemplate(tpl, keywords)
			if score > bestScore {
				bestScore = score
				best = tpl
			}
		}
		if bestScore > 0 {
			return best, true
		}
	}

	// Fall back to a generic default template if present.
	for _, tpl := range templates {
		lp := strings.ToLower(tpl.Path)
		base := strings.ToLower(strings.TrimSuffix(path.Base(tpl.Path), ".md"))
		if isSinglePRTemplate(lp) || base == "default" || base == "general" || base == "standard" || base == "pull_request_template" {
			return tpl, true
		}
	}
	return PRTemplate{}, false
}

func templateKeywordsForKind(kind string) []string {
	switch kind {
	case "bugfix", "bug", "fix":
		return []string{"bug", "fix", "hotfix", "regression", "defect", "issue"}
	case "feature", "feat":
		return []string{"feature", "feat", "enhancement", "proposal", "new"}
	case "docs", "doc":
		return []string{"doc", "docs", "documentation", "readme"}
	case "test", "tests":
		return []string{"test", "testing", "qa", "spec"}
	case "deps", "dependency", "dependencies":
		return []string{"dep", "deps", "dependency", "dependencies", "bump", "upgrade", "renovate", "dependabot"}
	case "refactor", "chore":
		return []string{"refactor", "chore", "cleanup", "maintenance", "tech_debt", "tech-debt"}
	default:
		return nil
	}
}

func scoreTemplate(tpl PRTemplate, keywords []string) int {
	name := strings.ToLower(strings.TrimSuffix(path.Base(tpl.Path), ".md"))
	heading := firstMarkdownHeading(tpl.Content)
	score := 0
	for _, kw := range keywords {
		if containsWordToken(name, kw) {
			score += 3
		}
		if containsWordToken(heading, kw) {
			score += 1
		}
	}
	return score
}

func firstMarkdownHeading(content string) string {
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") {
			return strings.ToLower(strings.TrimSpace(strings.TrimLeft(t, "#")))
		}
	}
	return ""
}

func containsWordToken(s, kw string) bool {
	tokens := strings.FieldsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	return slices.Contains(tokens, kw)
}
