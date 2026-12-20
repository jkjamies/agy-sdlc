package publish

import (
	"slices"
	"testing"
)

func TestMatchTemplatePaths(t *testing.T) {
	t.Parallel()
	files := []string{
		"README.md",
		".github/PULL_REQUEST_TEMPLATE/feature.md",
		".github/pull_request_template/bug_fix.md",
		".github/PULL_REQUEST_TEMPLATE.md",
		"docs/pull_request_template.md",
		"docs/PULL_REQUEST_TEMPLATE/chore.md",
		"docs/PULL_REQUEST_TEMPLATE/nested/ignored.md",
		"PULL_REQUEST_TEMPLATE.md",
		"PULL_REQUEST_TEMPLATE/not-markdown.txt",
		"/abs/pull_request_template.md",
	}
	got := MatchTemplatePaths(files)
	want := []string{
		".github/PULL_REQUEST_TEMPLATE.md",
		"PULL_REQUEST_TEMPLATE.md",
		"docs/pull_request_template.md",
		".github/PULL_REQUEST_TEMPLATE/feature.md",
		".github/pull_request_template/bug_fix.md",
		"docs/PULL_REQUEST_TEMPLATE/chore.md",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("MatchTemplatePaths = %v\nwant %v", got, want)
	}
}

func TestSelectPRTemplate(t *testing.T) {
	t.Parallel()
	if _, ok := SelectPRTemplate(nil, "bugfix", ""); ok {
		t.Fatal("expected false for empty template list")
	}
	multi := []PRTemplate{
		{Path: ".github/PULL_REQUEST_TEMPLATE/bug_fix.md", Name: "bug_fix.md", Content: "# Bug Fix\n- [ ] Fixed"},
		{Path: ".github/PULL_REQUEST_TEMPLATE/feature.md", Name: "feature.md", Content: "# Feature Request\n"},
		{Path: ".github/PULL_REQUEST_TEMPLATE/docs.md", Name: "docs.md", Content: "# Documentation\n"},
		{Path: ".github/PULL_REQUEST_TEMPLATE/deps.md", Name: "deps.md", Content: "# Dependency Upgrade\n"},
	}

	if tpl, ok := SelectPRTemplate(multi, "bugfix", ""); !ok || tpl.Name != "bug_fix.md" {
		t.Fatalf("bugfix selected %+v, %v", tpl, ok)
	}
	if tpl, ok := SelectPRTemplate(multi, "feature", ""); !ok || tpl.Name != "feature.md" {
		t.Fatalf("feature selected %+v, %v", tpl, ok)
	}
	if tpl, ok := SelectPRTemplate(multi, "docs", ""); !ok || tpl.Name != "docs.md" {
		t.Fatalf("docs selected %+v, %v", tpl, ok)
	}
	if tpl, ok := SelectPRTemplate(multi, "deps", ""); !ok || tpl.Name != "deps.md" {
		t.Fatalf("deps selected %+v, %v", tpl, ok)
	}
	// Unknown kind with no default template must NOT force bug_fix.md!
	if tpl, ok := SelectPRTemplate(multi, "other", ""); ok {
		t.Fatalf("expected no forced template for 'other', got %+v", tpl)
	}
	// With generic default present, falls back to default.
	withDefault := append(slices.Clone(multi), PRTemplate{Path: ".github/PULL_REQUEST_TEMPLATE/default.md", Name: "default.md", Content: "# General PR"})
	if tpl, ok := SelectPRTemplate(withDefault, "other", ""); !ok || tpl.Name != "default.md" {
		t.Fatalf("expected default.md fallback, got %+v, %v", tpl, ok)
	}
	// Explicit override matches by basename or full path.
	if tpl, ok := SelectPRTemplate(multi, "bugfix", "feature.md"); !ok || tpl.Name != "feature.md" {
		t.Fatalf("override selected %+v, %v", tpl, ok)
	}
	if _, ok := SelectPRTemplate(multi, "bugfix", "missing.md"); ok {
		t.Fatal("expected false for missing override")
	}
	// Single template is always selected.
	single := []PRTemplate{{Path: ".github/pull_request_template.md", Name: "pull_request_template.md", Content: "## Summary"}}
	if tpl, ok := SelectPRTemplate(single, "other", ""); !ok || tpl.Path != single[0].Path {
		t.Fatalf("single template selected %+v, %v", tpl, ok)
	}
}
