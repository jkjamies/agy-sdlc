package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateRealRepoBundle(t *testing.T) {
	bundlePath, err := filepath.Abs(filepath.Join("..", "..", "okf"))
	if err != nil {
		t.Fatalf("resolve okf path: %v", err)
	}
	if !isDir(bundlePath) {
		t.Skipf("skipping real repo bundle test: %s not found", bundlePath)
	}
	var out bytes.Buffer
	rep, err := validateBundle(bundlePath, "okf", time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), &out)
	if err != nil {
		t.Fatalf("validateBundle error: %v", err)
	}
	if rep.Errors != 0 {
		t.Fatalf("expected 0 errors on repo bundle, got %d:\n%s", rep.Errors, out.String())
	}
	if rep.Concepts == 0 {
		t.Fatalf("expected concepts > 0, got 0")
	}
}

func seedValidRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	defaults := map[string]string{
		"src/pkg/file.go": "package pkg\n",
		"okf/index.md": `---
okf_version: "0.2"
bundle: test-bundle
---

# Index
* [standards](/standards/index.md) - Standards
* [tooling](/tooling/index.md) - Tooling
`,
		"okf/log.md": `## 2026-11-02
* Initial log entry.
`,
		"okf/standards/index.md": `# Standards
* [Demo](/standards/demo.md#overview) - Demo standard
`,
		"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
resource: src/pkg/file.go
tags: [demo, test]
sensitivity: internal
bundle: test-bundle
status: stable
stale_after: 2099-01-01
generated: { by: human:alice, at: 2026-11-01T12:00:00Z }
verified:
  - { by: agent:verifier, at: 2026-11-01T12:00:00Z }
  - by: human:bob
    at: 2026-11-02
sources:
  - resource: https://example.com/spec
    title: Spec
  - resource: /tooling/skills.md
usage_window:
  from: 2026-10-01
  to: 2026-11-01T00:00:00Z
---

# Demo

Link to [skills](/tooling/skills.md#section "Skills doc") and [` + "`CodeSymbol`" + `](/tooling/skills.md).

Inline code example ignored: ` + "`[ignored](relative.md)`" + `

` + "```markdown\n[ignored-fence](relative-in-fence.md)\n```" + `
`,
		"okf/tooling/index.md": `# Tooling
* [Agent skills](/tooling/skills.md) - Skills system
`,
		"okf/tooling/skills.md": `---
type: Tooling
title: Agent skills
description: Skills system
tags:
  - skills
sensitivity: public
bundle: test-bundle
status: draft
generated:
  by: human:alice
  at: 2026-11-01
verified: { by: agent:bot, at: 2026-11-01T00:00:00Z }
---

# Agent skills

Skills live in .agents/skills/ and reference [Demo](/standards/demo.md).
`,
	}
	for k, v := range files {
		if v == "<DELETE>" {
			delete(defaults, k)
		} else {
			defaults[k] = v
		}
	}
	for rel, content := range defaults {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	return filepath.Join(root, "okf")
}

func TestValidateSyntheticValidBundle(t *testing.T) {
	bundle := seedValidRepo(t, map[string]string{
		"okf/index.md": "---\r\nokf_version: \"0.2\"\r\nbundle: test-bundle\r\ntypes: [Custom-Flow]\r\n---\r\n\r\n# Index\r\n* [standards](/standards/index.md) - Standards\r\n* [tooling](/tooling/index.md) - Tooling\r\n",
		"okf/standards/index.md": `# Standards
* [Demo](/standards/demo.md) - Demo standard
* [Spec scaffold](/standards/scaffold.md) - Spec scaffold template
* [Custom](/standards/custom.md) - Custom service flow
`,
		"okf/standards/scaffold.md": `---
type: Template
title: Spec scaffold
description: Spec scaffold template
tags: [spec-template]
sensitivity: internal
bundle: test-bundle
generated: { by: process:scaffold-gen, at: 2026-11-01 }
verified: { by: reference_agent/gemini-2.5-pro, at: 2026-11-01T12:00:00Z }
---

# ADD: <feature name>

Template H1 is allowed to differ from frontmatter title.
` + "````markdown\n```go\n// [ignored](relative.md)\n```\n````\n",
		"okf/standards/custom.md": `---
type: Custom-Flow
title: Custom
description: Custom service flow
tags: [custom-flow, go]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-11-01T00:00:00Z }
verified: { by: human:alice, at: 2026-11-01 }
stale_after: 2026-12-01T12:00:00Z
sources:
  - resource: src/pkg/file.go
    id: src-1
    title: Source file
    author: alice
    usage_count: 3
    last_modified: 2026-11-01
---

# Custom

See [section](#local-anchor) and [Skills][skills-ref].

[skills-ref]: /tooling/skills.md
`,
	})
	var out bytes.Buffer
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	rep, err := validateBundle(bundle, "okf", now, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors != 0 {
		t.Fatalf("expected 0 errors, got %d:\n%s", rep.Errors, out.String())
	}
	if rep.RootBundle != "test-bundle" || rep.Concepts != 4 || rep.MaxHopDepth != 2 || rep.HumanVerified != 2 || rep.MachineVerified != 2 || rep.CustomTypes["Custom-Flow"] != 1 {
		t.Fatalf("unexpected report counters: %+v", rep)
	}
	for _, code := range []string{"E1", "E2", "E3", "E4", "E5", "E6", "E7", "E8"} {
		if !strings.Contains(out.String(), "✓ "+code) {
			t.Fatalf("expected output to contain checklist line '✓ %s', got:\n%s", code, out.String())
		}
	}
}

func TestValidateBundleFailureRules(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name      string
		overrides map[string]string
		wantSub   string
	}{
		{
			name: "E1 missing frontmatter",
			overrides: map[string]string{
				"okf/standards/demo.md": "# No frontmatter\n",
			},
			wantSub: "E1: standards/demo.md — no YAML frontmatter",
		},
		{
			name: "E1 unclosed frontmatter",
			overrides: map[string]string{
				"okf/standards/demo.md": "---\ntype: Standard\n# Unclosed\n",
			},
			wantSub: "E1: standards/demo.md — YAML frontmatter block not closed",
		},
		{
			name: "E1 duplicate YAML key",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
type: Architecture
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---
`,
			},
			wantSub: "E1: standards/demo.md — invalid YAML frontmatter: duplicate YAML key 'type'",
		},
		{
			name: "E2 empty quoted type",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: ""
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---
`,
			},
			wantSub: "E2: standards/demo.md — missing or empty 'type' field",
		},
		{
			name: "E3 missing directory index",
			overrides: map[string]string{
				"okf/standards/index.md": "<DELETE>",
			},
			wantSub: "E3: standards/index.md — missing index.md in directory",
		},
		{
			name: "E3 root index wrong okf_version and invalid bundle slug",
			overrides: map[string]string{
				"okf/index.md": `---
okf_version: 0.2
bundle: "Invalid Slug!"
---
* [standards](/standards/index.md)
* [tooling](/tooling/index.md)
`,
			},
			wantSub: `E3: index.md — bundle-root index.md must declare okf_version: "0.2"`,
		},
		{
			name: "E3 root custom type matching canonical type after separator normalization",
			overrides: map[string]string{
				"okf/index.md": `---
okf_version: "0.2"
bundle: test-bundle
types:
  - Type-Script
---
* [standards](/standards/index.md) — Standards
* [tooling](/tooling/index.md) — Tooling
`,
			},
			wantSub: "E3: index.md — custom type 'Type-Script' duplicates built-in canonical type 'TypeScript'",
		},
		{
			name: "E3 subdirectory index with frontmatter",
			overrides: map[string]string{
				"okf/standards/index.md": `---
title: Bad
---
* [Demo](/standards/demo.md)
`,
			},
			wantSub: "E3: standards/index.md — subdirectory index.md should not have frontmatter",
		},
		{
			name: "E3 log.md invalid calendar date heading",
			overrides: map[string]string{
				"okf/log.md": "## 2026-02-30\n* Impossible date\n",
			},
			wantSub: "E3: log.md — log.md date heading '2026-02-30' is not a valid YYYY-MM-DD calendar date",
		},
		{
			name: "E2 Platform-Package alias rejected",
			overrides: map[string]string{
				"okf/tooling/skills.md": `---
type: Platform-Package
title: Agent skills
description: Skills system
tags: [skills]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---

# Agent skills
`,
			},
			wantSub: "E2: tooling/skills.md — type 'Platform-Package' is an alias; use canonical type 'Package'",
		},
		{
			name: "E4 empty quoted title and empty tags list",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: ""
description: Demo
tags: []
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---
`,
			},
			wantSub: "E4: standards/demo.md — missing or empty required 'tags' field",
		},
		{
			name: "E4 bundle mismatch with root index",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: other-bundle
generated: { by: human:a, at: 2026-11-01 }
---
`,
			},
			wantSub: "E4: standards/demo.md — bundle 'other-bundle' does not match root index.md bundle 'test-bundle'",
		},
		{
			name: "E4 invalid sensitivity and legacy timestamp",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
tags: [a]
sensitivity: secret
bundle: test-bundle
timestamp: 2026-11-01
generated: { by: human:a, at: 2026-11-01 }
---
`,
			},
			wantSub: "E4: standards/demo.md — legacy 'timestamp' field is not allowed",
		},
		{
			name: "E4 invalid generated.at calendar date and verified.at clock",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-02-29T00:00:00Z }
verified: { by: human:b, at: 2026-11-01T25:00:00Z }
---
`,
			},
			wantSub: "E4: standards/demo.md — generated.at '2026-02-29T00:00:00Z' must be a valid ISO-8601 calendar date/timestamp",
		},
		{
			name: "E4 empty verified list",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
verified: []
---
`,
			},
			wantSub: "E4: standards/demo.md — 'verified' entry must include non-empty 'by' and 'at'",
		},
		{
			name: "E5 missing resource and broken source resource",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
resource: does/not/exist.go
tags: [a]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
sources:
  - title: Missing resource
---
`,
			},
			wantSub: "E5: standards/demo.md — declared resource 'does/not/exist.go' does not exist in repo",
		},
		{
			name: "E6 invalid status and expired stale_after",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: test-bundle
status: archived
stale_after: 2026-11-02
generated: { by: human:a, at: 2026-11-01 }
---
`,
			},
			wantSub: "E6: standards/demo.md — content is STALE (stale_after: 2026-11-02)",
		},
		{
			name: "E6 non-date stale_after",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: test-bundle
stale_after: not-a-date
generated: { by: human:a, at: 2026-11-01 }
---
`,
			},
			wantSub: "E6: standards/demo.md — stale_after 'not-a-date' must be a valid YYYY-MM-DD calendar date",
		},
		{
			name: "E7 relative link and broken bundle-absolute link",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---

See [rel](other.md) and [missing](/standards/missing.md).
`,
			},
			wantSub: "E7: standards/demo.md — relative/shorthand link 'other.md' is not allowed",
		},
		{
			name: "E7 concept not listed in directory index",
			overrides: map[string]string{
				"okf/standards/index.md": "# Standards\n",
			},
			wantSub: "E7: standards/demo.md — concept not listed as '/standards/demo.md' in standards/index.md",
		},
		{
			name: "E7 titled relative and broken links caught",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [a]
sensitivity: internal
bundle: test-bundle
status: draft
generated: { by: human:a, at: 2026-11-01 }
---

# Demo

See [broken](/standards/missing.md "Missing title").
`,
			},
			wantSub: "E7: standards/demo.md — bundle-absolute link /standards/missing.md does not resolve",
		},
		{
			name: "E7 reference-style broken bundle-absolute link caught",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [a]
sensitivity: internal
bundle: test-bundle
status: draft
generated: { by: human:a, at: 2026-11-01 }
---

# Demo

See [missing][ref].

[ref]: /standards/missing.md
`,
			},
			wantSub: "E7: standards/demo.md — bundle-absolute link /standards/missing.md does not resolve",
		},
		{
			name: "E7 reference-style relative link caught",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [a]
sensitivity: internal
bundle: test-bundle
status: draft
generated: { by: human:a, at: 2026-11-01 }
---

# Demo

See [rel][ref].

[ref]: relative.md
`,
			},
			wantSub: "E7: standards/demo.md — relative/shorthand link 'relative.md' is not allowed",
		},
		{
			name: "E8 concept referencing .agents/skills outside tooling/skills.md",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo
tags: [a]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---

Do not cite .agents/skills/foo/SKILL.md here.
`,
			},
			wantSub: "E8: standards/demo.md — bundle file references '.agents/skills'",
		},
		{
			name: "E8 index.md referencing .agents/skills",
			overrides: map[string]string{
				"okf/standards/index.md": `# Standards
* [Demo](/standards/demo.md#overview) - Demo standard

See .agents/skills/update-okf/SKILL.md.
`,
			},
			wantSub: "E8: standards/index.md — bundle file references '.agents/skills'",
		},
		{
			name: "E8 log.md referencing .agents/skills",
			overrides: map[string]string{
				"okf/log.md": `## 2026-11-02
* Added skills under .agents/skills/.
`,
			},
			wantSub: "E8: log.md — bundle file references '.agents/skills'",
		},
		{
			name: "E5 invalid usage_window and broken bundle-absolute sources resource",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [a]
sensitivity: internal
bundle: test-bundle
status: deprecated
generated: { by: human:a, at: 2026-11-01 }
sources:
  - resource: /tooling/missing.md
usage_window:
  from: 2026-02-30
  to: 2026-11-01
---

# Demo
`,
			},
			wantSub: "E5: standards/demo.md — 'usage_window' must include valid ISO-8601 'from' and 'to' dates/timestamps",
		},
		{
			name: "E1 unknown frontmatter key and non-string scalar",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: 12345
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
tpye: typo
---

# 12345
`,
			},
			wantSub: "E1: standards/demo.md — unknown frontmatter key 'tpye'",
		},
		{
			name: "E2 alias type Kotlin Multiplatform",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Kotlin Multiplatform
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---

# Demo
`,
			},
			wantSub: "E2: standards/demo.md — type 'Kotlin Multiplatform' is an alias; use canonical type 'KMP'",
		},
		{
			name: "E2 alias type C# and ts and Backend-For-Frontend",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: "C#"
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---

# Demo
`,
			},
			wantSub: "E2: standards/demo.md — type 'C#' is an alias; use canonical type 'CSharp'",
		},
		{
			name: "E2 case-mismatch canonical type and unknown type",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---

# Demo
`,
			},
			wantSub: "E2: standards/demo.md — unknown type 'standard' (did you mean 'Standard'?)",
		},
		{
			name: "E2 separator-normalized canonical suggestion (Type-Script -> TypeScript)",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Type-Script
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---

# Demo
`,
			},
			wantSub: "E2: standards/demo.md — unknown type 'Type-Script' (did you mean 'TypeScript'?)",
		},
		{
			name: "E3 unused custom type and colliding custom type in root index",
			overrides: map[string]string{
				"okf/index.md": `---
okf_version: "0.2"
bundle: test-bundle
types: [Unused-Type, KMP, bad_format]
---

# Index
* [standards](/standards/index.md) - Standards
* [tooling](/tooling/index.md) - Tooling
`,
			},
			wantSub: "E3: index.md — custom type 'Unused-Type' declared in root index.md is unused by any concept",
		},
		{
			name: "E3 log.md out of reverse-chronological order",
			overrides: map[string]string{
				"okf/log.md": "## 2026-10-01\n* Older first\n\n## 2026-11-02\n* Newer second\n",
			},
			wantSub: "E3: log.md — log.md date heading '2026-11-02' is out of reverse-chronological order (follows '2026-10-01')",
		},
		{
			name: "E4 non-kebab tag and duplicate tag",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [Bad_Tag, demo, demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:a, at: 2026-11-01 }
---

# Demo
`,
			},
			wantSub: "E4: standards/demo.md — tag 'Bad_Tag' must be lowercase kebab-case",
		},
		{
			name: "E4 invalid actor format and verified.at earlier than generated.at",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-11-02T00:00:00Z }
verified: { by: human:bob, at: 2026-11-01T00:00:00Z }
---

# Demo
`,
			},
			wantSub: "E4: standards/demo.md — latest verified.at '2026-11-01T00:00:00Z' is earlier than generated.at '2026-11-02T00:00:00Z' (cannot be verified before creation)",
		},
		{
			name: "E4 verified list out of chronological order",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-10-01 }
verified:
  - { by: human:alice, at: 2026-11-02 }
  - { by: human:bob, at: 2026-10-15 }
---

# Demo
`,
			},
			wantSub: "E4: standards/demo.md — verified entry '2026-10-15' is out of chronological order (follows '2026-11-02')",
		},
		{
			name: "E6 status stable without verified",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
status: stable
generated: { by: human:alice, at: 2026-11-01 }
---

# Demo
`,
			},
			wantSub: "E6: standards/demo.md — status cannot be 'stable' without 'verified' field; verify or set 'status: draft'",
		},
		{
			name: "E6 omitted status defaults to stable and requires verified",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-11-01 }
---

# Demo
`,
			},
			wantSub: "E6: standards/demo.md — status cannot be 'stable' without 'verified' field; verify or set 'status: draft'",
		},
		{
			name: "E6 status stable when verified predates sources.last_modified",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
status: stable
generated: { by: human:alice, at: 2026-10-01 }
verified: { by: human:bob, at: 2026-10-15 }
sources:
  - resource: src/pkg/file.go
    last_modified: 2026-11-01
---

# Demo
`,
			},
			wantSub: "E6: standards/demo.md — status cannot be 'stable' when latest verified.at '2026-10-15' predates sources.last_modified '2026-11-01'; re-verify or set 'status: draft'",
		},
		{
			name: "E6 stale_after timestamp in the past",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
status: draft
generated: { by: human:alice, at: 2026-10-01 }
stale_after: 2026-11-01T12:00:00Z
---

# Demo
`,
			},
			wantSub: "E6: standards/demo.md — content is STALE (stale_after: 2026-11-01T12:00:00Z)",
		},
		{
			name: "E4 invalid generated.by actor",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: alice, at: 2026-11-01 }
---

# Demo
`,
			},
			wantSub: "E4: standards/demo.md — generated.by 'alice' must match actor format",
		},
		{
			name: "E5 usage_window without sources and from after to",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-11-01 }
usage_window:
  from: 2026-11-05
  to: 2026-11-01
---

# Demo
`,
			},
			wantSub: "E5: standards/demo.md — 'usage_window' requires 'sources' to be present",
		},
		{
			name: "E5 sources repo-relative resource missing and negative usage_count",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-11-01 }
sources:
  - resource: src/pkg/missing.go
    usage_count: -1
---

# Demo
`,
			},
			wantSub: "E5: standards/demo.md — sources resource 'src/pkg/missing.go' does not exist in repo",
		},
		{
			name: "E7 H1 mismatch and index description mismatch",
			overrides: map[string]string{
				"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Different description
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-11-01 }
---

# Wrong Heading
`,
			},
			wantSub: "E7: standards/demo.md — concept H1 'Wrong Heading' does not match frontmatter title 'Demo'",
		},
		{
			name: "E7 duplicate entry in directory index.md",
			overrides: map[string]string{
				"okf/standards/index.md": `# Standards
* [Demo](/standards/demo.md) - Demo standard
* [Demo duplicate](/standards/demo.md) - Demo standard
`,
			},
			wantSub: "E7: standards/index.md — duplicate index entry for '/standards/demo.md'",
		},
		{
			name: "E7 concept exceeds 3-hop index hierarchy depth",
			overrides: map[string]string{
				"okf/standards/index.md": `# Standards
* [Demo](/standards/demo.md) - Demo standard
* [sub](/standards/sub/index.md) - Subdir
`,
				"okf/standards/sub/index.md": `# Sub
* [nested](/standards/sub/nested/index.md) - Nested
`,
				"okf/standards/sub/nested/index.md": `# Nested
* [Too deep](/standards/sub/nested/deep.md) - Too deep concept
`,
				"okf/standards/sub/nested/deep.md": `---
type: Standard
title: Too deep
description: Too deep concept
tags: [deep]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-11-01 }
---

# Too deep
`,
			},
			wantSub: "E7: standards/sub/nested/deep.md — concept is 4 index hops from /index.md (exceeds 3-hop progressive-disclosure limit)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bundle := seedValidRepo(t, tc.overrides)
			var out bytes.Buffer
			rep, err := validateBundle(bundle, "okf", now, &out)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rep.Errors == 0 {
				t.Fatalf("expected validation errors, got 0:\n%s", out.String())
			}
			if !strings.Contains(out.String(), tc.wantSub) {
				t.Fatalf("expected output to contain %q, got:\n%s", tc.wantSub, out.String())
			}
		})
	}
}

func TestRunAndResolveBundlePath(t *testing.T) {
	bundle := seedValidRepo(t, nil)
	repoRoot := filepath.Dir(bundle)

	t.Chdir(repoRoot)
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("expected exit code 0 with default okf resolution from repoRoot, got %d (stderr: %s, stdout: %s)", code, stderr.String(), stdout.String())
	}

	scriptsOKFDir := filepath.Join(repoRoot, "scripts", "okf")
	if err := os.MkdirAll(scriptsOKFDir, 0o755); err != nil {
		t.Fatalf("mkdir scripts/okf: %v", err)
	}
	t.Chdir(scriptsOKFDir)
	stdout.Reset()
	stderr.Reset()
	if code := run(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("expected exit code 0 with ../../okf resolution from scripts/okf, got %d (stderr: %s, stdout: %s)", code, stderr.String(), stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"nonexistent-dir"}, &stdout, &stderr); code != 1 {
		t.Fatalf("expected exit code 1 for nonexistent directory, got %d", code)
	}
	if !strings.Contains(stderr.String(), "is not a directory") {
		t.Fatalf("expected 'is not a directory' error, got %q", stderr.String())
	}

	badBundle := seedValidRepo(t, map[string]string{
		"okf/standards/demo.md": "# Missing frontmatter\n",
	})
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{badBundle}, &stdout, &stderr); code != 1 {
		t.Fatalf("expected exit code 1 for invalid bundle, got %d", code)
	}
}

func TestDiffFreshnessValidation(t *testing.T) {
	bundle := seedValidRepo(t, nil)
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)

	// 1. Modified stable concept in --changed-files with older verified.at (2026-11-02 < 2026-11-04) fails E6.
	var out bytes.Buffer
	rep, err := validateBundleWithOptions(bundle, "okf", now, validateOptions{
		changedFiles: []string{"M\tokf/standards/demo.md"},
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || !strings.Contains(out.String(), "E6: standards/demo.md — concept modified in diff with status 'stable' must update 'verified.at'") {
		t.Fatalf("expected E6 diff freshness error on unmodified verified.at, got:\n%s", out.String())
	}

	// 2. Modified concept in --changed-files with status: draft passes E6 even with older verified.at.
	out.Reset()
	rep, err = validateBundleWithOptions(bundle, "okf", now, validateOptions{
		changedFiles: []string{"okf/tooling/skills.md"},
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors != 0 || rep.DiffConceptsChecked != 1 {
		t.Fatalf("expected draft concept in diff to pass E6, got errors=%d diffChecked=%d:\n%s", rep.Errors, rep.DiffConceptsChecked, out.String())
	}

	// 3. Added concept in --changed-files with stale generated.at (2026-11-01 < 2026-11-04) fails E6, including Template concepts.
	out.Reset()
	rep, err = validateBundleWithOptions(bundle, "okf", now, validateOptions{
		changedFiles: []string{"A\tstandards/demo.md"},
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || !strings.Contains(out.String(), "E6: standards/demo.md — newly added concept in diff has stale generated.at '2026-11-01T12:00:00Z' (must be >= 2026-11-04)") {
		t.Fatalf("expected E6 stale generated.at error on added concept, got:\n%s", out.String())
	}

	tmplBundle := seedValidRepo(t, map[string]string{
		"okf/standards/index.md": "# Standards\n* [Demo](/standards/demo.md#overview) - Demo standard\n* [Scaffold](/standards/scaffold.md) - Spec scaffold\n",
		"okf/standards/scaffold.md": `---
type: Template
title: Scaffold
description: Spec scaffold
tags: [template]
sensitivity: internal
bundle: test-bundle
status: draft
generated: { by: human:alice, at: 2026-11-01 }
---

# ADD: <feature>
`,
	})
	out.Reset()
	rep, err = validateBundleWithOptions(tmplBundle, "okf", now, validateOptions{
		changedFiles: []string{"A\tstandards/scaffold.md"},
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || !strings.Contains(out.String(), "E6: standards/scaffold.md — newly added concept in diff has stale generated.at '2026-11-01' (must be >= 2026-11-04)") {
		t.Fatalf("expected E6 stale generated.at error on added Template concept, got:\n%s", out.String())
	}

	// 4. Real git repo with --diff-base testing base vs modified/added concepts.
	if _, lerr := exec.LookPath("git"); lerr != nil {
		t.Skipf("skipping --diff-base checks: git not found: %v", lerr)
	}
	repoRoot := filepath.Dir(bundle)
	gitEnv := cleanGitEnv(
		"GIT_ALLOW_PROTOCOL=file",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_AUTHOR_DATE=2026-11-02T12:00:00Z",
		"GIT_COMMITTER_DATE=2026-11-02T12:00:00Z",
	)
	runGitCmd := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repoRoot}, args...)...)
		groupCmd(cmd, 5*time.Second)
		cmd.Env = gitEnv
		if b, gerr := cmd.CombinedOutput(); gerr != nil {
			t.Fatalf("git %v failed: %v\n%s", args, gerr, string(b))
		}
	}
	runGitCmd("init")
	runGitCmd("add", ".")
	hooksDir := t.TempDir()
	runGitCmd("-c", "core.hooksPath="+hooksDir, "-c", "commit.gpgsign=false", "commit", "-m", "initial")

	// Modify demo.md without bumping verified.at -> should fail against HEAD.
	demoPath := filepath.Join(bundle, "standards", "demo.md")
	origDemo, err := os.ReadFile(demoPath)
	if err != nil {
		t.Fatalf("read demo.md: %v", err)
	}
	if err := os.WriteFile(demoPath, append(origDemo, []byte("\nExtra paragraph.\n")...), 0o644); err != nil {
		t.Fatalf("write demo.md: %v", err)
	}

	out.Reset()
	rep, err = validateBundleWithOptions(bundle, "okf", now, validateOptions{
		diffBase: "HEAD",
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || !strings.Contains(out.String(), "E6: standards/demo.md — concept modified in diff with status 'stable' must update 'verified.at'") {
		t.Fatalf("expected E6 diff error when verified.at not bumped vs HEAD, got:\n%s", out.String())
	}

	// Bump verified.at to 2026-11-03 (newer than base 2026-11-02, even when 'now' is 2026-11-04) -> should pass!
	bumpedDemo := strings.Replace(string(origDemo), "at: 2026-11-02", "at: 2026-11-03T00:00:00Z", 1) + "\nExtra paragraph.\n"
	if err := os.WriteFile(demoPath, []byte(bumpedDemo), 0o644); err != nil {
		t.Fatalf("write bumped demo.md: %v", err)
	}
	out.Reset()
	rep, err = validateBundleWithOptions(bundle, "okf", now, validateOptions{
		diffBase: "HEAD",
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors != 0 || rep.DiffConceptsChecked != 1 {
		t.Fatalf("expected bumped verified.at to pass --diff-base HEAD, got errors=%d:\n%s", rep.Errors, out.String())
	}

	// 5. Replacing date-only base (2026-11-02 -> parsed as 23:59:59Z) with 2026-11-02T23:59:59Z does not advance verified.at and fails E6.
	sameDayDemo := strings.Replace(string(origDemo), "at: 2026-11-02", "at: 2026-11-02T23:59:59Z", 1) + "\nExtra paragraph.\n"
	if err := os.WriteFile(demoPath, []byte(sameDayDemo), 0o644); err != nil {
		t.Fatalf("write sameDayDemo: %v", err)
	}
	out.Reset()
	rep, err = validateBundleWithOptions(bundle, "okf", now, validateOptions{
		diffBase: "HEAD",
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || !strings.Contains(out.String(), "E6: standards/demo.md — concept modified in diff with status 'stable' must update 'verified.at'") {
		t.Fatalf("expected non-advancing same-day timestamp to fail E6, got:\n%s", out.String())
	}

	// 6. Advancing a full RFC3339 timestamp on the same prior day (T10:00:00Z -> T12:00:00Z) passes even when now is two days later.
	baseT10 := strings.Replace(string(origDemo), "at: 2026-11-02", "at: 2026-11-02T10:00:00Z", 1)
	if err := os.WriteFile(demoPath, []byte(baseT10), 0o644); err != nil {
		t.Fatalf("write baseT10: %v", err)
	}
	runGitCmd("add", ".")
	runGitCmd("-c", "core.hooksPath="+hooksDir, "-c", "commit.gpgsign=false", "commit", "-m", "set T10 base")
	bumpedT12 := strings.Replace(baseT10, "at: 2026-11-02T10:00:00Z", "at: 2026-11-02T12:00:00Z", 1) + "\nExtra paragraph.\n"
	if err := os.WriteFile(demoPath, []byte(bumpedT12), 0o644); err != nil {
		t.Fatalf("write bumpedT12: %v", err)
	}
	out.Reset()
	rep, err = validateBundleWithOptions(bundle, "okf", now, validateOptions{
		diffBase: "HEAD",
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors != 0 || rep.DiffConceptsChecked != 1 {
		t.Fatalf("expected T10 -> T12 same-day bump to pass E6 two days later, got errors=%d:\n%s", rep.Errors, out.String())
	}

	// 7. When base already has today's date (2026-11-04T00:00:00Z), modifying without advancing fails E6; advancing to T01:00:00Z passes.
	baseToday := strings.Replace(string(origDemo), "at: 2026-11-02", "at: 2026-11-04T00:00:00Z", 1)
	if err := os.WriteFile(demoPath, []byte(baseToday), 0o644); err != nil {
		t.Fatalf("write baseToday: %v", err)
	}
	runGitCmd("add", ".")
	runGitCmd("-c", "core.hooksPath="+hooksDir, "-c", "commit.gpgsign=false", "commit", "-m", "set today base")
	unbumpedToday := baseToday + "\nExtra paragraph.\n"
	if err := os.WriteFile(demoPath, []byte(unbumpedToday), 0o644); err != nil {
		t.Fatalf("write unbumpedToday: %v", err)
	}
	out.Reset()
	rep, err = validateBundleWithOptions(bundle, "okf", now, validateOptions{
		diffBase: "HEAD",
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || !strings.Contains(out.String(), "E6: standards/demo.md — concept modified in diff with status 'stable' must update 'verified.at'") {
		t.Fatalf("expected unchanged today verified.at to fail E6, got:\n%s", out.String())
	}
	bumpedToday := strings.Replace(baseToday, "at: 2026-11-04T00:00:00Z", "at: 2026-11-04T01:00:00Z", 1) + "\nExtra paragraph.\n"
	if err := os.WriteFile(demoPath, []byte(bumpedToday), 0o644); err != nil {
		t.Fatalf("write bumpedToday: %v", err)
	}
	out.Reset()
	rep, err = validateBundleWithOptions(bundle, "okf", now, validateOptions{
		diffBase: "HEAD",
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors != 0 || rep.DiffConceptsChecked != 1 {
		t.Fatalf("expected bumped today timestamp (T00 -> T01) to pass E6, got errors=%d:\n%s", rep.Errors, out.String())
	}

	// Restore valid bumped demo and test flag ordering after positional argument in run().
	if err := os.WriteFile(demoPath, []byte(bumpedToday), 0o644); err != nil {
		t.Fatalf("restore bumped demo.md: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{bundle, "--diff-base", "HEAD"}, &stdout, &stderr); code != 0 {
		t.Fatalf("expected run(bundle, --diff-base, HEAD) to succeed with trailing flags, got code=%d stderr=%s stdout=%s", code, stderr.String(), stdout.String())
	}
}

func TestEnterpriseSharedWorkflowAdversarial(t *testing.T) {
	now := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)

	// 1. Nested monorepo bundle (docs/okf) resolves repo-root resources via .git and isolates sibling bundles in --changed-files.
	monoRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(monoRoot, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	monoFiles := map[string]string{
		"go/internal/svc.go": "package internal\n",
		"docs/okf/index.md": `---
okf_version: "0.2"
bundle: docs-bundle
---

# Index
* [standards](/standards/index.md) - Standards
`,
		"docs/okf/log.md": "## 2026-11-02\n* Initial.\n",
		"docs/okf/standards/index.md": `# Standards
* [Demo](/standards/demo.md#overview "Demo \"title\""  ) - Demo standard
`,
		"docs/okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
resource: go/internal/svc.go
tags: [demo]
sensitivity: internal
bundle: docs-bundle
status: stable
generated: { by: human:alice, at: 2026-11-01 }
verified: { by: human:bob, at: 2026-11-02 }
---

# Demo

Double-backtick inline code with nested backtick and relative link ignored: ` + "`` `[ignored](relative.md)` ``" + `
`,
		"services/other/okf/standards/demo.md": "unrelated sibling file\n",
	}
	for rel, content := range monoFiles {
		full := filepath.Join(monoRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}

	nestedBundle := filepath.Join(monoRoot, "docs", "okf")
	var out bytes.Buffer
	// Changed file in sibling bundle services/other/okf/standards/demo.md must NOT trigger E6 on docs/okf!
	rep, err := validateBundleWithOptions(nestedBundle, "docs/okf", now, validateOptions{
		changedFiles: []string{"M\tservices/other/okf/standards/demo.md"},
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error on nested monorepo bundle: %v", err)
	}
	if rep.Errors != 0 || rep.DiffConceptsChecked != 0 {
		t.Fatalf("expected 0 errors and 0 diff concepts checked when sibling bundle changed, got errors=%d diff=%d:\n%s", rep.Errors, rep.DiffConceptsChecked, out.String())
	}

	// Changed file in docs/okf/standards/demo.md (passed as repo-relative path) when invoked with absolute bundle path MUST match!
	out.Reset()
	rep, err = validateBundleWithOptions(nestedBundle, nestedBundle, now, validateOptions{
		changedFiles: []string{"M\tdocs/okf/standards/demo.md"},
	}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || rep.DiffConceptsChecked != 1 {
		t.Fatalf("expected repo-relative changed file to match nested bundle and fail E6, got errors=%d diff=%d:\n%s", rep.Errors, rep.DiffConceptsChecked, out.String())
	}

	// 2. Subdirectory log.md and empty root log.md fail E3.
	subLogBundle := seedValidRepo(t, map[string]string{
		"okf/log.md":           "",
		"okf/standards/log.md": "## 2026-11-02\n* Bad location\n",
	})
	out.Reset()
	rep, err = validateBundle(subLogBundle, "custom-okf", now, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "E3: log.md — log.md has no ISO 8601 date headings") || !strings.Contains(got, "E3: standards/log.md — reserved file log.md is only allowed at the bundle root") {
		t.Fatalf("expected E3 errors for empty root log.md and subdirectory log.md, got:\n%s", got)
	}

	// 3. Symlink escaping bundle/repo root is rejected.
	symlinkBundle := seedValidRepo(t, nil)
	outsideFile := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outsideFile, []byte("# Outside\n"), 0o644); err != nil {
		t.Fatalf("write outside.md: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(symlinkBundle, "standards", "escape.md")); err == nil {
		out.Reset()
		rep, err = validateBundle(symlinkBundle, "okf", now, &out)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rep.Errors == 0 || !strings.Contains(out.String(), "E8: standards/escape.md — bundle file resolves outside the OKF root directory") {
			t.Fatalf("expected E8 error for symlinked concept escaping bundle, got:\n%s", out.String())
		}
	}

	// 4. Relative link with escaped quotes in title is still caught by checkMarkdownLinks (E7).
	escapedLinkBundle := seedValidRepo(t, map[string]string{
		"okf/standards/demo.md": `---
type: Standard
title: Demo
description: Demo standard
tags: [demo]
sensitivity: internal
bundle: test-bundle
generated: { by: human:alice, at: 2026-11-01 }
verified: { by: human:bob, at: 2026-11-02 }
---

# Demo

Invalid link with escaped title and trailing spaces: [bad](relative.md "title \"and\" more"  ).

Invalid link with multi-line title: [bad2](multiline-relative.md "first line
second line").

Blank-line-separated non-link text is not a link: [label](
blank-line-nonlink

"not a link title")

Blank line inside title is not a link: [label2](blank-title-nonlink "line one

line two")
`,
	})
	out.Reset()
	rep, err = validateBundle(escapedLinkBundle, "okf", now, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got = out.String()
	wantRel := strings.Contains(got, "E7: standards/demo.md — relative/shorthand link 'relative.md' is not allowed")
	wantMulti := strings.Contains(got, "E7: standards/demo.md — relative/shorthand link 'multiline-relative.md' is not allowed")
	hasBlank := strings.Contains(got, "blank-line-nonlink") || strings.Contains(got, "blank-title-nonlink")
	if rep.Errors != 2 || !wantRel || !wantMulti || hasBlank {
		t.Fatalf("expected relative.md and multiline-relative.md E7 errors and blank-line non-links to be ignored, got errors=%d:\n%s", rep.Errors, got)
	}
	if p := parseIndexEntries("* [Demo](\n\n/standards/demo.md) - Demo standard\n"); len(p.descriptions) != 0 {
		t.Fatalf("expected blank-line-separated index entry to be rejected, got %v", p.descriptions)
	}

	// 5. Trailing YAML documents or syntax errors after '...' fail E1.
	trailingSyntaxBundle := seedValidRepo(t, map[string]string{
		"okf/standards/demo.md": "---\ntype: Standard\ntitle: Demo\ndescription: Demo standard\ntags: [demo]\nsensitivity: internal\nbundle: test-bundle\ngenerated: { by: human:alice, at: 2026-11-01 }\nverified: { by: human:bob, at: 2026-11-02 }\n...\nextra: true\n---\n\n# Demo\n",
	})
	out.Reset()
	rep, err = validateBundle(trailingSyntaxBundle, "okf", now, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || !strings.Contains(out.String(), "E1: standards/demo.md — invalid YAML frontmatter") {
		t.Fatalf("expected E1 trailing YAML syntax error, got:\n%s", out.String())
	}
	trailingDocBundle := seedValidRepo(t, map[string]string{
		"okf/standards/demo.md": "---\ntype: Standard\ntitle: Demo\ndescription: Demo standard\ntags: [demo]\nsensitivity: internal\nbundle: test-bundle\ngenerated: { by: human:alice, at: 2026-11-01 }\nverified: { by: human:bob, at: 2026-11-02 }\n...\n--- {extra: true}\n---\n\n# Demo\n",
	})
	out.Reset()
	rep, err = validateBundle(trailingDocBundle, "okf", now, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rep.Errors == 0 || !strings.Contains(out.String(), "frontmatter must contain a single YAML document") {
		t.Fatalf("expected E1 trailing YAML document error, got:\n%s", out.String())
	}

	// 6. Symlinked bundle root traverses the real bundle, while directory symlinks inside fail E8.
	realBundle := seedValidRepo(t, map[string]string{
		"okf/standards/demo.md": "invalid-no-frontmatter\n",
	})
	bundleLink := filepath.Join(t.TempDir(), "okf-link")
	if err := os.Symlink(realBundle, bundleLink); err == nil {
		out.Reset()
		rep, err = validateBundle(bundleLink, "okf-link", now, &out)
		if err != nil {
			t.Fatalf("unexpected error on symlinked bundle root: %v", err)
		}
		if rep.Errors == 0 {
			t.Fatal("expected symlinked bundle root to traverse and report errors")
		}
	}
	dirLinkBundle := seedValidRepo(t, nil)
	if err := os.Symlink(filepath.Join(dirLinkBundle, "standards"), filepath.Join(dirLinkBundle, "linked-dir")); err == nil {
		out.Reset()
		rep, err = validateBundle(dirLinkBundle, "okf", now, &out)
		if err != nil {
			t.Fatalf("unexpected error on directory symlink inside bundle: %v", err)
		}
		if rep.Errors == 0 || !strings.Contains(out.String(), "E8: linked-dir — directory or non-markdown symlink is not allowed in OKF bundle") {
			t.Fatalf("expected E8 error for directory symlink inside bundle, got:\n%s", out.String())
		}
	}

	// 7. NUL-delimited Git path parser preserves unusual filenames and rename pairs.
	recs := parseGitDiffNameStatusZ([]byte("M\x00standards/guide\"draft.md\x00R100\x00standards/old\"name.md\x00standards/new\"name.md\x00"))
	if len(recs) != 2 || recs[0].path != "standards/guide\"draft.md" || recs[1].oldPath != "standards/old\"name.md" || recs[1].path != "standards/new\"name.md" {
		t.Fatalf("parseGitDiffNameStatusZ = %+v", recs)
	}
}
