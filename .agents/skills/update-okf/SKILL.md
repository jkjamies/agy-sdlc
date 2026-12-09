---
name: update-okf
description: Update the okf/ knowledge bundle after a change to the system — the touched concepts, their index entries, and the bundle log. Use at the end of any change that alters system behavior (a workflow, a package, a CLI command or flag, a config field, or a standard), or standalone when the bundle has drifted from reality.
---

# Update OKF

Keep the knowledge bundle true. A change is not done until every concept that describes it is updated in the same change — this skill is that step, made mechanical.

**Parameters**: none (derives scope from the working diff), or an explicit concept path.

**Usage examples**:
```text
/update-okf                              # derive touched concepts from the current diff
/update-okf okf/modules/tickets.md       # update one concept deliberately
```

## Reference knowledge

- The format contract (frontmatter, types, provenance, links): `okf/standards/okf-format.md`
- The validator rules (`E1`–`E8` and `--diff-base`): `okf/tooling/okf-conformance.md`
- Bundle structure and entry point: `okf/index.md`
- The CLI command runbook contract (`TestTheRunbookListsEveryCommandAndNoOther`): `okf/tooling/operations.md`

## Steps

### 1. Derive the blast radius

Collect the complete touch set before mapping code to concepts:

```bash
(
  set -euo pipefail
  base=main
  git rev-parse --verify --quiet "$base^{commit}" >/dev/null || base=origin/main
  git rev-parse --verify --quiet "$base^{commit}" >/dev/null
  {
    git diff --no-renames "$base...HEAD" --name-only
    git diff --no-renames --cached --name-only
    git diff --no-renames --name-only
    git ls-files --others --exclude-standard
  } | sort -u
)
```

Stop immediately if no base ref (`main` or `origin/main`) resolves or `git diff` fails, rather than proceeding with an incomplete touch set.

Map the resulting paths to concepts:

| Changed path | Owning concept |
|---|---|
| `internal/{platform,hydrator,planner,worker,validator,publisher,orchestrator}/<pkg>/**` | `okf/modules/<pkg>.md` (the leaf package `<pkg>` names the module concept, plus `okf/modules/index.md` if added/removed or description changed; exception: `internal/orchestrator/orchestrator/**` maps to `okf/workflows/orchestrate.md`) |
| `internal/orchestrator/**`, `internal/planner/**`, `internal/worker/**`, `internal/validator/**`, `internal/publisher/**` | `okf/workflows/{orchestrate,run,publish,resolve}.md` in addition to the leaf module concept above when end-to-end workflow behavior, outcomes, budgets, or handoff rules change |
| `cmd/agy-orchestrator/**`, `cmd/agy-worker/**` | `okf/tooling/operations.md` (Commands tables must match CLI subcommands) + `okf/modules/cli.md` |
| `internal/platform/repoconfig/**`, `internal/platform/task/**` | `okf/modules/repoconfig.md`, `okf/modules/task.md` |
| `internal/check/archcheck/**`, `internal/check/lintcheck/**` | `okf/tooling/architecture-tests.md`, `okf/tooling/lint-rules.md`, `okf/standards/go-conventions.md` |
| `.github/workflows/**`, `Makefile`, `scripts/**` | `okf/tooling/ci-gates.md`, `okf/tooling/releases.md`, `okf/tooling/okf-conformance.md` |
| `.agents/skills/**` | `okf/tooling/skills.md` |

### 2. Update each touched concept

- State the **new reality** factually in the present tense — never "changed X to Y", and never live status-tracker language ("done", "pending", "phase 2") per `okf/standards/okf-format.md`.
- Keep the body **self-contained** and capture the *why* (`*Why:*`) alongside non-obvious constraints.
- **Update the concept's `verified` (`verified.by`, `verified.at`)** whenever a `status: stable` concept is modified (`scripts/okf --diff-base` requires `verified.at` to advance past the base commit's `verified.at` and branch commit dates). Keep `generated` (`generated.by`, `generated.at`) as the original creation timestamp unless the concept is newly created or rewritten from scratch.
- If the concept's one-line `description` changed meaning, update it **and** the matching entry in its directory `index.md` (`E7.DescriptionSync`).
- New package or concept? Create it with the house frontmatter (`type`, `title`, `description`, `tags`, `sensitivity: internal`, `bundle: agy-sdlc`, `status`, `generated`, `verified`, and optional `sources` when backed by external specifications) and add its entry to the parent `index.md`.

### 3. Log the change

Add an entry (**Creation**, **Update**, **Deprecation**, **Initialization**, or **Correction**) under today's `YYYY-MM-DD` heading at the top of `okf/log.md` (newest date first).

### 4. Verify

```bash
make docs-check
make docs-check-diff DIFF_BASE=<resolved-base>   # default main; pass origin/main when main is absent locally
```

When `okf/tooling/operations.md` or CLI subcommands were touched, also run `go test ./internal/check/archcheck/...` and `go test -run TestTheRunbookListsEveryCommandAndNoOther ./cmd/...`.

## Key Rules

- **Concepts are the knowledge; skills only cite them.** Never reference `.agents/skills` inside any concept other than `okf/tooling/skills.md` (enforced by `scripts/okf` rule `E8`).
- **Never reference git-excluded `docs/agents/` or external sibling repos.**
- **All internal bundle links must be bundle-absolute** (`/standards/security.md`, `/modules/tickets.md`).
