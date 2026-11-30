// Binary okf-validate checks an Open Knowledge Format (OKF v0.2) bundle for
// structural and Knowledge Catalog conformance.
//
// Rules enforced (strict pass/fail):
//   - E1: All non-reserved .md files have a closed, valid YAML frontmatter mapping with no duplicate or unknown keys
//   - E2: All concept frontmatter has a valid canonical or root-declared 'type' field (with alias detection)
//   - E3: Reserved files (index.md, log.md) and directory indexes follow structure, custom-type, and reverse-chronological rules
//   - E4: House-required frontmatter fields (title, description, kebab-case tags, sensitivity, bundle, generated, verified >= generated; no legacy timestamp)
//   - E5: Provenance (sources[], usage_window) and concept 'resource' paths resolve and have valid types
//   - E6: Lifecycle 'status' (draft|stable|deprecated), diff-based freshness (--diff-base / --changed-files), and 'stale_after' future date
//   - E7: Progressive disclosure sync (# H1 == title except Template, parent index.md listing & description match, <= 3 hops from /index.md) and all links resolve
//   - E8: Bundle boundary & isolation (concepts remain self-contained within the OKF root and do not depend on external agent skills)
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	colorRed     = "\033[0;31m"
	colorGreen   = "\033[0;32m"
	colorYellow  = "\033[0;33m"
	colorBlue    = "\033[0;34m"
	colorMagenta = "\033[0;35m"
	colorCyan    = "\033[0;36m"
	colorBold    = "\033[1m"
	colorDim     = "\033[2m"
	colorReset   = "\033[0m"
)

// validateOptions configures optional diff-aware freshness checks for a bundle run.
type validateOptions struct {
	diffBase     string
	changedFiles []string
}

type diffFileState struct {
	added              bool
	hasBaseInfo        bool
	baseHasVerified    bool
	baseLatestVerTime  time.Time
	baseLatestVerAtStr string
	minDate            string
}

// bundleReport holds validation counters and error count for a bundle run.
type bundleReport struct {
	Errors               int
	RuleErrors           map[string]int
	TotalFiles           int
	Concepts             int
	IndexFiles           int
	LogEntries           int
	MaxHopDepth          int
	HopCounts            map[int]int
	LayerCounts          map[string]int
	TypeCounts           map[string]int
	UniqueTags           map[string]bool
	SensitivityCounts    map[string]int
	GeneratedActors      map[string]int
	WithGenerated        int
	WithVerified         int
	HumanVerified        int
	MachineVerified      int
	WithResource         int
	WithSources          int
	SourceEntries        int
	ExternalSources      int
	InternalSources      int
	WithStatus           int
	StableCount          int
	StaleCount           int
	DeprecatedCount      int
	DraftCount           int
	VerifiedCurrentCount int
	PendingReverifyCount int
	DiffMode             bool
	DiffConceptsChecked  int
	LinksChecked         int
	RootBundle           string
	CustomTypes          map[string]int
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flagSet := flag.NewFlagSet("okf-validate", flag.ContinueOnError)
	flagSet.SetOutput(stderr)
	var diffBase string
	var changedFiles string
	flagSet.StringVar(&diffBase, "diff-base", "", "Git base ref/SHA to diff the OKF bundle against for E6 freshness validation")
	flagSet.StringVar(&changedFiles, "changed-files", "", "Comma- or newline-separated list of changed files for E6 freshness validation")
	if err := flagSet.Parse(reorderArgsForFlags(args)); err != nil {
		return 1
	}

	opts := validateOptions{
		diffBase:     strings.TrimSpace(diffBase),
		changedFiles: splitChangedFilesArg(changedFiles),
	}
	bundleArgs := flagSet.Args()
	if len(bundleArgs) == 0 {
		bundleArgs = []string{""}
	}

	exitCode := 0
	for i, bundleArg := range bundleArgs {
		if i > 0 {
			writeln(stdout, "")
		}
		bundlePath, displayPath, err := resolveBundlePath(bundleArg)
		if err != nil {
			writef(stderr, "%sError: %v%s\n", colorRed, err, colorReset)
			exitCode = 1
			continue
		}
		rep, err := validateBundleWithOptions(bundlePath, displayPath, time.Now().UTC(), opts, stdout)
		if err != nil {
			writef(stderr, "%sError: %v%s\n", colorRed, err, colorReset)
			exitCode = 1
			continue
		}
		if rep.Errors > 0 {
			exitCode = 1
		}
	}
	return exitCode
}

func reorderArgsForFlags(args []string) []string {
	var flagArgs, posArgs []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if a == "--diff-base" || a == "-diff-base" || a == "--changed-files" || a == "-changed-files" {
			flagArgs = append(flagArgs, a)
			if i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			continue
		}
		posArgs = append(posArgs, a)
	}
	if len(posArgs) > 0 {
		flagArgs = append(flagArgs, "--")
	}
	return append(flagArgs, posArgs...)
}

func resolveBundlePath(arg string) (bundleAbs, display string, err error) {
	baseDir, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	baseClean := filepath.Clean(baseDir)

	raw := strings.TrimSpace(arg)
	var relOrAbs string
	if raw != "" {
		cleaned := filepath.Clean(raw)
		relOrAbs = cleaned
		display = filepath.ToSlash(cleaned)
	} else {
		c1 := filepath.Join(baseClean, "okf")
		c2 := filepath.Clean(filepath.Join(baseClean, "..", "okf"))
		c3 := filepath.Clean(filepath.Join(baseClean, "..", "..", "okf"))
		switch {
		case isDir(c1):
			relOrAbs = c1
			display = "okf"
		case c2 != baseClean && isDir(c2):
			relOrAbs = c2
			display = "../okf"
		case c3 != baseClean && isDir(c3):
			relOrAbs = c3
			display = "okf"
		default:
			relOrAbs = baseClean
			display = "."
		}
	}

	absPath := relOrAbs
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(baseClean, absPath)
	}
	absPath = filepath.Clean(absPath)
	if !isDir(absPath) {
		return "", display, fmt.Errorf("'%s' is not a directory", display)
	}
	return absPath, display, nil
}

func resolveRepoRoot(bundleAbs string) string {
	tempRoot := filepath.Clean(os.TempDir())
	for dir := filepath.Clean(bundleAbs); ; {
		if dir == tempRoot {
			break
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Dir(bundleAbs)
}

func validateBundle(bundleAbs, displayPath string, now time.Time, out io.Writer) (bundleReport, error) {
	return validateBundleWithOptions(bundleAbs, displayPath, now, validateOptions{}, out)
}

func validateBundleWithOptions(bundleAbs, displayPath string, now time.Time, opts validateOptions, out io.Writer) (bundleReport, error) {
	rep := bundleReport{
		RuleErrors:        make(map[string]int),
		HopCounts:         make(map[int]int),
		LayerCounts:       make(map[string]int),
		TypeCounts:        make(map[string]int),
		UniqueTags:        make(map[string]bool),
		SensitivityCounts: make(map[string]int),
		GeneratedActors:   make(map[string]int),
		CustomTypes:       make(map[string]int),
	}
	bundleAbs = filepath.Clean(bundleAbs)
	if displayPath == "" {
		displayPath = bundleAbs
	}
	resolvedBundle, rerr := filepath.EvalSymlinks(bundleAbs)
	if rerr != nil || !isDir(resolvedBundle) {
		return rep, fmt.Errorf("'%s' is not a directory", displayPath)
	}
	bundleAbs = resolvedBundle
	repoRoot := resolveRepoRoot(bundleAbs)
	nowDate := now.UTC().Format("2006-01-02")

	diffStates, diffActive, err := collectDiffStates(bundleAbs, repoRoot, displayPath, nowDate, opts)
	if err != nil {
		return rep, err
	}
	rep.DiffMode = diffActive

	writef(out, "%s%s╭──────────────────────────────────────────────────────────────────────────────╮%s\n", colorBold, colorCyan, colorReset)
	writef(out, "%s%s│%s  📦 %sOKF Bundle Validator%s  %s·%s  Spec version: %sv0.2%s %s(strict pass/fail)%s          %s%s│%s\n",
		colorBold, colorCyan, colorReset,
		colorBold, colorReset,
		colorDim, colorReset,
		colorCyan, colorReset,
		colorDim, colorReset,
		colorBold, colorCyan, colorReset)
	writef(out, "%s%s╰──────────────────────────────────────────────────────────────────────────────╯%s\n", colorBold, colorCyan, colorReset)
	writef(out, "  %sValidating OKF bundle:%s %s%s%s\n", colorDim, colorReset, colorBold, displayPath, colorReset)
	writef(out, "%s────────────────────────────────────────────────────────────────────────────────%s\n", colorDim, colorReset)

	errf := func(code, rel, msg string) {
		writef(out, "  %s✗ %s: %s — %s%s\n", colorRed, code, rel, msg, colorReset)
		rep.Errors++
		rep.RuleErrors[code]++
	}

	// Pre-read canonical bundle slug and custom types from root index.md frontmatter if valid.
	var customTypeOrder []string
	rootIndexPath := filepath.Join(bundleAbs, "index.md")
	if b, err := os.ReadFile(rootIndexPath); err == nil {
		if fmText, _, hasOpen, hasClose := extractFrontmatter(normalizeNewlines(string(b))); hasOpen && hasClose {
			if rootMap, perr := parseYAMLMapping(fmText); perr == nil {
				if bNode, ok := lookupField(rootMap, "bundle"); ok {
					if slug, ok := scalarString(bNode); ok && slugPattern.MatchString(slug) {
						rep.RootBundle = slug
					}
				}
				customTypeOrder = parseRootCustomTypes(rootMap, rep.CustomTypes, errf)
			}
		}
	}

	dirs, mdFiles, badSymlinks, err := collectBundlePaths(bundleAbs)
	if err != nil {
		return rep, err
	}
	for _, sym := range badSymlinks {
		errf("E8", relSlash(bundleAbs, sym), "directory or non-markdown symlink is not allowed in OKF bundle")
	}

	// Parse index.md files once per directory for progressive-disclosure checks.
	dirIndexMap := make(map[string]parsedIndex, len(dirs))

	// E3 & E7: Directory index existence and parent directory index links.
	for _, dir := range dirs {
		indexFile := filepath.Join(dir, "index.md")
		relDir := relSlash(bundleAbs, dir)
		indexLabel := "index.md"
		if relDir != "." {
			indexLabel = relDir + "/index.md"
		}
		if !isRegularFile(indexFile) || !isWithinDirResolved(bundleAbs, indexFile) {
			errf("E3", indexLabel, "missing index.md in directory")
		} else if idxBytes, rerr := os.ReadFile(indexFile); rerr == nil {
			pIdx := parseIndexEntries(normalizeNewlines(string(idxBytes)))
			for _, dupPath := range pIdx.duplicates {
				errf("E7", indexLabel, fmt.Sprintf("duplicate index entry for '%s'", dupPath))
			}
			dirIndexMap[dir] = pIdx
		}
		if dir != bundleAbs {
			parentDir := filepath.Dir(dir)
			relSub := relSlash(bundleAbs, dir)
			if parentIdx, hasParentIdx := dirIndexMap[parentDir]; hasParentIdx {
				wantPath := "/" + relSub + "/index.md"
				if _, listed := parentIdx.descriptions[wantPath]; !listed {
					relParent := relSlash(bundleAbs, parentDir)
					parentLabel := "index.md"
					if relParent != "." {
						parentLabel = relParent + "/index.md"
					}
					errf("E7", relSub+"/index.md", fmt.Sprintf("subdirectory not linked as '/%s/index.md' in %s", relSub, parentLabel))
				}
			}
		}
	}

	// Validate each markdown file in sorted order.
	linkGraph := make(map[string][]string, len(mdFiles))
	var conceptRels []string
	for _, file := range mdFiles {
		rep.TotalFiles++
		rel := relSlash(bundleAbs, file)
		base := filepath.Base(file)
		dir := filepath.Dir(file)

		if !isWithinDirResolved(bundleAbs, file) {
			errf("E8", rel, "bundle file resolves outside the OKF root directory")
			continue
		}

		rawBytes, rerr := os.ReadFile(file)
		if rerr != nil {
			return rep, rerr
		}
		content := normalizeNewlines(string(rawBytes))
		fmText, bodyText, hasOpen, hasClose := extractFrontmatter(content)
		bodyForLinks := content
		if hasOpen && hasClose {
			bodyForLinks = bodyText
		}

		// E7: Check markdown links in every .md file (ignoring fenced/inline code).
		targets, checkedLinks := checkMarkdownLinks(bundleAbs, rel, bodyForLinks, errf)
		linkGraph[rel] = targets
		rep.LinksChecked += checkedLinks

		// E8: Bundle files must not reference .agents/skills (except tooling/skills.md).
		checkConceptSkillBoundary(rel, content, errf)

		// Reserved files: index.md and log.md.
		if base == "index.md" || base == "log.md" {
			if base == "index.md" {
				rep.IndexFiles++
			}
			validateReservedFile(rel, base, content, fmText, hasOpen, hasClose, &rep, errf)
			continue
		}

		rep.Concepts++
		conceptRels = append(conceptRels, rel)
		layer, _, hasSlash := strings.Cut(rel, "/")
		if !hasSlash {
			layer = "root"
		}
		rep.LayerCounts[layer]++

		// E7: Every concept must be listed in its directory's index.md using its bundle-absolute path.
		relDir := relSlash(bundleAbs, dir)
		dirLabel := "index.md"
		if relDir != "." {
			dirLabel = relDir + "/index.md"
		}
		pIdx, hasIdx := dirIndexMap[dir]
		if hasIdx {
			wantPath := "/" + rel
			if _, listed := pIdx.descriptions[wantPath]; !listed {
				errf("E7", rel, fmt.Sprintf("concept not listed as '/%s' in %s", rel, dirLabel))
			}
		}

		// E1: Closed, valid YAML frontmatter block with no duplicate keys.
		if !hasOpen {
			errf("E1", rel, "no YAML frontmatter")
			continue
		}
		if !hasClose {
			errf("E1", rel, "YAML frontmatter block not closed")
			continue
		}
		fmMap, perr := parseYAMLMapping(fmText)
		if perr != nil {
			errf("E1", rel, fmt.Sprintf("invalid YAML frontmatter: %v", perr))
			continue
		}

		validateConceptFrontmatter(rel, fmMap, bodyText, dirLabel, pIdx, hasIdx, bundleAbs, repoRoot, now, nowDate, diffStates, &rep, errf)
	}

	// E7: Enforce the 3-hop progressive-disclosure rule from /index.md.
	validateDisclosureHops(conceptRels, linkGraph, &rep, errf)

	// E3: Every custom type declared in root index.md must be used by at least one concept.
	for _, ct := range customTypeOrder {
		if rep.CustomTypes[ct] == 0 {
			errf("E3", "index.md", fmt.Sprintf("custom type '%s' declared in root index.md is unused by any concept", ct))
		}
	}

	printSummary(out, rep)
	return rep, nil
}

type parsedIndex struct {
	descriptions map[string]string
	duplicates   []string
}

func parseIndexEntries(content string) parsedIndex {
	_, body, hasOpen, hasClose := extractFrontmatter(content)
	if !hasOpen || !hasClose {
		body = content
	}
	stripped := stripCodeFenceBlocks(body)
	matches := indexEntryPattern.FindAllStringSubmatch(stripped, -1)
	res := parsedIndex{
		descriptions: make(map[string]string, len(matches)),
	}
	seenDup := make(map[string]bool)
	for _, m := range matches {
		path := m[1]
		desc := strings.TrimSpace(m[2])
		if _, exists := res.descriptions[path]; exists {
			if !seenDup[path] {
				res.duplicates = append(res.duplicates, path)
				seenDup[path] = true
			}
			continue
		}
		res.descriptions[path] = desc
	}
	return res
}

func parseRootCustomTypes(rootMap *yaml.Node, customTypes map[string]int, errf func(code, rel, msg string)) []string {
	typesNode, hasTypes := lookupField(rootMap, "types")
	if !hasTypes {
		return nil
	}
	if typesNode.Kind != yaml.SequenceNode || len(typesNode.Content) == 0 {
		errf("E3", "index.md", "root index.md 'types' must be a non-empty list of custom type names")
		return nil
	}
	canonicalNorm := make(map[string]string, len(canonicalTypes))
	for k := range canonicalTypes {
		canonicalNorm[normalizeTypeKey(k)] = k
	}
	seenLower := make(map[string]string, len(typesNode.Content))
	var order []string
	for _, item := range typesNode.Content {
		val, ok := scalarString(item)
		if !ok || val == "" {
			errf("E3", "index.md", "root index.md 'types' entries must be non-empty strings")
			continue
		}
		if !customTypePattern.MatchString(val) {
			errf("E3", "index.md", fmt.Sprintf("custom type '%s' must match Title-Case or Hyphenated-Title-Case format (^[A-Z][A-Za-z0-9]*(-[A-Z0-9][A-Za-z0-9]*)*$)", val))
			continue
		}
		lower := strings.ToLower(val)
		if canon, isAlias := resolveTypeAlias(val); isAlias {
			errf("E3", "index.md", fmt.Sprintf("custom type '%s' collides with alias for canonical type '%s'", val, canon))
			continue
		}
		if canon, isCanon := canonicalNorm[normalizeTypeKey(val)]; isCanon {
			errf("E3", "index.md", fmt.Sprintf("custom type '%s' duplicates built-in canonical type '%s'", val, canon))
			continue
		}
		if prev, dup := seenLower[lower]; dup {
			errf("E3", "index.md", fmt.Sprintf("duplicate custom type '%s' (already declared as '%s')", val, prev))
			continue
		}
		seenLower[lower] = val
		customTypes[val] = 0
		order = append(order, val)
	}
	return order
}

func validateReservedFile(rel, base, content, fmText string, hasOpen, hasClose bool, rep *bundleReport, errf func(code, rel, msg string)) {
	if base == "index.md" {
		if rel == "index.md" {
			if !hasOpen || !hasClose {
				errf("E3", rel, "bundle-root index.md missing YAML frontmatter for okf_version and bundle")
				return
			}
			fmMap, err := parseYAMLMapping(fmText)
			if err != nil {
				errf("E3", rel, fmt.Sprintf("bundle-root index.md has invalid YAML frontmatter: %v", err))
				return
			}
			checkAllowedKeys("E3", rel, "root index.md", fmMap, allowedRootIndexKeys, errf)
			verNode, hasVer := lookupField(fmMap, "okf_version")
			verStr, verOK := scalarString(verNode)
			if !hasVer || !verOK || verStr != "0.2" {
				errf("E3", rel, `bundle-root index.md must declare okf_version: "0.2"`)
			}
			bNode, hasBundle := lookupField(fmMap, "bundle")
			bundleStr, bundleOK := scalarString(bNode)
			if !hasBundle || !bundleOK || bundleStr == "" {
				errf("E3", rel, "bundle-root index.md must declare non-empty 'bundle'")
			} else if !slugPattern.MatchString(bundleStr) {
				errf("E3", rel, fmt.Sprintf("bundle '%s' must match slug format ^[a-z0-9][a-z0-9_-]*$ for Knowledge Catalog", bundleStr))
			}
			return
		}
		if hasOpen {
			errf("E3", rel, "subdirectory index.md should not have frontmatter")
		}
		return
	}

	if base == "log.md" {
		if rel != "log.md" {
			errf("E3", rel, "reserved file log.md is only allowed at the bundle root")
			return
		}
		if hasOpen {
			errf("E3", rel, "log.md should not have frontmatter")
		}
		strippedLog := stripCodeFenceBlocks(content)
		matches := logHeadingPattern.FindAllStringSubmatch(strippedLog, -1)
		rep.LogEntries = len(matches)
		if len(matches) == 0 {
			errf("E3", rel, "log.md has no ISO 8601 date headings")
			return
		}
		prevDate := ""
		for _, m := range matches {
			d := m[1]
			if !isValidISODate(d) {
				errf("E3", rel, fmt.Sprintf("log.md date heading '%s' is not a valid YYYY-MM-DD calendar date", d))
				continue
			}
			if prevDate != "" && d > prevDate {
				errf("E3", rel, fmt.Sprintf("log.md date heading '%s' is out of reverse-chronological order (follows '%s')", d, prevDate))
			}
			prevDate = d
		}
	}
}

func checkConceptSkillBoundary(rel, content string, errf func(code, rel, msg string)) {
	if rel == "tooling/skills.md" {
		return
	}
	if strings.Contains(content, ".agents/skills") {
		errf("E8", rel, "bundle file references '.agents/skills' (skills cite the bundle one-way; only tooling/skills.md may reference .agents/skills)")
	}
}

func validateConceptFrontmatter(rel string, fmMap *yaml.Node, bodyText, dirLabel string, pIdx parsedIndex, hasIdx bool, bundleAbs, repoRoot string, now time.Time, nowDate string, diffStates map[string]diffFileState, rep *bundleReport, errf func(code, rel, msg string)) {
	// E1: Reject unknown top-level frontmatter keys.
	checkAllowedKeys("E1", rel, "frontmatter", fmMap, allowedConceptKeys, errf)

	// E2: Non-empty scalar 'type' field from canonical taxonomy or root custom types.
	typeNode, hasType := lookupField(fmMap, "type")
	typeVal, typeOK := scalarString(typeNode)
	if !hasType || !typeOK || typeVal == "" {
		errf("E2", rel, "missing or empty 'type' field")
		return
	}
	validateConceptType(rel, typeVal, rep, errf)

	// E4: House-required scalar fields: title, description, sensitivity, bundle.
	var titleVal, descVal string
	for _, field := range []string{"title", "description", "sensitivity", "bundle"} {
		n, exists := lookupField(fmMap, field)
		val, ok := scalarString(n)
		if !exists || !ok || val == "" {
			errf("E4", rel, fmt.Sprintf("missing or empty required '%s' field", field))
			continue
		}
		switch field {
		case "title":
			titleVal = val
		case "description":
			descVal = val
		}
	}

	// E7: Progressive disclosure sync: concept # H1 matches title (except type: Template),
	// and directory index.md entry description matches frontmatter description.
	if titleVal != "" && typeVal != "Template" {
		strippedBody := stripCodeFenceBlocks(bodyText)
		if m := h1HeadingPattern.FindStringSubmatch(strippedBody); len(m) < 2 {
			errf("E7", rel, fmt.Sprintf("concept body missing '# %s' H1 heading", titleVal))
		} else if h1 := strings.TrimSpace(m[1]); h1 != titleVal {
			errf("E7", rel, fmt.Sprintf("concept H1 '%s' does not match frontmatter title '%s'", h1, titleVal))
		}
	}
	if descVal != "" && hasIdx {
		if idxDesc, listed := pIdx.descriptions["/"+rel]; listed {
			if idxDesc == "" {
				errf("E7", rel, fmt.Sprintf("index entry in %s is missing '- <description>'", dirLabel))
			} else if idxDesc != descVal {
				errf("E7", rel, fmt.Sprintf("description in %s ('%s') does not match frontmatter description ('%s')", dirLabel, idxDesc, descVal))
			}
		}
	}

	// E4: Required non-empty 'tags' sequence of unique lowercase kebab-case strings.
	tagsNode, hasTags := lookupField(fmMap, "tags")
	if !hasTags || !isValidStringList(tagsNode) {
		errf("E4", rel, "missing or empty required 'tags' field")
	} else {
		seenTags := make(map[string]bool, len(tagsNode.Content))
		for _, item := range tagsNode.Content {
			tag, _ := scalarString(item)
			if !tagPattern.MatchString(tag) {
				errf("E4", rel, fmt.Sprintf("tag '%s' must be lowercase kebab-case (^[a-z0-9]+(-[a-z0-9]+)*$)", tag))
			} else {
				rep.UniqueTags[tag] = true
			}
			if seenTags[tag] {
				errf("E4", rel, fmt.Sprintf("duplicate tag '%s'", tag))
			}
			seenTags[tag] = true
		}
	}

	// E4: Validate 'bundle' slug and match against root index.md.
	if bNode, hasBundle := lookupField(fmMap, "bundle"); hasBundle {
		if bundleVal, ok := scalarString(bNode); ok && bundleVal != "" {
			if !slugPattern.MatchString(bundleVal) {
				errf("E4", rel, fmt.Sprintf("bundle '%s' must match slug format ^[a-z0-9][a-z0-9_-]*$ for Knowledge Catalog", bundleVal))
			} else if rep.RootBundle != "" && bundleVal != rep.RootBundle {
				errf("E4", rel, fmt.Sprintf("bundle '%s' does not match root index.md bundle '%s'", bundleVal, rep.RootBundle))
			}
		}
	}

	// E4: Validate 'sensitivity' enum.
	if sNode, hasSens := lookupField(fmMap, "sensitivity"); hasSens {
		if sensVal, ok := scalarString(sNode); ok && sensVal != "" {
			if !allowedSensitivities[sensVal] {
				errf("E4", rel, fmt.Sprintf("invalid sensitivity '%s' (expected: public|internal|confidential|restricted)", sensVal))
			} else {
				rep.SensitivityCounts[sensVal]++
			}
		}
	}

	// E4: Reject legacy v0.1 'timestamp' key.
	if _, hasLegacyTS := lookupField(fmMap, "timestamp"); hasLegacyTS {
		errf("E4", rel, "legacy 'timestamp' field is not allowed; use 'generated: { by, at }'")
	}

	// E4: Validate required 'generated: { by, at }'.
	var genTime time.Time
	var hasValidGenTime bool
	var genAtStr string
	if genNode, hasGen := lookupField(fmMap, "generated"); hasGen {
		rep.WithGenerated++
		if genNode.Kind == yaml.MappingNode {
			checkAllowedKeys("E4", rel, "generated", genNode, allowedActorEventKeys, errf)
		}
		genBy, genAt, ok := parseActorEvent(genNode)
		if !ok {
			errf("E4", rel, "'generated' field must include non-empty 'by' and 'at'")
		} else {
			if !actorPattern.MatchString(genBy) {
				errf("E4", rel, fmt.Sprintf("generated.by '%s' must match actor format 'human:<id>', 'agent:<id>', 'process:<name>', or '<agent>/<model>'", genBy))
			} else {
				switch {
				case strings.HasPrefix(genBy, "human:"):
					rep.GeneratedActors["human"]++
				case strings.HasPrefix(genBy, "process:"):
					rep.GeneratedActors["process"]++
				default:
					rep.GeneratedActors["agent"]++
				}
			}
			if !isValidISOTimestamp(genAt) {
				errf("E4", rel, fmt.Sprintf("generated.at '%s' must be a valid ISO-8601 calendar date/timestamp (YYYY-MM-DD or YYYY-MM-DDTHH:MM:SSZ)", genAt))
			} else if t, perr := parseISOTimeStart(genAt); perr == nil {
				genTime = t
				hasValidGenTime = true
				genAtStr = genAt
			}
		}
	} else {
		errf("E4", rel, "missing required 'generated: { by, at }' field")
	}

	// E4: Validate optional 'verified' (single { by, at } mapping or non-empty sequence of { by, at } mappings).
	var latestVerTime time.Time
	var latestVerAtStr string
	verNode, hasVer := lookupField(fmMap, "verified")
	if hasVer {
		rep.WithVerified++
		events, validShape := parseVerifiedEvents(rel, verNode, errf)
		if !validShape || len(events) == 0 {
			errf("E4", rel, "'verified' entry must include non-empty 'by' and 'at'")
		} else {
			hasHuman := false
			allValid := true
			var prevVerStart time.Time
			var prevVerAtStr string
			for _, ev := range events {
				if ev.by == "" || ev.at == "" {
					errf("E4", rel, "'verified' entry must include non-empty 'by' and 'at'")
					allValid = false
					continue
				}
				if !actorPattern.MatchString(ev.by) {
					errf("E4", rel, fmt.Sprintf("verified.by '%s' must match actor format 'human:<id>', 'agent:<id>', 'process:<name>', or '<agent>/<model>'", ev.by))
					allValid = false
				}
				if !isValidISOTimestamp(ev.at) {
					errf("E4", rel, fmt.Sprintf("verified.at '%s' must be a valid ISO-8601 calendar date/timestamp (YYYY-MM-DD or YYYY-MM-DDTHH:MM:SSZ)", ev.at))
					allValid = false
				} else if vt, perr := parseISOTimeEnd(ev.at); perr == nil {
					if prevVerAtStr != "" && vt.Before(prevVerStart) {
						errf("E4", rel, fmt.Sprintf("verified entry '%s' is out of chronological order (follows '%s')", ev.at, prevVerAtStr))
						allValid = false
					}
					if vs, serr := parseISOTimeStart(ev.at); serr == nil {
						if prevVerAtStr == "" || !vs.Before(prevVerStart) {
							prevVerStart = vs
							prevVerAtStr = ev.at
						}
					}
					if latestVerAtStr == "" || vt.After(latestVerTime) {
						latestVerTime = vt
						latestVerAtStr = ev.at
					}
				}
				if strings.HasPrefix(ev.by, "human:") {
					hasHuman = true
				}
			}
			if allValid {
				if hasHuman {
					rep.HumanVerified++
				} else {
					rep.MachineVerified++
				}
				if hasValidGenTime && latestVerAtStr != "" && latestVerTime.Before(genTime) {
					errf("E4", rel, fmt.Sprintf("latest verified.at '%s' is earlier than generated.at '%s' (cannot be verified before creation)", latestVerAtStr, genAtStr))
				}
			} else {
				latestVerAtStr = ""
			}
		}
	}

	// Track last change baseline across generated.at and sources[].last_modified.
	lastChangeTime := genTime
	lastChangeLabel := fmt.Sprintf("generated.at '%s'", genAtStr)
	hasLastChange := hasValidGenTime

	// E5: Validate optional 'resource' path.
	if resNode, hasRes := lookupField(fmMap, "resource"); hasRes {
		rep.WithResource++
		resVal, ok := scalarString(resNode)
		if !ok || resVal == "" {
			errf("E5", rel, fmt.Sprintf("declared resource '%s' does not exist in repo", resVal))
		} else {
			target := filepath.Clean(filepath.Join(repoRoot, filepath.FromSlash(resVal)))
			if strings.Contains(resVal, "..") || !isWithinDir(repoRoot, target) {
				errf("E5", rel, fmt.Sprintf("declared resource '%s' escapes repo root", resVal))
			} else if _, statErr := os.Stat(target); statErr != nil {
				errf("E5", rel, fmt.Sprintf("declared resource '%s' does not exist in repo", resVal))
			} else if !isWithinDirResolved(repoRoot, target) {
				errf("E5", rel, fmt.Sprintf("declared resource '%s' escapes repo root", resVal))
			}
		}
	}

	// E5: Validate optional 'sources' provenance list.
	_, hasSrc := lookupField(fmMap, "sources")
	if srcNode, ok := lookupField(fmMap, "sources"); ok {
		rep.WithSources++
		srcModTime, srcModStr := validateSources(rel, srcNode, bundleAbs, repoRoot, rep, errf)
		if srcModStr != "" && (!hasLastChange || srcModTime.After(lastChangeTime)) {
			lastChangeTime = srcModTime
			lastChangeLabel = fmt.Sprintf("sources.last_modified '%s'", srcModStr)
			hasLastChange = true
		}
	}

	// E5: Validate optional 'usage_window: { from, to }'.
	if uwNode, hasUW := lookupField(fmMap, "usage_window"); hasUW {
		if !hasSrc {
			errf("E5", rel, "'usage_window' requires 'sources' to be present")
		}
		if uwNode.Kind != yaml.MappingNode {
			errf("E5", rel, "'usage_window' must be a mapping with 'from' and 'to'")
		} else {
			checkAllowedKeys("E5", rel, "usage_window", uwNode, allowedUsageWindowKeys, errf)
			fromNode, hasFrom := lookupField(uwNode, "from")
			toNode, hasTo := lookupField(uwNode, "to")
			fromVal, fromOK := scalarDateOrString(fromNode)
			toVal, toOK := scalarDateOrString(toNode)
			if !hasFrom || !fromOK || !isValidISOTimestamp(fromVal) || !hasTo || !toOK || !isValidISOTimestamp(toVal) {
				errf("E5", rel, "'usage_window' must include valid ISO-8601 'from' and 'to' dates/timestamps")
			} else {
				fromT, ferr := parseISOTimeStart(fromVal)
				toT, terr := parseISOTimeEnd(toVal)
				if ferr == nil && terr == nil && fromT.After(toT) {
					errf("E5", rel, fmt.Sprintf("usage_window 'from' (%s) must not be later than 'to' (%s)", fromVal, toVal))
				}
			}
		}
	}

	// E6: Lifecycle 'status' check, verification-vs-last-change gate for 'stable', and diff-based freshness.
	var stVal string
	stNode, hasStatus := lookupField(fmMap, "status")
	if hasStatus {
		rep.WithStatus++
		var ok bool
		stVal, ok = scalarString(stNode)
		if !ok || stVal == "" {
			errf("E6", rel, "unknown status value '' (expected: draft|stable|deprecated)")
		} else {
			switch stVal {
			case "draft":
				rep.DraftCount++
			case "deprecated":
				rep.DeprecatedCount++
			case "stable":
				rep.StableCount++
			default:
				errf("E6", rel, fmt.Sprintf("unknown status value '%s' (expected: draft|stable|deprecated)", stVal))
			}
		}
	} else {
		rep.StableCount++
	}

	if latestVerAtStr != "" && hasLastChange {
		if latestVerTime.Before(lastChangeTime) {
			rep.PendingReverifyCount++
		} else {
			rep.VerifiedCurrentCount++
		}
	}
	if stVal == "stable" || !hasStatus {
		if !hasVer {
			errf("E6", rel, "status cannot be 'stable' without 'verified' field; verify or set 'status: draft'")
		} else if latestVerAtStr != "" && hasLastChange && latestVerTime.Before(lastChangeTime) {
			errf("E6", rel, fmt.Sprintf("status cannot be 'stable' when latest verified.at '%s' predates %s; re-verify or set 'status: draft'", latestVerAtStr, lastChangeLabel))
		}
	}

	if diffState, inDiff := diffStates[rel]; inDiff {
		rep.DiffConceptsChecked++
		floorDate := diffState.minDate
		if floorDate == "" || floorDate > nowDate {
			floorDate = nowDate
		}
		if diffState.added {
			if hasValidGenTime && len(genAtStr) >= 10 {
				if genAtStr[:10] < floorDate {
					errf("E6", rel, fmt.Sprintf("newly added concept in diff has stale generated.at '%s' (must be >= %s)", genAtStr, floorDate))
				}
			}
		} else if (stVal == "stable" || !hasStatus) && hasVer && latestVerAtStr != "" && len(latestVerAtStr) >= 10 {
			if !isVerifiedFreshForDiff(latestVerAtStr, latestVerTime, nowDate, floorDate, diffState) {
				errf("E6", rel, fmt.Sprintf("concept modified in diff with status 'stable' must update 'verified.at' (currently '%s') or set 'status: draft'", latestVerAtStr))
			}
		}
	}

	// E6: Lifecycle 'stale_after' check.
	if staleNode, hasStale := lookupField(fmMap, "stale_after"); hasStale {
		staleVal, ok := scalarDateOrString(staleNode)
		switch {
		case !ok || !isValidISOTimestamp(staleVal):
			errf("E6", rel, fmt.Sprintf("stale_after '%s' must be a valid YYYY-MM-DD calendar date or YYYY-MM-DDTHH:MM:SSZ timestamp", staleVal))
		case isValidISODate(staleVal):
			if nowDate >= staleVal {
				rep.StaleCount++
				errf("E6", rel, fmt.Sprintf("content is STALE (stale_after: %s)", staleVal))
			}
		default:
			if staleT, err := parseISOTimeStart(staleVal); err == nil && !now.UTC().Before(staleT) {
				rep.StaleCount++
				errf("E6", rel, fmt.Sprintf("content is STALE (stale_after: %s)", staleVal))
			}
		}
	}
}

func isVerifiedFreshForDiff(latestVerAtStr string, latestVerTime time.Time, nowDate, floorDate string, diffState diffFileState) bool {
	verDate := latestVerAtStr[:10]
	if !diffState.hasBaseInfo {
		return verDate >= nowDate
	}
	if !diffState.baseHasVerified || len(diffState.baseLatestVerAtStr) < 10 {
		return verDate >= floorDate
	}
	baseVerDate := diffState.baseLatestVerAtStr[:10]
	if verDate < baseVerDate || latestVerTime.Before(diffState.baseLatestVerTime) {
		return false
	}
	return latestVerTime.After(diffState.baseLatestVerTime)
}

func validateConceptType(rel, typeVal string, rep *bundleReport, errf func(code, rel, msg string)) {
	if canonicalTypes[typeVal] {
		rep.TypeCounts[typeVal]++
		return
	}
	if _, isCustom := rep.CustomTypes[typeVal]; isCustom {
		rep.CustomTypes[typeVal]++
		rep.TypeCounts[typeVal]++
		return
	}
	if canon, isAlias := resolveTypeAlias(typeVal); isAlias {
		errf("E2", rel, fmt.Sprintf("type '%s' is an alias; use canonical type '%s'", typeVal, canon))
		return
	}
	// Separator- and case-insensitive fallback against canonical and custom
	// types (e.g. "standard" -> "Standard", "Type-Script" -> "TypeScript",
	// "DesignSpec" -> "Design-Spec") so authors get a "did you mean" hint
	// without growing typeAliases for every separator permutation.
	norm := normalizeTypeKey(typeVal)
	for k := range canonicalTypes {
		if normalizeTypeKey(k) == norm {
			errf("E2", rel, fmt.Sprintf("unknown type '%s' (did you mean '%s'?)", typeVal, k))
			return
		}
	}
	for k := range rep.CustomTypes {
		if normalizeTypeKey(k) == norm {
			errf("E2", rel, fmt.Sprintf("unknown type '%s' (did you mean custom type '%s'?)", typeVal, k))
			return
		}
	}
	errf("E2", rel, fmt.Sprintf("unknown type '%s' (not in canonical taxonomy or root index.md 'types')", typeVal))
}

func validateSources(rel string, srcNode *yaml.Node, bundleAbs, repoRoot string, rep *bundleReport, errf func(code, rel, msg string)) (time.Time, string) {
	if srcNode.Kind != yaml.SequenceNode || len(srcNode.Content) == 0 {
		errf("E5", rel, "sources must be a non-empty list of provenance entries with 'resource'")
		return time.Time{}, ""
	}
	var latestModTime time.Time
	var latestModStr string
	missing := 0
	for _, item := range srcNode.Content {
		if item.Kind != yaml.MappingNode {
			missing++
			continue
		}
		checkAllowedKeys("E5", rel, "sources entry", item, allowedSourceKeys, errf)
		rNode, hasR := lookupField(item, "resource")
		rVal, rOK := scalarString(rNode)
		if !hasR || !rOK || rVal == "" {
			missing++
		} else {
			rep.SourceEntries++
			switch {
			case strings.HasPrefix(rVal, "http://") || strings.HasPrefix(rVal, "https://"):
				rep.ExternalSources++
				if !isValidHTTPURL(rVal) {
					errf("E5", rel, fmt.Sprintf("sources resource URL '%s' is invalid", rVal))
				}
			case strings.HasPrefix(rVal, "/"):
				rep.InternalSources++
				target := filepath.Clean(filepath.Join(bundleAbs, filepath.FromSlash(rVal)))
				if strings.Contains(rVal, "..") || !isRegularFile(target) || !isWithinDirResolved(bundleAbs, target) {
					errf("E5", rel, fmt.Sprintf("sources resource '%s' does not resolve in bundle", rVal))
				}
			default:
				rep.InternalSources++
				target := filepath.Clean(filepath.Join(repoRoot, filepath.FromSlash(rVal)))
				if strings.Contains(rVal, "..") || !isWithinDir(repoRoot, target) {
					errf("E5", rel, fmt.Sprintf("sources resource '%s' escapes repo root", rVal))
				} else if _, statErr := os.Stat(target); statErr != nil {
					errf("E5", rel, fmt.Sprintf("sources resource '%s' does not exist in repo", rVal))
				} else if !isWithinDirResolved(repoRoot, target) {
					errf("E5", rel, fmt.Sprintf("sources resource '%s' escapes repo root", rVal))
				}
			}
		}

		for _, optStrField := range []string{"id", "title", "author"} {
			if fNode, exists := lookupField(item, optStrField); exists {
				if fVal, ok := scalarString(fNode); !ok || fVal == "" {
					errf("E5", rel, fmt.Sprintf("sources '%s' must be a non-empty string", optStrField))
				}
			}
		}
		if ucNode, exists := lookupField(item, "usage_count"); exists {
			if !isNonNegativeIntScalar(ucNode) {
				errf("E5", rel, "sources 'usage_count' must be a non-negative integer")
			}
		}
		if lmNode, exists := lookupField(item, "last_modified"); exists {
			if lmVal, ok := scalarDateOrString(lmNode); !ok || !isValidISOTimestamp(lmVal) {
				errf("E5", rel, fmt.Sprintf("sources 'last_modified' '%s' must be a valid ISO-8601 date/timestamp", lmVal))
			} else if lmTime, perr := parseISOTimeStart(lmVal); perr == nil {
				if latestModStr == "" || lmTime.After(latestModTime) {
					latestModTime = lmTime
					latestModStr = lmVal
				}
			}
		}
	}
	if missing > 0 {
		errf("E5", rel, fmt.Sprintf("%d sources entry/entries missing 'resource' field", missing))
	}
	return latestModTime, latestModStr
}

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

func collectDiffStates(bundleAbs, repoRoot, displayPath, nowDate string, opts validateOptions) (map[string]diffFileState, bool, error) {
	if opts.diffBase == "" && len(opts.changedFiles) == 0 {
		return nil, false, nil
	}
	states := make(map[string]diffFileState)
	if opts.diffBase != "" {
		baseCommit, err := resolveGitBaseCommit(bundleAbs, opts.diffBase)
		if err != nil {
			return nil, true, fmt.Errorf("cannot resolve diff-base %q: %w", opts.diffBase, err)
		}
		minDate := resolveDiffMinDate(bundleAbs, baseCommit, opts.diffBase, nowDate)
		diffRaw, derr := runGitRaw(bundleAbs, "diff", "-z", "--relative", "--name-status", baseCommit, "--", ".")
		if derr != nil {
			return nil, true, fmt.Errorf("git diff against %q failed: %w", opts.diffBase, derr)
		}
		for _, rec := range parseGitDiffNameStatusZ(diffRaw) {
			if strings.HasPrefix(rec.status, "D") {
				continue
			}
			rel := filepath.ToSlash(rec.path)
			baseRel := filepath.ToSlash(rec.oldPath)
			if !strings.HasSuffix(rel, ".md") || isReservedBundleFile(rel) {
				continue
			}
			if strings.HasPrefix(rec.status, "A") {
				states[rel] = diffFileState{added: true, minDate: minDate}
				continue
			}
			baseContent, serr := runGitRaw(bundleAbs, "show", baseCommit+":./"+baseRel)
			if serr != nil {
				states[rel] = diffFileState{added: true, minDate: minDate}
				continue
			}
			baseHasVer, baseVerTime, baseVerStr := extractBaseVerifiedFromContent(string(baseContent))
			states[rel] = diffFileState{
				added:              false,
				hasBaseInfo:        true,
				baseHasVerified:    baseHasVer,
				baseLatestVerTime:  baseVerTime,
				baseLatestVerAtStr: baseVerStr,
				minDate:            minDate,
			}
		}
		if untrackedRaw, uerr := runGitRaw(bundleAbs, "ls-files", "-z", "--others", "--exclude-standard", "--", "."); uerr == nil {
			for _, uline := range parseGitNullPaths(untrackedRaw) {
				rel := filepath.ToSlash(uline)
				if rel == "" || !strings.HasSuffix(rel, ".md") || isReservedBundleFile(rel) {
					continue
				}
				if _, exists := states[rel]; !exists {
					states[rel] = diffFileState{added: true, minDate: minDate}
				}
			}
		}
	}

	for _, rawEntry := range opts.changedFiles {
		status, path := parseChangedFileEntry(rawEntry)
		if strings.HasPrefix(status, "D") || path == "" {
			continue
		}
		rel, ok := resolvePathInBundle(bundleAbs, repoRoot, displayPath, path)
		if !ok || !strings.HasSuffix(rel, ".md") || isReservedBundleFile(rel) {
			continue
		}
		if _, exists := states[rel]; !exists {
			states[rel] = diffFileState{
				added:   strings.HasPrefix(status, "A"),
				minDate: nowDate,
			}
		}
	}

	return states, true, nil
}

func isReservedBundleFile(rel string) bool {
	base := filepath.Base(rel)
	return base == "index.md" || base == "log.md"
}

func resolveGitBaseCommit(bundleAbs, diffBase string) (string, error) {
	if mb, err := runGit(bundleAbs, "merge-base", diffBase, "HEAD"); err == nil && mb != "" {
		return mb, nil
	}
	return runGit(bundleAbs, "rev-parse", "--verify", diffBase+"^{commit}")
}

func resolveDiffMinDate(bundleAbs, baseCommit, diffBase, nowDate string) string {
	minDate := nowDate
	updateMin := func(raw string) {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if ct, err := time.Parse(time.RFC3339, line); err == nil {
				if d := ct.UTC().Format("2006-01-02"); d < minDate {
					minDate = d
				}
			}
		}
	}
	if out, err := runGit(bundleAbs, "show", "-s", "--format=%aI", baseCommit); err == nil {
		updateMin(out)
	}
	if forkPoint, err := runGit(bundleAbs, "merge-base", diffBase, "HEAD^2"); err == nil && forkPoint != "" {
		if out, serr := runGit(bundleAbs, "show", "-s", "--format=%aI", forkPoint); serr == nil {
			updateMin(out)
		}
	}
	if out, err := runGit(bundleAbs, "show", "-s", "--format=%aI", "HEAD^2"); err == nil {
		updateMin(out)
	}
	if out, err := runGit(bundleAbs, "log", "--format=%aI", baseCommit+"..HEAD"); err == nil {
		updateMin(out)
	}
	return minDate
}

type gitNameStatus struct {
	status  string
	oldPath string
	path    string
}

func parseGitDiffNameStatusZ(raw []byte) []gitNameStatus {
	tokens := parseGitNullPaths(raw)
	var out []gitNameStatus
	for i := 0; i < len(tokens); {
		status := tokens[i]
		i++
		if status == "" || i >= len(tokens) {
			break
		}
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			if i+1 >= len(tokens) {
				break
			}
			out = append(out, gitNameStatus{status: status, oldPath: tokens[i], path: tokens[i+1]})
			i += 2
			continue
		}
		out = append(out, gitNameStatus{status: status, oldPath: tokens[i], path: tokens[i]})
		i++
	}
	return out
}

func parseGitNullPaths(raw []byte) []string {
	trimmed := bytes.TrimSuffix(raw, []byte{0})
	if len(trimmed) == 0 {
		return nil
	}
	parts := bytes.Split(trimmed, []byte{0})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, string(p))
	}
	return out
}

var gitKeepEnv = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"TMPDIR": true, "TERM": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
	"NODE_USE_SYSTEM_CA": true, "NODE_EXTRA_CA_CERTS": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"REQUESTS_CA_BUNDLE": true, "CURL_CA_BUNDLE": true,
}

func cleanGitEnv(extra ...string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && gitKeepEnv[k] {
			env = append(env, k+"="+resolveGitCAPath(k, v))
		}
	}
	for _, kv := range extra {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env = append(env, k+"="+resolveGitCAPath(k, v))
			continue
		}
		env = append(env, kv)
	}
	return env
}

func resolveGitCAPath(key, val string) string {
	if val == "" {
		return val
	}
	switch key {
	case "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE":
		if !filepath.IsAbs(val) {
			if abs, err := filepath.Abs(val); err == nil {
				return abs
			}
		}
	case "SSL_CERT_DIR":
		sep := string(filepath.ListSeparator)
		parts := strings.Split(val, sep)
		for i, p := range parts {
			if p != "" && !filepath.IsAbs(p) {
				if abs, err := filepath.Abs(p); err == nil {
					parts[i] = abs
				}
			}
		}
		return strings.Join(parts, sep)
	}
	return val
}

func runGitRaw(dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmdArgs := append([]string{
		"-c", "core.quotePath=false",
		"-c", "core.fsmonitor=false",
		"-c", "core.hooksPath=/dev/null",
		"-C", dir,
	}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	groupCmd(cmd, 5*time.Second)
	cmd.Env = cleanGitEnv(
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL=file",
	)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
				return nil, fmt.Errorf("git %s: %s: %w", strings.Join(args, " "), msg, err)
			}
		}
		return nil, err
	}
	return out, nil
}

func runGit(dir string, args ...string) (string, error) {
	out, err := runGitRaw(dir, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func extractBaseVerifiedFromContent(raw string) (bool, time.Time, string) {
	fmText, _, hasOpen, hasClose := extractFrontmatter(normalizeNewlines(raw))
	if !hasOpen || !hasClose {
		return false, time.Time{}, ""
	}
	fmMap, err := parseYAMLMapping(fmText)
	if err != nil {
		return false, time.Time{}, ""
	}
	verNode, ok := lookupField(fmMap, "verified")
	if !ok {
		return false, time.Time{}, ""
	}
	events, valid := parseVerifiedEvents("", verNode, func(_, _, _ string) {})
	if !valid || len(events) == 0 {
		return false, time.Time{}, ""
	}
	var latestTime time.Time
	var latestStr string
	for _, ev := range events {
		if !isValidISOTimestamp(ev.at) {
			continue
		}
		if vt, perr := parseISOTimeEnd(ev.at); perr == nil {
			if latestStr == "" || vt.After(latestTime) {
				latestTime = vt
				latestStr = ev.at
			}
		}
	}
	if latestStr == "" {
		return false, time.Time{}, ""
	}
	return true, latestTime, latestStr
}

func splitChangedFilesArg(raw string) []string {
	var items []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, ",", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			items = append(items, trimmed)
		}
	}
	return items
}

func parseChangedFileEntry(entry string) (status, path string) {
	fields := strings.Split(entry, "\t")
	if len(fields) >= 3 && (strings.HasPrefix(fields[0], "R") || strings.HasPrefix(fields[0], "C")) {
		return strings.TrimSpace(fields[0]), strings.TrimSpace(fields[2])
	}
	if len(fields) >= 2 {
		return strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
	}
	if len(entry) > 2 && (entry[0] == 'A' || entry[0] == 'M' || entry[0] == 'D') && (entry[1] == ' ' || entry[1] == ':') {
		return string(entry[0]), strings.TrimSpace(entry[2:])
	}
	return "M", strings.TrimSpace(entry)
}

func resolvePathInBundle(bundleAbs, repoRoot, displayPath, rawPath string) (string, bool) {
	p := filepath.ToSlash(strings.TrimSpace(rawPath))
	p = strings.TrimPrefix(p, "./")
	if p == "" || strings.Contains(p, "..") {
		return "", false
	}
	if filepath.IsAbs(rawPath) {
		cleanAbs := filepath.Clean(rawPath)
		if cleanAbs != bundleAbs && isRegularFile(cleanAbs) && isWithinDirResolved(bundleAbs, cleanAbs) {
			return relSlash(bundleAbs, cleanAbs), true
		}
		return "", false
	}
	if repoRoot != "" {
		fromRepo := filepath.Clean(filepath.Join(repoRoot, filepath.FromSlash(p)))
		if fromRepo != bundleAbs && isWithinDir(bundleAbs, fromRepo) {
			if isRegularFile(fromRepo) && isWithinDirResolved(bundleAbs, fromRepo) {
				return relSlash(bundleAbs, fromRepo), true
			}
			return "", false
		}
		if isRegularFile(fromRepo) {
			return "", false
		}
	}
	disp := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(displayPath), "./"), "/")
	if disp != "" && disp != "." && strings.HasPrefix(p, disp+"/") {
		sub := strings.TrimPrefix(p, disp+"/")
		cand := filepath.Clean(filepath.Join(bundleAbs, filepath.FromSlash(sub)))
		if cand != bundleAbs && isRegularFile(cand) && isWithinDirResolved(bundleAbs, cand) {
			return relSlash(bundleAbs, cand), true
		}
	}
	candidate := filepath.Clean(filepath.Join(bundleAbs, filepath.FromSlash(p)))
	if candidate != bundleAbs && isRegularFile(candidate) && isWithinDirResolved(bundleAbs, candidate) {
		return relSlash(bundleAbs, candidate), true
	}
	return "", false
}

func printSummary(out io.Writer, rep bundleReport) {
	if rep.Errors > 0 {
		writeln(out, "")
	}
	writef(out, "%s%s◈ Rules Checklist%s\n", colorBold, colorCyan, colorReset)
	type ruleCheck struct {
		code   string
		title  string
		detail string
	}
	e6Detail := fmt.Sprintf("status (draft|stable|deprecated), verified >= last_change & stale_after (%d stable, %d stale)", rep.StableCount, rep.StaleCount)
	if rep.DiffMode {
		e6Detail = fmt.Sprintf("status (draft|stable|deprecated), verified >= last_change, diff (%d changed) & stale_after (%d stable, %d stale)", rep.DiffConceptsChecked, rep.StableCount, rep.StaleCount)
	}
	rules := []ruleCheck{
		{
			code:   "E1",
			title:  "Frontmatter syntax & schema",
			detail: fmt.Sprintf("closed YAML mapping, allowed keys & scalar types (%d concepts)", rep.Concepts),
		},
		{
			code:   "E2",
			title:  "Concept type taxonomy",
			detail: fmt.Sprintf("canonical/custom types & alias guardrails (%d concepts, %d custom)", rep.Concepts, len(rep.CustomTypes)),
		},
		{
			code:   "E3",
			title:  "Reserved & index files",
			detail: fmt.Sprintf("root okf_version/bundle, directory indexes & log.md dates (%d indexes, %d log entries)", rep.IndexFiles, rep.LogEntries),
		},
		{
			code:   "E4",
			title:  "Required house metadata",
			detail: fmt.Sprintf("title, description, kebab tags, sensitivity, bundle, generated & verified (%d/%d)", rep.WithVerified, rep.WithGenerated),
		},
		{
			code:   "E5",
			title:  "Provenance & resources",
			detail: fmt.Sprintf("sources[], usage_window & repo resource paths (%d resources, %d sources)", rep.WithResource, rep.WithSources),
		},
		{
			code:   "E6",
			title:  "Lifecycle & freshness",
			detail: e6Detail,
		},
		{
			code:   "E7",
			title:  "Progressive disclosure",
			detail: fmt.Sprintf("# H1 == title, index sync, max %d/%d hops & %d links resolved", rep.MaxHopDepth, maxDisclosureHops, rep.LinksChecked),
		},
		{
			code:   "E8",
			title:  "Bundle boundary & isolation",
			detail: fmt.Sprintf("self-contained OKF root; no external skill dependencies (%d concepts)", rep.Concepts),
		},
	}
	for _, r := range rules {
		if n := rep.RuleErrors[r.code]; n > 0 {
			writef(out, "  %s✗ %s%s  %-28s %s│%s %s%d error(s)%s\n", colorRed, r.code, colorReset, r.title, colorDim, colorReset, colorRed, n, colorReset)
		} else {
			writef(out, "  %s✓ %s%s  %-28s %s│%s %s%s%s\n", colorGreen, r.code, colorReset, r.title, colorDim, colorReset, colorDim, r.detail, colorReset)
		}
	}

	writef(out, "\n%s────────────────────────────────────────────────────────────────────────────────%s\n", colorDim, colorReset)
	writef(out, "%s%s◈ Summary%s\n", colorBold, colorCyan, colorReset)
	writef(out, "  Files scanned : %s%d%s %s(%d concepts, %d indexes, 1 log.md)%s\n",
		colorBold, rep.TotalFiles, colorReset, colorDim, rep.Concepts, rep.IndexFiles, colorReset)
	writef(out, "  Concept files : %s%d%s\n", colorBold, rep.Concepts, colorReset)
	if len(rep.LayerCounts) > 0 {
		writef(out, "  Concept layers: %s\n", formatCountMap(rep.LayerCounts))
	}
	if len(rep.TypeCounts) > 0 {
		writef(out, "  Concept types : %s\n", formatCountMap(rep.TypeCounts))
	}
	writef(out, "  Topic tags    : %s%d%s unique kebab-case tags across %d concepts\n",
		colorBold, len(rep.UniqueTags), colorReset, rep.Concepts)
	writef(out, "  Max hop depth : %s%d/%d%s %s(%s)%s\n",
		colorBold, rep.MaxHopDepth, maxDisclosureHops, colorReset, colorDim, formatHopCounts(rep.HopCounts), colorReset)
	writeln(out, "")

	if rep.Errors == 0 {
		writef(out, "%s%s✅ Bundle is OKF v0.2 conformant (%s)%s\n", colorBold, colorGreen, rep.RootBundle, colorReset)
	} else {
		writef(out, "%s%s❌ %d error(s) — bundle is NOT conformant%s\n", colorBold, colorRed, rep.Errors, colorReset)
	}

	writef(out, "\n%s────────────────────────────────────────────────────────────────────────────────%s\n", colorDim, colorReset)
	writef(out, "%s%s◈ v0.2 Features%s\n", colorBold, colorCyan, colorReset)

	writeln(out, "")
	writef(out, "%s%sTrust:%s\n", colorBold, colorMagenta, colorReset)
	if rep.WithGenerated > 0 {
		writef(out, "  %sℹ%s  %s%d%s concepts with 'generated' field %s(%s)%s\n",
			colorBlue, colorReset, colorBold, rep.WithGenerated, colorReset, colorDim, formatCountMap(rep.GeneratedActors), colorReset)
	}
	if rep.WithVerified > 0 {
		writef(out, "  %sℹ%s  %s%d%s concepts with 'verified' field\n", colorBlue, colorReset, colorBold, rep.WithVerified, colorReset)
		if rep.HumanVerified > 0 {
			writef(out, "      %s✓%s %d human-reviewed\n", colorGreen, colorReset, rep.HumanVerified)
		}
		if rep.MachineVerified > 0 {
			writef(out, "      %s○%s %d machine-confirmed only\n", colorBlue, colorReset, rep.MachineVerified)
		}
	}
	unverified := rep.Concepts - rep.WithVerified
	if unverified > 0 {
		writef(out, "      %s○%s %d unverified\n", colorYellow, colorReset, unverified)
	}
	if len(rep.SensitivityCounts) > 0 {
		writef(out, "  %s🔒%s Sensitivity classification: %s\n", colorCyan, colorReset, formatCountMap(rep.SensitivityCounts))
	}

	writeln(out, "")
	writef(out, "%s%sProvenance:%s\n", colorBold, colorMagenta, colorReset)
	if rep.WithSources > 0 {
		writef(out, "  %sℹ%s  %s%d%s concepts with 'sources' field %s(%d total citations: %d external URLs, %d internal paths)%s\n",
			colorBlue, colorReset, colorBold, rep.WithSources, colorReset, colorDim, rep.SourceEntries, rep.ExternalSources, rep.InternalSources, colorReset)
	} else {
		writef(out, "  %s○%s No concepts with provenance tracking\n", colorYellow, colorReset)
	}
	if rep.WithResource > 0 {
		writef(out, "  %s🔗%s %s%d%s concepts bound to repo 'resource' paths\n", colorCyan, colorReset, colorBold, rep.WithResource, colorReset)
	}

	writeln(out, "")
	writef(out, "%s%sLifecycle:%s\n", colorBold, colorMagenta, colorReset)
	if rep.WithStatus > 0 {
		writef(out, "  %sℹ%s  %s%d%s concepts with explicit 'status'\n", colorBlue, colorReset, colorBold, rep.WithStatus, colorReset)
	}
	if rep.StableCount > 0 {
		writef(out, "      %s✓%s %d stable\n", colorGreen, colorReset, rep.StableCount)
	}
	if rep.DraftCount > 0 {
		writef(out, "      %s○%s %d draft\n", colorYellow, colorReset, rep.DraftCount)
	}
	if rep.DeprecatedCount > 0 {
		writef(out, "      %s○%s %d deprecated\n", colorYellow, colorReset, rep.DeprecatedCount)
	}
	if rep.VerifiedCurrentCount > 0 {
		writef(out, "  %s✓%s  %d concepts verified >= last change %s(generated.at / sources.last_modified)%s\n",
			colorGreen, colorReset, rep.VerifiedCurrentCount, colorDim, colorReset)
	}
	if rep.DiffMode {
		writef(out, "  %s✓%s  %d diff-touched concept(s) checked against PR diff freshness\n",
			colorGreen, colorReset, rep.DiffConceptsChecked)
	}
	if rep.PendingReverifyCount > 0 {
		writef(out, "  %s○%s  %d draft/deprecated concepts pending re-verification after change\n",
			colorYellow, colorReset, rep.PendingReverifyCount)
	}
	if rep.StaleCount > 0 {
		writef(out, "  %s⚠%s  %d concepts are STALE (past stale_after)\n", colorRed, colorReset, rep.StaleCount)
	} else {
		writef(out, "  %s✓%s  0 concepts stale (all within freshness window)\n", colorGreen, colorReset)
	}
	if rep.LogEntries > 0 {
		writef(out, "  %s📜%s %s%d%s dated release sections in log.md\n", colorCyan, colorReset, colorBold, rep.LogEntries, colorReset)
	}

	writeln(out, "")
}

func formatCountMap(m map[string]int) string {
	type kv struct {
		k string
		v int
	}
	items := make([]kv, 0, len(m))
	for k, v := range m {
		items = append(items, kv{k: k, v: v})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].v != items[j].v {
			return items[i].v > items[j].v
		}
		return items[i].k < items[j].k
	})
	parts := make([]string, 0, len(items))
	for _, it := range items {
		parts = append(parts, fmt.Sprintf("%s (%d)", it.k, it.v))
	}
	return strings.Join(parts, ", ")
}

func formatHopCounts(m map[int]int) string {
	var hops []int
	for h := range m {
		hops = append(hops, h)
	}
	sort.Ints(hops)
	parts := make([]string, 0, len(hops))
	for _, h := range hops {
		label := "hops"
		if h == 1 {
			label = "hop"
		}
		parts = append(parts, fmt.Sprintf("%d %s: %d", h, label, m[h]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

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

func writef(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func writeln(w io.Writer, s string) {
	_, _ = fmt.Fprintln(w, s)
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
