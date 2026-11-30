package main

import (
	"regexp"
	"strings"
)

// NOTE(go-adk):
// This file isolates the OKF v0.2 taxonomy, alias mappings, allowed frontmatter
// keys, enums, and progressive-disclosure limits so they can be shared directly
// with future Go ADK + A2A agents (for genai.Schema tool Enum constraints,
// query alias normalization via resolveTypeAlias, and automated doc-checkup
// workflows). If non-Go domains or external services later need to consume the
// taxonomy directly, these tables can be backed by an embedded taxonomy.yaml
// (via //go:embed) or exposed as an MCP resource without changing the Go API.

const (
	// maxDisclosureHops is the maximum number of progressive-disclosure hops
	// allowed from the bundle-root /index.md to any concept file.
	maxDisclosureHops = 3
)

// taxonomyCategory groups canonical OKF concept types by domain.
type taxonomyCategory struct {
	Name  string
	Types []string
}

var (
	slugPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	tagPattern         = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	customTypePattern  = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*(-[A-Z0-9][A-Za-z0-9]*)*$`)
	actorPattern       = regexp.MustCompile(`^(?:(?:human|agent|process):[A-Za-z0-9._-]+|[A-Za-z0-9._-]+/[A-Za-z0-9._:-]+)$`)
	mdDoubleQuoteTitle = `"(?:\\[^\n]|[^"\n\\])*(?:\n[ \t]*(?:\\[^\n]|[^"\n\\ \t])(?:\\[^\n]|[^"\n\\])*)*(?:\n[ \t]*)?"`
	mdSingleQuoteTitle = `'(?:\\[^\n]|[^'\n\\])*(?:\n[ \t]*(?:\\[^\n]|[^'\n\\ \t])(?:\\[^\n]|[^'\n\\])*)*(?:\n[ \t]*)?'`
	mdParenTitle       = `\((?:\\[^\n]|[^)\n\\])*(?:\n[ \t]*(?:\\[^\n]|[^)\n\\ \t])(?:\\[^\n]|[^)\n\\])*)*(?:\n[ \t]*)?\)`
	mdLinkTitle        = `(?:` + mdDoubleQuoteTitle + `|` + mdSingleQuoteTitle + `|` + mdParenTitle + `)`
	mdLinkDest         = `(?:<([^>\n]+)>|([^)\s<>]+))`
	mdLinkPattern      = regexp.MustCompile(`\]\([ \t]*(?:\n[ \t]*)?` + mdLinkDest + `(?:(?:[ \t]+|[ \t]*\n[ \t]*)` + mdLinkTitle + `)?[ \t]*(?:\n[ \t]*)?\)`)
	mdRefDefPattern    = regexp.MustCompile(`(?m)^[ ]{0,3}\[([^\n\]]+)\]:[ \t]*(?:\n[ \t]*)?` + mdLinkDest + `(?:(?:[ \t]+|[ \t]*\n[ \t]*)` + mdLinkTitle + `)?[ \t]*$`)
	mdRefLinkPattern   = regexp.MustCompile(`\[([^\n\]]+)\](?:\[([^\n\]]*)\])?`)
	logHeadingPattern  = regexp.MustCompile(`(?m)^## ([0-9]{4}-[0-9]{2}-[0-9]{2})(?:\s|$)`)
	h1HeadingPattern   = regexp.MustCompile(`(?m)^# (.+)$`)
	indexEntryPattern  = regexp.MustCompile(`(?m)^[ \t]*[*-][ \t]+\[[^\]]+\]\([ \t]*(/[^)\s#]+)(?:#[^)\s]*)?(?:[ \t]+(?:"(?:\\.|[^"\n\\])*"|'(?:\\.|[^'\n\\])*'|\((?:\\.|[^)\n\\])*\)))?[ \t]*\)(?:[ \t]+-[ \t]+(.+))?$`)

	taxonomyCategories = []taxonomyCategory{
		{
			Name:  "Architecture & governance",
			Types: []string{"Architecture", "Standard", "ADR", "RFC", "Decision", "Reference"},
		},
		{
			Name:  "Code & operations",
			Types: []string{"Service", "Module", "Package", "Component", "Workflow", "Agent", "API", "Runbook", "Tooling", "Script"},
		},
		{
			Name:  "Process & scaffolds",
			Types: []string{"Process", "Template"},
		},
		{
			Name:  "Product & design",
			Types: []string{"PRD", "Capability", "User-Journey", "Design-System", "Design-Spec"},
		},
		{
			Name:  "Stack & domain",
			Types: []string{"Platform", "Frontend", "Web", "Backend", "BFF", "Mobile", "Android", "iOS", "KMP", "CPP", "CSharp", "DotNet", "Go", "Java", "Python", "JavaScript", "TypeScript", "Data", "Infra"},
		},
	}

	canonicalTypes = buildCanonicalTypeSet(taxonomyCategories)

	// typeAliases maps high-frequency synonyms, abbreviations, and punctuation
	// variants (e.g. "c#", "c++", ".net") to their canonical OKF type.
	// Separator permutations ('-', '_', '.', '/', whitespace) are handled
	// automatically by normalizeTypeKey and normalizedTypeAliases below so
	// this map does not need to enumerate every separator combination.
	typeAliases = map[string]string{
		"platform-package":     "Package",
		"kotlin-multiplatform": "KMP",
		"c++":                  "CPP",
		"cplusplus":            "CPP",
		"c#":                   "CSharp",
		"c-sharp":              "CSharp",
		"cs":                   "CSharp",
		".net":                 "DotNet",
		"dot-net":              "DotNet",
		"dotnet-core":          "DotNet",
		"golang":               "Go",
		"jvm":                  "Java",
		"py":                   "Python",
		"python3":              "Python",
		"js":                   "JavaScript",
		"ecmascript":           "JavaScript",
		"node":                 "JavaScript",
		"nodejs":               "JavaScript",
		"ts":                   "TypeScript",
		"fe":                   "Frontend",
		"front-end":            "Frontend",
		"frontend-web":         "Web",
		"be":                   "Backend",
		"back-end":             "Backend",
		"backend-for-frontend": "BFF",
		"api-contract":         "API",
		"openapi":              "API",
		"grpc":                 "API",
		"protobuf":             "API",
		"proto":                "API",
		"graphql":              "API",
		"rest":                 "API",
		"ux-flow":              "Design-Spec",
		"figma":                "Design-Spec",
		"metric-spec":          "Capability",
		"bash":                 "Script",
		"sh":                   "Script",
		"zsh":                  "Script",
		"shell":                "Script",
		"powershell":           "Script",
		"ps1":                  "Script",
		"swift":                "iOS",
		"objc":                 "iOS",
		"objective-c":          "iOS",
		"swiftui":              "iOS",
		"jetpack-compose":      "Android",
		"react":                "Web",
		"nextjs":               "Web",
		"vue":                  "Web",
		"angular":              "Web",
		"html":                 "Web",
		"css":                  "Web",
		"terraform":            "Infra",
		"hcl":                  "Infra",
		"k8s":                  "Infra",
		"kubernetes":           "Infra",
		"helm":                 "Infra",
		"docker":               "Infra",
		"dockerfile":           "Infra",
		"cicd":                 "Infra",
		"github-actions":       "Infra",
		"sql":                  "Data",
		"bigquery":             "Data",
		"dbt":                  "Data",
		"spark":                "Data",
		"snowflake":            "Data",
	}

	normalizedTypeAliases = buildNormalizedAliasMap(typeAliases, canonicalTypes)

	allowedSensitivities = map[string]bool{
		"public":       true,
		"internal":     true,
		"confidential": true,
		"restricted":   true,
	}

	allowedRootIndexKeys = map[string]bool{
		"okf_version": true,
		"bundle":      true,
		"types":       true,
	}

	allowedConceptKeys = map[string]bool{
		"type":         true,
		"title":        true,
		"description":  true,
		"resource":     true,
		"tags":         true,
		"sensitivity":  true,
		"bundle":       true,
		"status":       true,
		"stale_after":  true,
		"generated":    true,
		"verified":     true,
		"sources":      true,
		"usage_window": true,
		"timestamp":    true, // caught by explicit E5 legacy check
	}

	allowedActorEventKeys = map[string]bool{
		"by": true,
		"at": true,
	}

	allowedSourceKeys = map[string]bool{
		"resource":      true,
		"id":            true,
		"title":         true,
		"author":        true,
		"usage_count":   true,
		"last_modified": true,
	}

	allowedUsageWindowKeys = map[string]bool{
		"from": true,
		"to":   true,
	}
)

func buildCanonicalTypeSet(categories []taxonomyCategory) map[string]bool {
	set := make(map[string]bool)
	for _, cat := range categories {
		for _, t := range cat.Types {
			set[t] = true
		}
	}
	return set
}

// normalizeTypeKey lowercases s and strips common word separators ('-', '_',
// '.', '/', and whitespace). This lets both resolveTypeAlias and
// validateConceptType match separator variations (e.g. "Next.js" / "next-js" /
// "next_js", "Kotlin Multiplatform" / "kotlin_multiplatform", "Type-Script" ->
// "TypeScript", "DesignSpec" -> "Design-Spec") without enumerating every
// punctuation permutation in typeAliases.
func normalizeTypeKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case '-', '_', '.', '/', ' ', '\t':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func buildNormalizedAliasMap(aliases map[string]string, canonical map[string]bool) map[string]string {
	canonNorm := make(map[string]bool, len(canonical))
	for c := range canonical {
		canonNorm[normalizeTypeKey(c)] = true
	}
	normMap := make(map[string]string, len(aliases))
	for k, v := range aliases {
		nk := normalizeTypeKey(k)
		if nk != "" && !canonNorm[nk] {
			normMap[nk] = v
		}
	}
	return normMap
}

// resolveTypeAlias checks whether raw matches a known alias (case-insensitive,
// then separator-insensitive via normalizeTypeKey) and returns the canonical
// type name when found.
func resolveTypeAlias(raw string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if canon, ok := typeAliases[lower]; ok {
		return canon, true
	}
	if canon, ok := normalizedTypeAliases[normalizeTypeKey(raw)]; ok {
		return canon, true
	}
	return "", false
}
