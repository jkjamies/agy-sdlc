---
type: Standard
title: Go conventions
description: How the code is written and checked, from the standard-library-only rule, Google's Go Style Guide and the gate to processes, files, errors and tests.
tags: [go, conventions, testing, style]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T03:51:00Z }
---

# Go conventions

## The module

`github.com/jkjamies/agy-sdlc`, on the Go version `go.mod` names. Two
binaries, `cmd/agy-worker` and `cmd/agy-orchestrator`, built from packages
under `internal/`. The example repo config is in `config/repos/`,
example tasks in `examples/tasks/`, the install script in `scripts/`, and
this bundle in `okf/`.

**Standard library, plus ADK at the model steps.** The only modules are
Google's Agent Development Kit (`google.golang.org/adk/v2`) and genai. Only
[models](/modules/models.md) and [triage](/modules/triage.md) import them,
and only the orchestrator links them. The worker, which runs agent-written
code, links the standard library and this module alone.
[The architecture tests](/tooling/architecture-tests.md) hold both lines,
through `go list`. A new dependency needs the owner's agreement.

*Why:* the code handles credentials, untrusted text and a GitHub identity,
and every dependency is attack surface and review cost. ADK earns its place
because the orchestrator is an ADK orchestrator by design. For the same
reason repo configs and tasks are JSON rather than YAML, and the bundle's
tests read frontmatter without a YAML library.

## Google's Go Style Guide

The code follows [Google's Go Style Guide](https://google.github.io/styleguide/go/):
its [Style Decisions](https://google.github.io/styleguide/go/decisions) and
its [Best Practices](https://google.github.io/styleguide/go/best-practices).
The [lint rules](/tooling/lint-rules.md) hold what a parser can of it, each
naming the section it holds, and review holds the rest. Where this standard
and the guide differ, this standard wins, and says why:

- **Flags use hyphens,** as `--shared-user` does, where the guide prefers
  underscores: they're typed beside git's, gh's and agy's.
- **It is stricter in four places:** no name hides a builtin; a receiver is
  one or two letters; there is no `math/rand` at all; and error values are
  named `ErrXxx` or `errXxx`.

*Why:* the owner chose a published guide, which settles style without
debate, and which an agent writes to as readily as a person.

## The gate

```sh
gofmt -s -l .                           # prints nothing
go vet ./... && GOOS=linux go vet ./...  # each system's files; GOOS=darwin on Linux
go mod tidy -diff && go mod verify
go test -coverprofile=cover.out ./...
go run ./tools/covercheck cover.out     # no package's coverage under its floor
AGY_BROWSER_TESTS=0 go test -race ./...
```

CI runs these on every pull request ([CI](/tooling/ci-gates.md)), with
`AGY_BROWSER_TESTS=1`, under which a missing Chrome fails the page's
browser test rather than skipping it; set it locally to run as CI does.
Run them before proposing a change. A change that adds tests raises the floors
it reaches with `go run ./tools/covercheck -update`, on the system it ran on.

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
- Files the framework writes are mode 600, and its directories 700.
- Directory names derived from task IDs are lowercased, because macOS file
  systems usually ignore case.

## Errors

- Wrap errors with what was being done, the wrapped error last:
  `fmt.Errorf("push %s: %w", ...)`. A sentinel error, a category, may come
  first instead: `fmt.Errorf("%w: %s", ErrNoBranch, ...)`.
- Fail closed. An incomplete review counts as no review, an unknown severity
  blocks, a stream the parser had to skip lines of can't be trusted, and a
  missing check is a refusal rather than a pass.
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

## Comments and commits

- A package comment says what the package does and what it trusts. Other
  comments explain why, not what.
- Commit messages follow Conventional Commits, such as `feat:`, `fix:`,
  `ci:` or `docs:`, with a body that explains the change.
