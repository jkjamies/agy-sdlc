---
type: Standard
title: Go conventions
description: How the code is written and checked, from the standard-library-only rule, Google's Go Style Guide and the gate to processes, files, errors and tests.
tags: [go, conventions, testing, style]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
sources:
  - resource: https://google.github.io/styleguide/go/
    title: Google Go Style Guide
  - resource: https://go.dev/doc/effective_go
    title: Effective Go
---

# Go conventions

## The module

`github.com/jkjamies/agy-sdlc`, on the Go version `go.mod` names. Two
binaries, `cmd/agy-worker` and `cmd/agy-orchestrator`, built from layer-isolated
packages under `internal/` (`internal/platform/`, `internal/hydrator/`,
`internal/planner/`, `internal/worker/`, `internal/validator/`,
`internal/publisher/`, `internal/orchestrator/`, `internal/check/`). The
ratcheting coverage gate lives in `tools/covercheck` (stdlib-only `package
main`), example tasks in `examples/tasks/`, the install script and standalone
OKF validator in `scripts/`, and this bundle in `okf/`.

**Standard library, plus ADK at the model steps.** The only direct modules in
the root `go.mod` are Google's Agent Development Kit (`google.golang.org/adk/v2`)
and genai (plus their transitive `// indirect` dependencies). Only
[models](/modules/models.md) and [planner](/modules/planner.md)
import them, and only the orchestrator links them. The worker, which runs
agent-written code, links the standard library and this module alone.
[The architecture tests](/tooling/architecture-tests.md) hold both lines,
through `go list`. A new dependency needs the owner's agreement.

*Why:* the code handles credentials, untrusted text and a GitHub identity,
and every dependency is attack surface and review cost. ADK earns its place
because the orchestrator is an ADK orchestrator by design. For the same
reason repo configs and tasks are JSON rather than YAML, and the OKF bundle
validator lives in its own standalone module under `scripts/okf/` so neither
binary links a YAML parser.

## Google's Go Style Guide

The baseline is [Google's Go Style Guide](https://google.github.io/styleguide/go/):
its [Style Guide](https://google.github.io/styleguide/go/guide) (normative and
canonical), its [Style Decisions](https://google.github.io/styleguide/go/decisions)
(normative), and its [Best Practices](https://google.github.io/styleguide/go/best-practices),
building on [Effective Go](https://go.dev/doc/effective_go). Its five
principles apply in order of importance: clarity, simplicity, concision,
maintainability, consistency.

The [lint rules](/tooling/lint-rules.md) (`internal/check/lintcheck`) hold what a
parser can of the guide, each naming the section it holds,
[architecture tests](/tooling/architecture-tests.md) (`internal/check/archcheck`)
hold whole-module import boundaries, and review holds the rest. Where this
standard and the guide differ, this standard wins, and says why:

- **Flags use hyphens,** as `--shared-user` does, where the guide prefers
  underscores: they're typed beside git's, gh's and agy's.
- **It is stricter in four places:** no name hides a builtin; a receiver is
  one or two letters; there is no `math/rand` at all; and error values are
  named `ErrXxx` or `errXxx`.

*Why:* the owner chose a published guide, which settles style without
debate, and which an agent writes to as readily as a person.

## Structure, file size, and data models

- **File size guideline & hard ceiling:** aim for roughly **500 lines** per
  cohesive non-test Go file; up to **~750 lines** is fine when the code forms a
  single cohesive unit. Above **~750 lines**, consider decomposing when
  meaningfully growing or touching that area by extracting cohesive sibling
  files by responsibility instead of inflating a monolith. Apply this soft
  target to new code and files being actively expanded without unrelated
  drive-by splits of untouched legacy files during a focused fix. A hard upper
  bound of **1,000 lines** per non-test Go source file is mechanically enforced
  by `TestNoSourceFileExceedsMaxLines` in [lint rules](/tooling/lint-rules.md)
  (`internal/check/lintcheck`); `*_test.go` files and `// Code generated ... DO NOT EDIT.`
  files are exempt.
- **Decomposition by responsibility:** split packages into cohesive sibling
  files (for example types/models, core orchestration, I/O or external adapters,
  formatting/rendering, and validation/helpers), or extract a dedicated
  subpackage when a distinct domain or layer boundary emerges while respecting
  [architecture tests](/tooling/architecture-tests.md)
  (`internal/check/archcheck`).
- **Data models separated from heavy logic:** keep domain types, DTOs, and
  schema structs separated from orchestration and I/O—in dedicated files (such
  as `types.go`, `models.go`, or domain-named files like `progress.go`) within
  their package, or in a focused cross-layer package (like
  [task](/modules/task.md)) when shared across layers. Follow Go's
  package-first idioms and avoid artificial one-struct micro-packages or
  class-per-file fragmentation that invites circular imports.
- **Architecture and coding hygiene:** keep functions focused with shallow
  nesting and early returns; separate pure logic from side-effectful I/O so
  business rules stay directly unit-testable; prefer explicit dependency
  injection over package-level mutable globals; define small interfaces at the
  consumer rather than upfront on producers; keep prompt templates in embedded
  `.md` files (`//go:embed`, under `internal/{planner,worker/turn,validator,hydrator}/.../prompts/`)
  rather than inline Go string literals; and keep helper or tool packages
  small and single-purpose.

## The gate

```sh
make ci                                 # runs static/build/OKF checks in parallel, then cover and race:
gofmt -s -l .                           # prints nothing
go vet ./... && GOOS=linux go vet ./...  # each system's files; GOOS=darwin on Linux
go mod tidy -diff && go mod verify
GOOS=darwin GOARCH=arm64 go build ./... && GOOS=darwin GOARCH=amd64 go build ./... && GOOS=linux GOARCH=amd64 go build ./...
go test -coverprofile=/tmp/agy-cover.out ./... # Makefile cover uses mktemp; mktemp keeps parallel runs isolated
go run ./tools/covercheck /tmp/agy-cover.out coverage.json && rm -f /tmp/agy-cover.out # no package's coverage under its floor
AGY_BROWSER_TESTS=0 go test -race $(go list ./... | grep -v '/internal/check/')
go -C scripts/okf test ./...
go -C scripts/okf run .                 # --diff-base HEAD^1 in PR CI
```

CI fans out Go checks across `go / static`, `go / cover`, and `go / race` (feeding `go (make ci)`) alongside `okf (validate bundle)` on every pull request and push to `main`,
diff-aware on pull requests ([CI](/tooling/ci-gates.md)), with
`AGY_BROWSER_TESTS=1`, under
which a missing Chrome fails the page's browser test rather than skipping it;
set it locally to run as CI does. Run the gate before proposing a change. A
change that adds tests raises the floors it reaches with `make cover-update`
(`go run ./tools/covercheck -update`), on the system it ran on.

## Processes

- Start every external program with `exec.CommandContext` and an argv list.
  Never use a shell, so no untrusted text is ever parsed by one.
- Wrap it with `proc.Group`, which puts it in its own process group and kills
  the whole group on timeout. Call `proc.KillGroup` after it exits when it ran
  code the agent wrote, such as a check that started a server.
- Give it a scrubbed environment from `proc.CleanEnv` plus exactly what it
  needs ([proc](/modules/proc.md)).
- Every external call has a timeout.

## Git

The worker runs git only through [gitx](/modules/gitx.md), and the publisher
only through its own runner in [publish](/modules/publish.md). Both pass the
hardening flags described in [Security](/standards/security.md). Never run git
in a checkout with its default configuration.

## Files

- Outputs others read, such as `result.json`, `change.patch` and
  `published.json`, are written through a temporary file and a rename, so a
  reader never sees half a file.
- Files the framework writes are mode `600`, and its directories `700`.
  Exceptions are deliberate: read-only staged inputs for headless `agy`
  (`/tmp/agy-ctx-*` attachments and `/tmp/agy-diff-*` `review-*` chunks) are
  written mode `400` inside `700` directories, the two-user Unix worker
  socket grants group permissions (`queue.ListenUnix`), and binaries installed
  by `scripts/install.sh` are mode `755`.
- Directory names derived from task IDs are lowercased, because macOS file
  systems usually ignore case.

## Errors

- Wrap errors with what was being done, the wrapped error last:
  `fmt.Errorf("push %s: %w", ...)`. A sentinel error, a category, may come
  first instead: `fmt.Errorf("%w: %s", ErrNoBranch, ...)`.
- Fail closed. An incomplete review counts as no review, an unknown severity
  blocks, a stream the parser had to skip lines of can't be trusted, and a
  configured check that can't be started is a failure rather than a pass.
- Never put a secret in an error. Mask tokens in any output from git, and
  report credential findings by rule name only.

## Tests

- Deterministic, and with no network. GitHub is an `httptest` server or a
  fake, a remote is a local bare repo, and `agy` and CodeRabbit are scripted
  fakes.
- Use real git in temporary directories wherever behaviour depends on git.
  A test's own git commands run in the scrubbed environment, plus
  `GIT_ALLOW_PROTOCOL=file`. *Why:* `git rebase --exec` in a linked worktree
  exports `GIT_DIR`, and a test that inherited it once committed into the
  real repository and pushed to its origin, GitHub. Scrubbed, `GIT_DIR`
  can't redirect a test, and no remote but a local one is reachable.
- To check each commit of a branch, check it out in a worktree of its own
  and run the gate there, never through `git rebase --exec`.
- A security property gets a test that would fail without it. A test that
  reproduced a review finding stays, as the guard against it coming back.
- Test names state the behaviour, for example
  `TestPushNeverOverwritesABranch`.
- UI forms, tabs, disclosures, and workflow diagrams are verified in headless
  Chrome (`internal/orchestrator/page/browser*_test.go`, required when
  `AGY_BROWSER_TESTS=1`), CLI↔Setup-page option parity is verified in
  `cmd/agy-orchestrator/parity_test.go`, and `internal/check/lintcheck`
  enforces 36 AST-based style rules across the module.

## Comments and commits

- A package comment says what the package does and what it trusts. Other
  comments explain why, not what.
- Commit messages follow Conventional Commits, such as `feat:`, `fix:`,
  `ci:` or `docs:`, with a body that explains the change.
