---
type: Tooling
title: CI
description: The local Makefile gate and the pull-request and main workflows that run it, covering gofmt, vet, the tests with the page in Chrome, a coverage gate whose floors only rise, and diff-aware OKF validation, with SHA-pinned actions and a read-only token.
tags: [ci, github-actions, gates]
resource: .github/workflows/pr.yml
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-16T04:12:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# CI

## The local gate (`Makefile`)

One read-only command at the repository root runs the full local gate:

| Target | What it runs |
|---|---|
| `make ci` | Runs fast static, cross-build, and OKF checks (`fmt-check`, `tidy-check`, `vet-darwin`, `vet-linux`, `build-darwin-arm64`, `build-darwin-amd64`, `build-linux-amd64`, `docs-check`) in parallel via `-j$(CI_JOBS)` (default `4`), followed by `cover` and `race` sequentially so each `go test` suite runs uncontended across local cores without starving headless Chrome |
| `make fmt-check` / `fmt` | `gofmt -s -l .` (must print nothing; `make fmt` rewrites in place) |
| `make tidy-check` / `tidy` | `go mod tidy -diff` and `go mod verify` without modifying `go.mod`/`go.sum` (`make tidy` rewrites) |
| `make vet` | `GOOS=darwin go vet ./...` (`vet-darwin`) and `GOOS=linux go vet ./...` (`vet-linux`) in parallel |
| `make arch` | `go test ./internal/check/archcheck/... ./internal/check/lintcheck/...` (import-layer and Google Go Style AST rules) |
| `make test` | `go test ./...` without coverage profile generation |
| `make cover` / `cover-update` | `go test` with a unique `mktemp` `-coverprofile` (including the [architecture](/tooling/architecture-tests.md) and [lint](/tooling/lint-rules.md) tests and the page in Chrome) and `go run ./tools/covercheck <profile> coverage.json` (`cover-update` ratchets floors up) |
| `make race` | `AGY_BROWSER_TESTS=0 go test -race` across all module packages excluding `./internal/check/...` (pure static AST/import checks already run in `make cover` and `make arch`) |
| `make build` | `go build ./...` in parallel for `darwin/arm64` (`build-darwin-arm64`), `darwin/amd64` (`build-darwin-amd64`), and `linux/amd64` (`build-linux-amd64`) |
| `make docs-check` | `go -C scripts/okf test ./...` and `go -C scripts/okf run .` ([OKF conformance](/tooling/okf-conformance.md)) |
| `make docs-check-diff` | `go -C scripts/okf test ./...` and `go -C scripts/okf run . --diff-base main` |
| `make ui` | Builds the embedded TypeScript SPA (`cd web && npm ci && npm run build`) into `internal/orchestrator/page/dist/` |
| `make ui-test` | Runs TypeScript type-checking (`npx tsc --noEmit`) and Vitest suites (`npm test`) under `web/` |

## Hosted CI (`.github/workflows/pr.yml` and `.github/workflows/main.yml`)

`.github/workflows/pr.yml` runs on pull requests targeting `main`;
`.github/workflows/main.yml` runs on pushes to `main`. Both fan out Go checks
into three parallel jobs (`go / static`, `go / cover`, and `go / race`) feeding a
thin `go (make ci)` aggregator job, side by side with `okf (validate bundle)`:

| Job | What it runs |
|---|---|
| `static` (`go / static`) | `make fmt-check tidy-check`, parallel (`-j2`) `vet-darwin`, `vet-linux`, `arch`, and cross-OS `build-*` targets, followed by `git diff --exit-code` |
| `cover` (`go / cover`) | `AGY_BROWSER_TESTS=1 make cover`, followed by `git diff --exit-code` |
| `race` (`go / race`) | `make race`, followed by `git diff --exit-code` |
| `go` (`go (make ci)`) | `needs: [static, cover, race]` (`if: always()`), verifies all three Go jobs succeeded and preserves the required `go (make ci)` check name |
| `okf` (`okf (validate bundle)`) | `go -C scripts/okf test ./...` and `go -C scripts/okf run .` (with `--diff-base HEAD^1` and `fetch-depth: 0` in `pr.yml` so modified `stable` concepts must update `verified.at` and newly added concepts must carry a current `generated.at`) |

CI sets `AGY_BROWSER_TESTS=1`, so a missing Chrome fails the page's browser
test, while a local run without it skips that test when it finds no Chrome.
Set it on the local `make ci` or `go test` to run as CI does. Because the test
suite binds local loopback (`127.0.0.1` `httptest` servers), Unix domain
sockets, `sandbox-exec` and headless Chrome, agent runs of `make ci` and `go
test` must run outside the terminal sandbox (`BypassSandbox: true`).

## The page in a browser

The headless Chrome browser suite (`internal/orchestrator/page/browser_test.go`,
covering the Work board with its Pause action, Record workspace with dynamic
SVG workflow diagram and tabs, and Setup workspace; Chrome discovery also honors
`AGY_CHROME`) keeps browser tests sequential and guards `dumpDOMBudget` with a
2-slot package-level semaphore and a 2-minute per-invocation timeout derived
from `t.Context()` so parallel full-suite execution does not starve headless
Chrome. It serves the embedded TypeScript SPA ([page](/modules/page.md)) on a
loopback port with its strict CSP and security headers intact, exercising live
JSON `fetch` reads and `Origin`-checked `POST /<key>/api/*` mutations directly
from the browser. The runner has Chrome, and `AGY_BROWSER_TESTS=1` makes a
missing one a failure there; elsewhere it skips the test, and
`AGY_BROWSER_TESTS=0` skips it anywhere.

*Why:* what a browser sends on a `fetch` POST and enforces under CSP is what the
page's guards judge, and synthetic Go `httptest` requests alone cannot catch
browser-side quirks (such as `no-referrer` causing `Origin: null`, or CSP
blocking an unexpected inline style or asset path).

## The coverage gate

`tools/covercheck` reads the profile and holds each package's statement
coverage to its floor in `coverage.json`, and the module's total to its
own. A package with no floor fails, so each new one is given one. The
floors are per system, since some code runs only on its own, launchd,
Seatbelt and notifications on a Mac: CI holds Linux's, and a Mac's hold
there. They only rise: `make cover-update` (`go run ./tools/covercheck -update`)
raises each to what the profile measures, rounded down to a tenth, gives a new
package its own and drops one gone, and never lowers one.

**Coverage mustn't hang on scheduling,** or the gate is flaky. A branch
that only a race reaches gets a test that makes the race certain: on
Linux, the queue's claimers once lost their race on some runs and not
others, and so its coverage moved, until a test set sixteen of them off at
once, twenty rounds over, so they lose it every time. Runs on a Mac, and
then in CI, measure the same.

## How it is locked down

- **Actions are pinned to full commit SHAs,** with the version in a comment:
  `actions/checkout` v7.0.1 and `actions/setup-go` v7.1.0. A tag can be moved
  to point at different code; a SHA can't.
- **The token is read-only.** The workflows' permissions are
  `contents: read`, and checkout runs with `persist-credentials: false`, so
  the token isn't left in the clone's git config for later steps to use.
- **Go comes from `go.mod` and `scripts/okf/go.mod`,** both specifying `go 1.27.4`:
  CI installs that version through `go-version-file`, and local builds require at
  least `1.27.4` (using a newer installed Go release when present).
- **The jobs time out** after 10 minutes (`static`), 15 minutes (`cover`, `race`), and 5 minutes (`go`, `okf`).

Changing a pin means changing the SHA and its comment together, to a release
of the action that has been out for some time. `.github/dependabot.yml` checks
weekly (Mondays at `08:00` `America/Denver`) for grouped updates across the
root Go module (`/`), the standalone OKF validator module (`/scripts/okf`), and
`.github/workflows` actions (updating full commit SHAs and version comments
together).

A version tag runs `.github/workflows/release.yml`, which runs `make ci` on
the tagged commit and then builds and publishes a release
([Releases](/tooling/releases.md)).
