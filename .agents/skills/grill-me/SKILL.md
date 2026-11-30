---
name: grill-me
description: Stress-test a design, ticket, or implementation plan by walking every unresolved decision branch with the user one question at a time, recommending a grounded default for each question after exploring the codebase and okf/ bundle. Use when the user says "grill me", "stress-test this plan", or before implementing a non-trivial change.
---

# Grill Me

Stress-test a plan or ticket by walking every unresolved decision branch with the user, one question at a time, until every ambiguity is resolved.

**Parameters**: target plan, ticket description, or file path (optional — uses the current task or plan in context when omitted)

**Usage examples**:
```text
/grill-me
/grill-me "Add webhook retry backoff to intake"
```

## Reference knowledge

Explore these before asking — cite the concept, never inline its content:

- `okf/orientation/what-this-is.md` and `okf/orientation/how-work-flows.md` — system architecture and trust split
- `okf/standards/security.md` — untrusted text fencing, credential guards, git hardening, and GitHub identity boundaries
- `okf/standards/go-conventions.md` — standard-library-only rule, Google's Go Style Guide, process/file rules, and test rules
- `okf/tooling/architecture-tests.md` — package import boundaries (`internal/check/archcheck`)
- `okf/workflows/*.md` and `okf/modules/*.md` — workflow and package contracts

## Steps

### 1. Explore Before Asking

Before asking the user anything, check whether the codebase and `okf/` bundle already answer the question:

| Question area | Look here |
|---|---|
| Package boundaries and allowed imports | `okf/tooling/architecture-tests.md`, `internal/check/archcheck/imports_test.go`, `internal/check/archcheck/layers_test.go` |
| Security boundary, fencing, or secret handling | `okf/standards/security.md`, `internal/platform/secretscan`, `internal/platform/gitx` |
| Config schema (`orchestrator.json`, `github-app.json`) | `okf/tooling/machine-setup.md`, `okf/modules/repoconfig.md`, `cmd/agy-orchestrator/` |
| CLI subcommands and Setup page parity | `okf/tooling/operations.md`, `cmd/agy-orchestrator/parity_test.go`, `internal/orchestrator/page/setup.go` |
| State machine transitions and limits | `okf/workflows/orchestrate.md`, `internal/orchestrator/orchestrator/`, `internal/orchestrator/store/` |

If the codebase and `okf/` settle it, do not ask — state the grounded fact and proceed.

### 2. Order the Decision Branches

Walk only genuine product, UX, or design ambiguities in dependency order:

1. **Goal & scope** — what is in and out of scope
2. **Security & trust boundaries** — any impact on credentials, untrusted input, or `--shared-user` vs. two-user isolation
3. **Config & CLI/UI surface** — any change to `orchestrator.json`, CLI flags/subcommands, or the Setup/Work page
4. **Workflow & state transitions** — behavior on failure, retries, caps, or handoffs to the owner
5. **Test & OKF impact** — deterministic tests, coverage floors, and which `okf/` concepts move with the change

### 3. Interview — One Question at a Time

For each unresolved branch:

1. **State the context** — why this decision matters and what it affects
2. **Recommend a default** — grounded in `okf/` conventions and existing packages
3. **Surface the tradeoff** — one sentence on what changes if they pick differently
4. **Wait** — ask one question at a time (or use structured multiple-choice questions when appropriate) and wait for the answer before moving to the next branch

### 4. Summarize Locked Decisions

Once all decision branches are resolved, present a concise summary of the locked decisions, the files and `okf/` concepts that will be touched, and the verification plan (`/verify` and `/review-branch`).

## Key Rules

- **Explore before asking** — never ask a question that reading `okf/` or the Go packages answers.
- **Always recommend a default** — the user can accept, override, or defer without designing from scratch.
- **Respect non-negotiable constraints** — never propose adding third-party dependencies in the root module outside `internal/planner/models` and `internal/planner/planner` (the standalone OKF validator in `scripts/okf` has its own `go.mod` using `gopkg.in/yaml.v3`, and any new dependency anywhere requires owner agreement), putting anything about the framework, its loop, its agent, or its configuration into target repos, or weakening security guards (`okf/standards/security.md`).
