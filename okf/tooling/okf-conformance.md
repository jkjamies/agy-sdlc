---
type: Tooling
title: OKF conformance
description: The Go tests that check this bundle's structure, split into what OKF v0.2 requires and what the house profile adds, and the line between structure and truth.
tags: [okf, conformance, tests]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/okfcheck
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T14:25:00Z }
---

# OKF conformance

`internal/okfcheck` holds tests, run by `go test ./...` and so by
[CI](/tooling/ci-gates.md), that check the bundle against
[OKF format](/standards/okf-format.md). They read markdown off disk, and parse
frontmatter with the standard library alone, which is why the house profile
keeps every value on one line.

## SPEC: what OKF v0.2 itself requires

| Test | Checks |
|---|---|
| `TestConceptsHaveAType` | every concept opens with a closed frontmatter block, and its `type` isn't empty |
| `TestOnlyTheRootIndexDeclaresTheVersion` | the root `index.md`'s frontmatter is exactly `okf_version: "0.2"`, and no other `index.md` or `log.md` has frontmatter |
| `TestLogDatesAreISOAndNewestFirst` | every `log.md` heading is a bare `YYYY-MM-DD` date, each older than the one above |

## HOUSE: this bundle's stricter profile

| Test | Checks |
|---|---|
| `TestConceptsCarryTheHouseProfile` | the type is in the taxonomy; every house field is present; there's no `timestamp`; the H1 matches the title; tags form a flow list; the status is a lifecycle value; `generated` names a valid actor and an ISO 8601 time with an offset |
| `TestEveryDirectoryIndexesItsConcepts` | every directory has an `index.md`; every concept and subdirectory is listed in its parent's index; each entry's description matches the concept's own |
| `TestLinksResolve` | every link to a markdown file resolves inside the bundle, whether absolute or relative, inline or a reference definition, with or without a title |
| `TestResourcesPointIntoThisRepo` | each `resource` is a URL into this repo on `main`, and the path it names exists |
| `TestAgentsMdPointsAtTheBundle` | the repo-root `AGENTS.md` links to `okf/index.md`, and its relative links resolve, into the bundle or out of it, without leaving the repo |

The split matters. A bundle that fails a SPEC test isn't an OKF bundle. One
that fails only HOUSE tests is still conformant, just not to this bundle's
profile, and a shared store shouldn't treat a local convention as the format.

## Structure is the floor

Every test is mechanical. None can tell whether a concept is still true.
A concept that passes all of them can describe a function that was renamed
last week. That is the reader's duty, described in
[OKF format](/standards/okf-format.md): reading a concept is a chance to
verify it.
