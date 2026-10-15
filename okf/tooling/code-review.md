---
type: Tooling
title: Code review
description: How changes to this repo are reviewed before merging, through drafts, the CodeRabbit CLI, an independent agent review, CodeRabbit's summary and the owner.
tags: [review, coderabbit, merging]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T04:00:00Z }
---

# Code review

Every change reaches `main` through a pull request whose [CI](/tooling/ci-gates.md)
run passed. Three reviews stand between a branch and a merge.

## The CodeRabbit CLI

```sh
CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true coderabbit review --agent --base main --committed
```

This reviews the branch's committed changes against `main` and prints the
same NDJSON stream the worker reads ([coderabbit](/modules/coderabbit.md)).
Run it in the background, since a review takes minutes. Critical and major
findings are fixed before merging, and minor ones are weighed.

*Why the CLI rather than CodeRabbit's GitHub app:* on the Free plan the app
posts a summary and a walkthrough, never line-by-line findings, and it
reviews at most once an hour. The CLI allows 3 reviews an hour. A run past
the quota exits `1` with an `error` event of type `rate_limit` and a
`waitTime`. Wait that long before running it again, since retrying sooner
just fails again.

## An independent agent review

A change that touches a trust boundary also gets an adversarial review by a
separate agent. Boundaries include the agent's reach, the checks, git, the
GitHub App and anything posted to GitHub. The reviewer works on a copy, may
not run `agy` or CodeRabbit, or write to GitHub, and has to back each finding
with a reproduction or close reasoning. The findings are fixed, and the
reproductions become tests that stay ([Go conventions](/standards/go-conventions.md)).

## Drafts, and CodeRabbit's summary

A pull request opens as a draft and stays one while its reviews iterate.
CodeRabbit's GitHub app skips drafts, and on the Free plan reviews once an
hour, shared by every pull request, so pushes to a draft don't spend that
review. Once CI is green and the CLI review is clean, the pull request goes
ready. It merges after CodeRabbit's summary, or 30 minutes without one.

An agent that can't run the CLI, as in a cloud session, says so in the pull
request, which stays a draft until the CLI review has run on the owner's
Mac.

## The owner

The owner merges. An agent merges a pull request only with the owner's
go-ahead for that pull request, never on standing permission, and then only
on a complete CLI review with no critical or major findings and green CI.
The merge is pinned to the reviewed commit with `--match-head-commit`, so
nothing pushed after the review can ride along.
