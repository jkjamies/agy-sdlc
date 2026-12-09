---
type: Standard
title: OKF format
description: This bundle's format contract, covering what OKF v0.2 requires, the house profile on top of it, the root AGENTS.md, and the duty to verify what you read.
tags: [okf, format, frontmatter, conventions]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-17T17:51:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-11T01:50:00Z }
  - { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
sources:
  - resource: https://github.com/GoogleCloudPlatform/knowledge-catalog/blob/main/okf/SPEC.md
    title: Open Knowledge Format Specification v0.2
---

# OKF format

This bundle is written in the Open Knowledge Format, version 0.2, as defined
by `SPEC.md` in
[GoogleCloudPlatform/knowledge-catalog](https://github.com/GoogleCloudPlatform/knowledge-catalog/blob/main/okf/SPEC.md).
The specification is the authority; this concept is a claim about it, plus the
stricter profile this bundle adds.

## What OKF v0.2 requires

- A bundle is a directory tree of markdown files.
- `index.md` and `log.md` are reserved at every level. Every other `.md` file
  is a concept.
- Every concept has a parseable YAML frontmatter block with a non-empty
  `type`. That is the only required field in the base specification.
- Subdirectory `index.md` files and `log.md` carry no frontmatter. The
  bundle-root `index.md` declares `okf_version: "0.2"` and `bundle: agy-sdlc`
  (and may declare an optional `types` list of bundle-specific custom types).
- A `log.md` groups prose entries under `YYYY-MM-DD` headings, newest first.
- Timestamp-valued metadata uses ISO 8601 datetimes with an explicit UTC
  offset. `generated` supersedes the legacy v0.1 `timestamp`.

## The house profile

Everything here is enforced by the standalone validator in `scripts/okf/`
([OKF conformance](/tooling/okf-conformance.md)).

**Layers.** One directory per layer, each with an `index.md`:

| Directory | Holds | Typical `type` |
|---|---|---|
| `orientation/` | what the framework is, how work flows, where it is headed, the glossary | `Architecture`, `Reference` |
| `standards/` | the rules every change obeys | `Standard` |
| `workflows/` | the commands end to end | `Workflow` |
| `modules/` | the Go packages | `Package` |
| `tooling/` | CI, conformance, review, machine setup, releases, runbook | `Tooling` |

**Frontmatter.** Every concept carries `type`, `title` (matching its `# H1`,
except `type: Template`), `description` (one line, matching its directory
`index.md` entry), `tags` (a non-empty list of unique lowercase `kebab-case`
slugs), `sensitivity` (`public`, `internal`, `confidential` or `restricted`;
`internal` today), `bundle: agy-sdlc`, `status` (`draft`, `stable` or
`deprecated`; defaults to `stable` when omitted), and `generated`. Optional
keys are `verified`, `resource`, `sources`, `stale_after` (an ISO-8601 UTC
date/timestamp enforced to be in the future under `E6`), and `usage_window`
(`{ from, to }` with `from <= to`, valid only when `sources` is present under
`E5`). Unknown frontmatter keys are rejected.

`generated` is `{ by: <actor>, at: <time> }`:
- `by` is an actor: `human:<id>` for a person, `agent:<id>` or `<agent>/<model>`
  for an agent, or `process:<name>` for an automated process.
- `at` is when the concept was originally created (`YYYY-MM-DD` or
  `YYYY-MM-DDTHH:MM:SSZ`). It is set once on creation and only changed if the
  concept is rewritten from scratch; subsequent updates bump `verified`.

**`verified`** tracks who or what last confirmed or updated the concept:
`verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }` (or an ascending
chronological list of `{ by, at }` entries). The latest `verified.at` must be
`>= generated.at`. A concept with `status: stable` (or omitted `status`) must
have `verified` present with its latest `verified.at >= max(generated.at,
sources[].last_modified)`. When the validator runs in diff mode (`--diff-base`
or `--changed-files`), any `stable` concept modified in the diff must also
update `verified.at` (or transition to `status: draft`), and any newly added
concept must set a current `generated.at`.

**`resource`** is optional. Where a concept documents one unit of the repo, it
is the repo-relative path of that unit (such as `internal/publisher/publish` or
`cmd/agy-worker`), and the path must exist in the repository.

**`sources`** is an optional provenance list of entries with `resource` (valid
`http(s)://` URL, bundle-absolute `/...` path, or existing repo-relative path)
and optional `id`, `title`, `author`, `usage_count` and `last_modified`.

**Types.** Canonical types come from the shared taxonomy in
`scripts/okf/taxonomy.go` (including `Architecture`, `Standard`, `Workflow`,
`Package`, `Tooling`, `Reference`); known synonyms such as `Platform-Package`
are rejected with a pointer to `Package`.

**Links and progressive disclosure.**
- Across all bundle markdown files (`index.md`, `log.md` and concepts),
  internal links are bundle-absolute: `[security](/standards/security.md)` and
  `* [Security](/standards/security.md) - ...` resolve from the bundle root.
  Relative or shorthand links are rejected.
- Every concept must be listed in its directory's `index.md` with its exact
  `description`, every subdirectory `index.md` must be listed in its parent
  `index.md`, and every concept must be reachable within 3 hops of `/index.md`.

**Logs.** `log.md` is permitted only at the bundle root (`okf/log.md`; `E3`
rejects subdirectory `log.md` files). Every material addition, removal or
rewrite gets an entry in [`log.md`](/log.md) under a valid `## YYYY-MM-DD`
calendar-date heading in reverse-chronological order (enforced by `E3`).
Entries open with a bold action convention: `**Creation**`, `**Update**`,
`**Deprecation**`, `**Initialization**`, or `**Correction**` when earlier
text was wrong rather than merely superseded.

**Bundle boundary and isolation (`E8`).** Directory and non-markdown symlinks
are forbidden inside `okf/`, and no `.md` symlink may resolve outside `okf/`.
No bundle file other than [Agent skills](/tooling/skills.md) may reference
external skill paths, keeping a strict one-way dependency (skills cite OKF
concepts; concepts stay self-contained).

## The root AGENTS.md

The repo-root `AGENTS.md`, from the open [AGENTS.md](https://agents.md)
convention, is the entry point that agents load on their own. The
specification says nothing about it. It points at `okf/index.md`, and it holds
only what must hold when the bundle is never opened: the gate, and the rules
that can't wait for an agent to choose to read a concept. Anything that needs
explaining belongs in a concept. Two copies of a rule drift.

## Authoring

- **Self-contained.** A concept carries the knowledge. "See the code" isn't a
  concept.
- **Present tense and factual.** Describe how the code works now. Don't track
  status ("done", "pending", "phase 2"); a draft says so through `status`.
- **Rationale is part of the fact.** A load-bearing choice gets a short *Why*
  naming the constraint that forced it.
- **Knowledge moves with the change.** A change that alters how something
  works updates its concept (advancing `verified.at` when `status` is `stable`,
  or setting `status: draft`) and the log in the same commit.

## Reading is verifying

[The conformance validator](/tooling/okf-conformance.md) checks structure,
never truth, so a concept can pass every rule and be wrong. When a task lets
you check a claim a concept makes, check it. If it's wrong, correct it in the
same commit and log a **Correction**. Distrust superlatives and absolutes such
as "only", "never" and "always". Prefer measurements to assertions. Read the
source rather than a summary of it.
