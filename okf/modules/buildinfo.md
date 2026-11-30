---
type: Package
title: buildinfo
description: The version line both binaries print, from the version a release stamps in and the commit the build recorded.
tags: [version, release, cli]
resource: internal/platform/buildinfo
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T20:31:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# buildinfo

`internal/platform/buildinfo` says which build of a binary is running, for the
`version` command of both ([CLI](/modules/cli.md)):

```text
agy-orchestrator v0.1.0 (commit d69c60f9a601, committed 2026-10-15T20:06:00Z, go1.27.1)
```

- **The version** is what a release stamps into `main.version` with
  `-ldflags "-X main.version=<tag>"` ([Releases](/tooling/releases.md)), or
  `dev` for a build from source.
- **The commit, its time and the Go version** come from the build's own
  record, `runtime/debug.ReadBuildInfo`, where it has them: `go build` in
  a checkout records the commit. A commit built from a tree with changes
  it doesn't hold is marked `modified`.

*Why:* an installed binary has no checkout beside it, so the version line
is how to tell which release is running, and whether it is the one a
release built.
