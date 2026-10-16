---
type: Tooling
title: CI
description: The one workflow every pull request and push to main runs, covering gofmt, vet, the tests with the page in Chrome, and a coverage gate whose floors only rise, with pinned actions and a read-only token.
tags: [ci, github-actions, gates]
resource: https://github.com/jkjamies/agy-sdlc/blob/main/.github/workflows/ci.yml
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T02:33:00Z }
---

# CI

`.github/workflows/ci.yml` runs four jobs, side by side, on every pull
request and every push to `main`:

| Job | What it runs |
|---|---|
| `lint` | `gofmt -s -l .`, which must print nothing; `go vet ./...` for Linux and again with `GOOS=darwin`, since a file can be built for one system alone; and `go mod tidy -diff` and `go mod verify` |
| `test` | `go test -coverprofile=cover.out ./...`, with `AGY_BROWSER_TESTS=1`: the [OKF conformance](/tooling/okf-conformance.md), [architecture and lint](/tooling/architecture-tests.md) tests, and the page in Chrome; then the coverage gate, `go run ./tools/covercheck cover.out coverage.json` |
| `race` | `go test -race ./...`, but the browser's, which `test` runs |
| `build` | `go build ./...` for each system a release ships for: Apple silicon, Intel Macs and Linux |

The local gate ([Go conventions](/standards/go-conventions.md)) is these
checks, with one difference: CI sets `AGY_BROWSER_TESTS=1`, so a missing
Chrome fails the page's browser test, while a local run without it skips
that test when it finds no Chrome. Set it on the local `go test` to run as
CI does.
`main`'s ruleset requires `test` to pass on a pull request; the others run
beside it, and become required when the ruleset names them.

## The page in a browser

`TestEveryFormOfThePageWorksInABrowser` serves the [page](/modules/page.md)
on a loopback port and has headless Chrome submit each of its forms from
the page itself, its HTML and headers as they are, but the script policy,
with one line added that submits the form as a click does. Each must be
done, and posted with the page's own `Origin`. The runner has Chrome, and
`AGY_BROWSER_TESTS=1` makes a missing one a failure there; elsewhere it
skips the test, and `AGY_BROWSER_TESTS=0` skips it anywhere.

*Why:* what a browser sends with a form is what the page's guards judge,
and tests that build the request themselves can't say what that is. Twice
they didn't: under `no-referrer`, from the header and then from a `<meta>`
in the HTML, Chrome posted every form with `Origin: null`, and the page
refused each, while every test passed.

## The coverage gate

`tools/covercheck` reads the profile and holds each package's statement
coverage to its floor in `coverage.json`, and the module's total to its
own. A package with no floor fails, so each new one is given one. The
floors are per system, since some code runs only on its own, launchd,
Seatbelt and notifications on a Mac: CI holds Linux's, and a Mac's hold
there. They only rise: `go run ./tools/covercheck -update` raises each to
what the profile measures, rounded down to a tenth, gives a new package its
own and drops one gone, and never lowers one.

**Coverage mustn't hang on scheduling,** or the gate is flaky. A branch
that only a race reaches gets a test that makes the race certain: on
Linux, the queue's claimers once lost their race on some runs and not
others, and so its coverage moved, until a test set sixteen of them off at
once, twenty rounds over, so they lose it every time. Runs on a Mac, and
then in CI, measure the same.

## How it is locked down

- **Actions are pinned to full commit SHAs,** with the version in a comment:
  `actions/checkout` v7.0.1 and `actions/setup-go` v7.0.0. A tag can be moved
  to point at different code; a SHA can't.
- **The token is read-only.** The workflow's permissions are
  `contents: read`, and checkout runs with `persist-credentials: false`, so
  the token isn't left in the clone's git config for later steps to use.
- **Go comes from `go.mod`,** through `go-version-file`, so CI and local
  builds use the same version.
- **The job times out after 10 minutes.**

Changing a pin means changing the SHA and its comment together, to a release
of the action that has been out for some time.

A version tag runs a second workflow, `release.yml`, which runs the same
gate on the tagged commit and then builds and publishes a release
([Releases](/tooling/releases.md)).
