---
name: verify
description: Verification pipeline with three scopes — code (default, the local gate + okf conformance), full (adds browser tests with AGY_BROWSER_TESTS=1 and diff-aware okf check), and okf (bundle conformance only). Use after any code or docs change.
---

# Verify

Prove the change is correct. Three scopes, one skill.

**Parameters**: scope (optional, default `code`)

**Usage examples**:
```text
/verify           # code — make ci (includes gofmt, tidy, vet, tests, covercheck, race, build, and docs-check)
/verify code      # explicit: same as default
/verify full      # requires Chrome browser tests (AGY_BROWSER_TESTS=1) + diff-aware okf check
/verify okf       # knowledge-bundle conformance only (make docs-check + make docs-check-diff)
```

**The authoritative gate definitions, coverage rules, and failure interpretation live in `okf/tooling/ci-gates.md` and `okf/standards/go-conventions.md`.** This skill is a thin driver; keep the bundle as the single source of truth.

## Scope: `code` (default)

Run the full read-only gate from the repository root:

```bash
make ci
```

`make ci` runs `gofmt -s -l .`, `go mod tidy -diff && go mod verify`, `GOOS=darwin go vet ./...`, `GOOS=linux go vet ./...`, `go test -coverprofile=... ./...` (including `internal/check/archcheck` and `internal/check/lintcheck`), `go run ./tools/covercheck <profile> coverage.json`, `AGY_BROWSER_TESTS=0 go test -race` (excluding `/internal/check/`), `go build ./...` for `darwin/arm64`, `darwin/amd64` and `linux/amd64`, and `make docs-check` (`go -C scripts/okf test ./...` and `go -C scripts/okf run .`).

### When to use

- During iterative development — the default inner loop
- After any code or `okf/` change

## Scope: `full`

Everything in `code`, with `AGY_BROWSER_TESTS=1` (so a missing Chrome fails rather than skips the page's browser test) plus the diff-aware OKF check against `main`:

```bash
AGY_BROWSER_TESTS=1 make ci
make docs-check-diff
```

Use before opening or updating a pull request, and **always** when the change touches `internal/orchestrator/page`, `cmd/agy-orchestrator`, or `okf/`.

## Scope: `okf`

Bundle conformance only — frontmatter schema (`E1`–`E8`), `index.md` per directory, bundle-absolute links, and diff-scoped `verified.at` freshness:

```bash
make docs-check
make docs-check-diff
```

Use after editing anything under `okf/`.

## Key Rules

- **Gates run from the repository root.**
- **Run `make ci` and `go test` with `BypassSandbox: true`.** The test suite binds local loopback (`127.0.0.1` `httptest` servers), Unix domain sockets, `sandbox-exec`, and headless Chrome, which the terminal sandbox blocks (`connect: operation not permitted`).
- **Coverage floors in `coverage.json` only rise.** When a change adds tests that raise a package's coverage, run `make cover-update` (`go run ./tools/covercheck -update`). Never lower a floor to get green.
- **Fix, don't suppress** — no skipping tests or weakening architecture or lint checks to pass.
