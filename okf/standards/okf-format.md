---
type: Standard
title: OKF format
description: This bundle's format contract, covering what OKF v0.2 requires, the house profile on top of it, the root AGENTS.md, and the duty to verify what you read.
tags: [okf, format, frontmatter, conventions]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T00:00:00Z }
---

# OKF format

This bundle is written in the Open Knowledge Format, version 0.2, as defined
by `SPEC.md` in
[GoogleCloudPlatform/open-knowledge-format](https://github.com/GoogleCloudPlatform/open-knowledge-format).
The specification is the authority; this concept is a claim about it, plus the
stricter profile this bundle adds.

## What OKF v0.2 requires

- A bundle is a directory tree of markdown files.
- `index.md` and `log.md` are reserved at every level. Every other `.md` file
  is a concept.
- Every concept has a parseable YAML frontmatter block with a non-empty
  `type`. That is the only required field, and type values aren't registered
  anywhere.
- An `index.md` carries no frontmatter, except that the bundle-root one may
  declare `okf_version`, and nothing else. This bundle declares
  `okf_version: "0.2"`.
- A `log.md` groups prose entries under `YYYY-MM-DD` headings, newest first.
- Timestamps are ISO 8601 times with an explicit offset. `generated.at`
  supersedes the older `timestamp`.
- Consumers tolerate unknown keys, unknown types, missing indexes and broken
  links. Producers may add keys.

## The house profile

Everything here is stricter than the specification. That's legal, but not
portable: a bundle that ignores all of it is still conformant.

**Layers.** One directory per layer, each with an `index.md`:

| Directory | Holds | Typical `type` |
|---|---|---|
| `orientation/` | what the framework is, how work flows, where it is headed, the glossary | `Architecture`, `Reference` |
| `standards/` | the rules every change obeys | `Standard` |
| `workflows/` | the three commands end to end | `Workflow` |
| `modules/` | the Go packages | `Platform-Package` |
| `tooling/` | CI, conformance, review, machine setup | `Tooling` |

**Frontmatter.** Every concept carries `type`, `title` (matching its H1),
`description` (one line, matching its index entry), `tags` (a flow list of
lowercase words), `status` (`draft`, `stable` or `deprecated`), and
`generated`. It also carries `sensitivity: internal` and `bundle: agy-sdlc`,
which are producer extensions that let a shared store control access by row.

`generated` is `{ by: <actor>, at: <time> }` on one line:
- `by` is an actor: `human:<id>` for a person, `<producer>/<version>` for an
  agent or tool, or `process:<id>` for an automated process. Concepts written
  by Claude Code say `claude-code/claude-opus-5-5`.
- `at` is when the concept last changed meaning. Cosmetic fixes don't move it.

Every value fits on one line, so the conformance tests can read frontmatter
without a YAML library.

**`resource`** is optional. Where a concept documents one unit of the repo, it
is an absolute URL into the repo on `main`, such as
`https://github.com/jkjamies/agy-sdlc/tree/main/internal/publish`. *Why:* the
specification makes `resource` a URI identifying the thing described, and
resolves a bare relative path against the bundle. A path like
`internal/publish` would therefore point at `okf/internal/publish`, which
doesn't exist.

**`status: draft`** marks knowledge written ahead of the code, such as
[Target architecture](/orientation/target-architecture.md). Concepts land
`stable` in the same change as the code they describe.

**`verified`**, from the specification's trust family, is appended when a
person confirms a concept: `verified: [{ by: human:jkjamies, at: ... }]`.
Without it a concept is machine-produced and unverified, which is what every
concept written by an agent starts as. `sources` and `stale_after` are unused.

**Types.** `Architecture`, `Standard`, `Workflow`, `Platform-Package`,
`Tooling`, `Reference`. Add one by defining it here first. The set matches the
owner's `automation-agent` bundle, less its `Agent` type, so the two can share
a store.

**Links.**
- In concepts, links are bundle-absolute: `[security](/standards/security.md)`
  resolves from the bundle root.
- Index entries link relatively, as the specification's example does:
  `* [Title](file.md) - description`.
- Every link resolves; anchors aren't checked.

**Logs.** Every material addition, removal or rewrite gets an entry in
[`log.md`](/log.md). Entries open with a bold action: `**Creation**`,
`**Update**`, `**Deprecation**`, `**Initialization**`, or `**Correction**`
when earlier text was wrong rather than merely superseded.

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
  works updates its concept and the log in the same commit.

## Reading is verifying

[The conformance tests](/tooling/okf-conformance.md) check structure, never
truth, so a concept can pass every one and be wrong. When a task lets you
check a claim a concept makes, check it. If it's wrong, correct it in the same
commit and log a **Correction**. Distrust superlatives and absolutes such as
"only", "never" and "always". Prefer measurements to assertions. Read the
source rather than a summary of it.
