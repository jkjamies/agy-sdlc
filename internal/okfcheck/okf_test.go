package okfcheck

import (
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// Tests marked SPEC check what OKF v0.2 itself requires. Tests marked HOUSE
// check this bundle's stricter profile, which other bundles needn't follow.

const bundleName = "agy-sdlc"

var (
	taxonomy = map[string]bool{"Architecture": true, "Standard": true, "Workflow": true,
		"Platform-Package": true, "Tooling": true, "Reference": true}
	lifecycle   = map[string]bool{"draft": true, "stable": true, "deprecated": true}
	actor       = regexp.MustCompile(`^(human:[A-Za-z0-9._-]+|process:[A-Za-z0-9._-]+|[A-Za-z0-9._-]+/[A-Za-z0-9._-]+)$`)
	generated   = regexp.MustCompile(`^\{\s*by:\s*([^,}\s]+)\s*,\s*at:\s*([^,}\s]+)\s*\}$`)
	flowList    = regexp.MustCompile(`^\[\s*[a-z0-9-]+(\s*,\s*[a-z0-9-]+)*\s*\]$`)
	resourceURL = regexp.MustCompile(`^https://github\.com/jkjamies/agy-sdlc/(tree|blob)/main/(.+)$`)
	indexEntry  = regexp.MustCompile(`^\* \[([^\]]+)\]\(([^)]+)\) - (.+)$`)
	// An inline link's destination, with an optional title, and a reference
	// definition's.
	markdownLink  = regexp.MustCompile(`\[[^\]]*\]\(\s*<?([^)\s>]+)>?(?:\s+(?:"[^"]*"|'[^']*'))?\s*\)`)
	referenceLink = regexp.MustCompile(`(?m)^ {0,3}\[[^\]]+\]:\s*<?([^\s>]+)>?(?:\s+(?:"[^"]*"|'[^']*'))?\s*$`)
	codeFence     = regexp.MustCompile("(?ms)^(```|~~~).*?^(```|~~~)[^\n]*$")
	codeSpan      = regexp.MustCompile("`+[^`\n]*`+")
	logHeading    = regexp.MustCompile(`(?m)^## (.*)$`)
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func bundleRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(repoRoot(t), "okf")
	if _, err := os.Stat(filepath.Join(root, "index.md")); err != nil {
		t.Fatalf("no bundle at %s: %v", root, err)
	}
	return root
}

// split returns a document's frontmatter and body. ok is false when the
// document doesn't open with a frontmatter block closed by a line of ---.
func split(doc string) (fm, body string, ok bool) {
	rest, found := strings.CutPrefix(doc, "---\n")
	if !found {
		return "", doc, false
	}
	if i := strings.Index(rest, "\n---\n"); i >= 0 {
		return rest[:i], rest[i+5:], true
	}
	return "", doc, false
}

// fields reads a frontmatter block's top-level keys. The house profile keeps
// every value on one line, in flow style where it is a list or a mapping, so
// the standard library is enough to read it.
func fields(fm string) (map[string]string, []string) {
	values := map[string]string{}
	var problems []string
	for _, line := range strings.Split(fm, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || key == "" || strings.ContainsAny(key[:1], " \t-") {
			problems = append(problems, "not a one-line key: value pair: "+line)
			continue
		}
		values[key] = strings.TrimSpace(value)
	}
	return values, problems
}

type doc struct {
	rel  string // path inside the bundle, slash-separated
	text string
}

// docs returns every markdown file in the bundle.
func docs(t *testing.T) []doc {
	t.Helper()
	root := bundleRoot(t)
	var out []doc
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, doc{rel: filepath.ToSlash(rel), text: string(b)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func reserved(rel string) bool {
	base := path.Base(rel)
	return base == "index.md" || base == "log.md"
}

// concepts returns every concept with its frontmatter fields.
func concepts(t *testing.T) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, d := range docs(t) {
		if reserved(d.rel) {
			continue
		}
		fm, _, _ := split(d.text)
		f, _ := fields(fm)
		out[d.rel] = f
	}
	return out
}

// SPEC §11: every concept has parseable frontmatter with a non-empty type.
func TestConceptsHaveAType(t *testing.T) {
	for _, d := range docs(t) {
		if reserved(d.rel) {
			continue
		}
		fm, _, ok := split(d.text)
		if !ok {
			t.Errorf("%s: no frontmatter block", d.rel)
			continue
		}
		f, problems := fields(fm)
		for _, p := range problems {
			t.Errorf("%s: %s", d.rel, p)
		}
		if f["type"] == "" {
			t.Errorf("%s: no type", d.rel)
		}
	}
}

// SPEC §8, §12: only the bundle-root index.md carries frontmatter, and only
// okf_version. log.md carries none.
func TestOnlyTheRootIndexDeclaresTheVersion(t *testing.T) {
	for _, d := range docs(t) {
		if !reserved(d.rel) {
			continue
		}
		fm, _, has := split(d.text)
		switch {
		case d.rel == "index.md":
			if !has || strings.TrimSpace(fm) != `okf_version: "0.2"` {
				t.Errorf("index.md: the root index's frontmatter must be exactly okf_version: \"0.2\", got %q", fm)
			}
		case has || strings.HasPrefix(d.text, "---\n"):
			t.Errorf("%s: only the bundle-root index.md may carry frontmatter", d.rel)
		}
	}
}

// SPEC §9: log.md groups entries under ISO 8601 date headings, newest first.
func TestLogDatesAreISOAndNewestFirst(t *testing.T) {
	for _, d := range docs(t) {
		if path.Base(d.rel) != "log.md" {
			continue
		}
		var last time.Time
		for i, m := range logHeading.FindAllStringSubmatch(d.text, -1) {
			day, err := time.Parse("2006-01-02", m[1])
			if err != nil {
				t.Errorf("%s: heading %q is not a bare YYYY-MM-DD date", d.rel, m[1])
				continue
			}
			if i > 0 && !day.Before(last) {
				t.Errorf("%s: %s is not older than the heading above it", d.rel, m[1])
			}
			last = day
		}
	}
}

// HOUSE: every concept carries the full house profile.
func TestConceptsCarryTheHouseProfile(t *testing.T) {
	for _, d := range docs(t) {
		if reserved(d.rel) {
			continue
		}
		fm, body, _ := split(d.text)
		f, _ := fields(fm)
		if !taxonomy[f["type"]] {
			t.Errorf("%s: type %q is not in the taxonomy", d.rel, f["type"])
		}
		for _, key := range []string{"title", "description", "tags", "status", "generated", "sensitivity", "bundle"} {
			if f[key] == "" {
				t.Errorf("%s: no %s", d.rel, key)
			}
		}
		if _, ok := f["timestamp"]; ok {
			t.Errorf("%s: timestamp is superseded in OKF v0.2; use generated.at", d.rel)
		}
		if !strings.HasPrefix(body, "\n# "+f["title"]+"\n") {
			t.Errorf("%s: the first heading must be # %s", d.rel, f["title"])
		}
		if !flowList.MatchString(f["tags"]) {
			t.Errorf("%s: tags %q must be a flow list of lowercase words", d.rel, f["tags"])
		}
		if !lifecycle[f["status"]] {
			t.Errorf("%s: status %q is not draft, stable or deprecated", d.rel, f["status"])
		}
		if f["sensitivity"] != "internal" || f["bundle"] != bundleName {
			t.Errorf("%s: sensitivity must be internal and bundle %s", d.rel, bundleName)
		}
		m := generated.FindStringSubmatch(f["generated"])
		if m == nil {
			t.Errorf("%s: generated %q must read { by: <actor>, at: <time> }", d.rel, f["generated"])
			continue
		}
		if !actor.MatchString(m[1]) {
			t.Errorf("%s: generated.by %q is not an actor", d.rel, m[1])
		}
		if _, err := time.Parse(time.RFC3339, m[2]); err != nil {
			t.Errorf("%s: generated.at %q is not an ISO 8601 time with an offset", d.rel, m[2])
		}
	}
}

// HOUSE: every directory has an index.md, every concept and subdirectory
// has an entry there, and each entry's description is the concept's own.
func TestEveryDirectoryIndexesItsConcepts(t *testing.T) {
	all := concepts(t)
	indexes := map[string]map[string]string{} // dir -> link target -> description
	for _, d := range docs(t) {
		if path.Base(d.rel) != "index.md" {
			continue
		}
		entries := map[string]string{}
		for _, line := range strings.Split(d.text, "\n") {
			if m := indexEntry.FindStringSubmatch(line); m != nil {
				entries[m[2]] = m[3]
			}
		}
		indexes[path.Dir(d.rel)] = entries
	}
	err := filepath.WalkDir(bundleRoot(t), func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(bundleRoot(t), p)
		rel = filepath.ToSlash(rel)
		if _, ok := indexes[rel]; !ok {
			t.Errorf("%s: no index.md", rel)
		}
		if rel != "." {
			if _, ok := indexes[path.Dir(rel)][path.Base(rel)+"/index.md"]; !ok {
				t.Errorf("%s/index.md: not listed in its parent's index", rel)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(all))
	for rel := range all {
		names = append(names, rel)
	}
	sort.Strings(names)
	for _, rel := range names {
		desc, ok := indexes[path.Dir(rel)][path.Base(rel)]
		switch {
		case !ok:
			t.Errorf("%s: no entry in %s/index.md", rel, path.Dir(rel))
		case desc != all[rel]["description"]:
			t.Errorf("%s: the index entry says %q, the concept %q", rel, desc, all[rel]["description"])
		}
	}
}

// links returns the markdown link targets in text, skipping code blocks and
// spans, where a link is an example rather than a link.
func links(text string) []string {
	text = codeSpan.ReplaceAllString(codeFence.ReplaceAllString(text, ""), "")
	var out []string
	for _, rx := range []*regexp.Regexp{markdownLink, referenceLink} {
		for _, m := range rx.FindAllStringSubmatch(text, -1) {
			out = append(out, m[1])
		}
	}
	return out
}

// linkPath is a link's path, without its anchor or query, which GitHub
// renders the file regardless of.
func linkPath(link string) string {
	target, _, _ := strings.Cut(link, "#")
	target, _, _ = strings.Cut(target, "?")
	return target
}

// HOUSE: every link to a markdown file resolves inside the bundle. The spec
// asks consumers to tolerate broken links; a producer has no excuse for them.
func TestLinksResolve(t *testing.T) {
	root := bundleRoot(t)
	for _, d := range docs(t) {
		for _, link := range links(d.text) {
			target := linkPath(link)
			if strings.Contains(target, "://") || !strings.HasSuffix(target, ".md") {
				continue
			}
			var rel string
			if strings.HasPrefix(target, "/") {
				rel = path.Clean(strings.TrimPrefix(target, "/"))
			} else {
				rel = path.Clean(path.Join(path.Dir(d.rel), target))
			}
			if rel == ".." || strings.HasPrefix(rel, "../") {
				t.Errorf("%s: link %s leaves the bundle", d.rel, link)
				continue
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				t.Errorf("%s: link %s does not resolve", d.rel, link)
			}
		}
	}
}

// HOUSE: a resource is an absolute URL into this repo, as the spec intends a
// URI, and the path it names still exists.
func TestResourcesPointIntoThisRepo(t *testing.T) {
	for rel, f := range concepts(t) {
		r, ok := f["resource"]
		if !ok {
			continue
		}
		m := resourceURL.FindStringSubmatch(r)
		if m == nil {
			t.Errorf("%s: resource %q is not a github.com/jkjamies/agy-sdlc URL on main", rel, r)
			continue
		}
		target := path.Clean(m[2])
		if strings.HasPrefix(target, "../") {
			t.Errorf("%s: resource %q leaves the repo", rel, r)
			continue
		}
		if _, err := os.Stat(filepath.Join(repoRoot(t), filepath.FromSlash(target))); err != nil {
			t.Errorf("%s: resource %q names a path that doesn't exist", rel, r)
		}
	}
}

func TestLinksFindsEveryKindOfLink(t *testing.T) {
	text := "[a](a.md) [b](b.md \"title\") [c](<c.md>) ![d](d.png)\n[ref]: e.md \"t\"\n`[x](code.md)`\n"
	got := strings.Join(links(text), " ")
	if got != "a.md b.md c.md d.png e.md" {
		t.Fatalf("links() = %q", got)
	}
	if linkPath("ROADMAP.md?plain=1#top") != "ROADMAP.md" {
		t.Fatalf("linkPath() = %q", linkPath("ROADMAP.md?plain=1#top"))
	}
}

// HOUSE: the repo-root AGENTS.md, the discovery surface agents load on
// their own, points at the bundle, and its relative links resolve, into the
// bundle or out of it, such as to the roadmap.
func TestAgentsMdPointsAtTheBundle(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(repoRoot(t), "AGENTS.md"))
	if err != nil {
		t.Fatalf("no AGENTS.md at the repo root: %v", err)
	}
	text := string(b)
	if !strings.Contains(text, "](okf/index.md)") {
		t.Error("AGENTS.md doesn't link to okf/index.md")
	}
	for _, link := range links(text) {
		target := linkPath(link)
		if target == "" || strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
			continue
		}
		// A leading slash is the repo root, as GitHub reads it.
		rel := path.Clean(strings.TrimPrefix(target, "/"))
		if rel == ".." || strings.HasPrefix(rel, "../") {
			t.Errorf("AGENTS.md: link %s leaves the repo", link)
			continue
		}
		if _, err := os.Stat(filepath.Join(repoRoot(t), filepath.FromSlash(rel))); err != nil {
			t.Errorf("AGENTS.md: link %s does not resolve", link)
		}
	}
}
