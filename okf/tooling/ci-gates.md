---
type: Tooling
title: CI
description: The one workflow every pull request and push to main runs, covering gofmt, vet and test with pinned actions and a read-only token.
tags: [ci, github-actions, gates]
resource: https://github.com/jkjamies/agy-sdlc/blob/main/.github/workflows/ci.yml
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T20:29:00Z }
---

# CI

`.github/workflows/ci.yml` runs one job, `test`, on every pull request and
every push to `main`:

1. `gofmt -l .` must print nothing.
2. `go vet ./...`
3. `go test ./...`, which includes the [OKF conformance](/tooling/okf-conformance.md)
   tests.

The same three commands are the local gate ([Go conventions](/standards/go-conventions.md)).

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
