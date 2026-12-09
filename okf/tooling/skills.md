---
type: Tooling
title: Agent skills
description: Reusable agent procedures for decision grilling, verification, OKF updates, branch review, and system briefings, each citing this bundle for house rules rather than restating them.
tags: [skills, workflow, process]
resource: .agents/skills
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-18T15:52:00Z }, { by: agent:antigravity, at: 2026-11-30T15:30:00Z }, { by: agent:antigravity, at: 2026-12-09T03:55:00Z }, { by: agent:antigravity, at: 2026-12-09T22:03:00Z }]
---

# Agent skills

This repository ships reusable **skills** — procedure files
(`.agents/skills/<name>/SKILL.md`) an agent harness loads as slash commands.
They encode *how work is done here*; this bundle encodes *what the system is*.
The two are linked in one direction only:

## The one-way link rule

- **Skills cite concepts** by repository path (for example,
  `okf/standards/security.md` or `okf/tooling/ci-gates.md`) for every rule
  they rely on. They may repeat a short, task-critical reminder, but they do
  not reproduce whole standards; the cited concept remains authoritative.
- **Concepts never reference skills.** A concept must stand alone when this
  bundle is read without this repository's skills. This concept is the one
  deliberate exception, since it describes `.agents/skills/` itself.
- **Machine-checked boundary:** `scripts/okf` (`E8`) enforces
  that no file in `okf/` references `.agents/skills` outside
  `okf/tooling/skills.md`.

## Available skills

| Skill | Path | Purpose |
|---|---|---|
| `/grill-me` | `.agents/skills/grill-me/SKILL.md` | Walks unresolved decision branches one question at a time with a recommended default grounded in `okf/` and the codebase |
| `/verify` | `.agents/skills/verify/SKILL.md` | Runs `make ci`, `AGY_BROWSER_TESTS=1 make ci`, and `make docs-check` / `make docs-check-diff` ([CI](/tooling/ci-gates.md)) |
| `/update-okf` | `.agents/skills/update-okf/SKILL.md` | Maps changed paths to owning concepts under `okf/`, updates `verified.at`, `index.md` descriptions, and [the log](/log.md), and runs the OKF validator |
| `/review-branch` | `.agents/skills/review-branch/SKILL.md` | Runs `/verify full`, scans the review scope for secrets, runs a single `coderabbit review --deep --fresh --agent --base main --include-untracked` pass, triages and fixes valid in-scope findings, re-verifies with `/verify full` ([Code review](/tooling/code-review.md)), and waits for owner approval |
| `/summarize` | `.agents/skills/summarize/SKILL.md` | Produces a structured briefing on the whole system, a workflow, a package, a standard, or a tooling concept from `okf/` |
