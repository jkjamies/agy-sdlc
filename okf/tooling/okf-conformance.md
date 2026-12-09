---
type: Tooling
title: OKF conformance
description: The standalone scripts/okf validator that checks this bundle's structure, covering OKF v0.2 rules E1 to E8, diff-scoped verified.at freshness, and the line between structure and truth.
tags: [okf, conformance, tests]
resource: scripts/okf
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: human:jkjamies, at: 2026-10-14T14:25:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-18T15:52:00Z }, { by: agent:antigravity, at: 2026-11-30T15:30:00Z }, { by: agent:antigravity, at: 2026-12-09T22:03:00Z }]
---

# OKF conformance

`scripts/okf/` holds a standalone Go module (`okf-validate`, using
`gopkg.in/yaml.v3` and the shared taxonomy in `scripts/okf/taxonomy.go`), kept
outside the `agy-sdlc` module so the framework binaries never link a YAML
parser. `make docs-check` (part of `make ci`) and the `okf` job in
[CI](/tooling/ci-gates.md) run its unit tests (`go -C scripts/okf test ./...`)
and execute the validator (`go -C scripts/okf run .`, plus
`--diff-base HEAD^1` on pull requests) against `okf/` to enforce
[OKF format](/standards/okf-format.md) as strict pass/fail.

## Rules checklist (`E1`–`E8`)

| Rule | Title | Checks |
|---|---|---|
| `E1` | Frontmatter syntax & schema | every concept opens with a closed YAML frontmatter mapping, with no duplicate or unknown keys and strict string scalar types |
| `E2` | Concept type taxonomy | `type` is a non-empty canonical type from `scripts/okf/taxonomy.go` or a custom type declared in root `index.md`, with alias detection (`Platform-Package` → `Package`) |
| `E3` | Reserved & index files | root `index.md` declares `okf_version: "0.2"` and `bundle: agy-sdlc`; every directory has an `index.md`; subdirectory `index.md` files and `log.md` carry no frontmatter; `log.md` headings are valid `YYYY-MM-DD` dates in reverse-chronological order |
| `E4` | Required house metadata | `title`, `description`, unique lowercase `kebab-case` `tags`, `sensitivity`, `bundle`, `generated: { by, at }` (valid actor and UTC ISO 8601 date/timestamp, no legacy `timestamp`), and chronological `verified` with `max(verified.at) >= generated.at` |
| `E5` | Provenance & resources | optional `resource` resolves to an existing path inside the repo; optional `sources[]` and `usage_window` have valid schemas and resolving paths/URLs |
| `E6` | Lifecycle & freshness | `status` is `draft`, `stable` (default when omitted) or `deprecated`; `stable` requires `verified` with `max(verified.at) >= max(generated.at, sources[].last_modified)`; diff mode (`--diff-base` / `--changed-files`) requires modified `stable` concepts to advance `verified.at` strictly past base's latest `verified.at` (exempting `draft` and `deprecated`) and newly added concepts to carry a current `generated.at`; `stale_after` is in the future |
| `E7` | Progressive disclosure | body `# H1` matches `title` (`type: Template` excepted); every concept and subdirectory is listed once in its parent `index.md` via a bundle-absolute `/...` link with exact matching `description`; every concept is reachable in at most 3 hops from `/index.md` (enforced by both path depth and BFS over `index.md` links); all bundle-absolute links resolve |
| `E8` | Bundle boundary & isolation | all files stay inside the `okf/` root (rejecting directory and non-`.md` symlinks) and raw bundle files remain self-contained without referencing external agent skill paths outside `/tooling/skills.md` |

## Structure is the floor

Every check is mechanical. None can tell whether a concept is still true.
A concept that passes all of them can describe a function that was renamed
last week. That is the reader's duty, described in
[OKF format](/standards/okf-format.md): reading a concept is a chance to
verify it.
