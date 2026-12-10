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
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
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
