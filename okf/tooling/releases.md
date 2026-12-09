---
type: Tooling
title: Releases
description: How a version tag becomes a release of this repository, with both binaries for macOS, their checksums and the install script, how the workflow is locked down, and how install.sh checks what it installs.
tags: [release, distribution, github-actions, install]
resource: .github/workflows/release.yml
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: human:jkjamies, at: 2026-10-15T20:51:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-18T15:52:00Z }, { by: agent:antigravity, at: 2026-11-30T15:30:00Z }, { by: agent:antigravity, at: 2026-12-09T22:03:00Z }]
---

# Releases

The framework installs as a CLI tool, `agy-orchestrator` and
`agy-worker`, with no checkout and no Go toolchain. Releases live on this
repository alone, so only people who can read it can download them, and
nothing is published anywhere else. *Why:* the owner wants nothing public,
which rules out Homebrew.

## Cutting one

A release is the owner's to cut, by pushing a version tag:

```sh
git tag v0.1.0
git push origin v0.1.0
```

`.github/workflows/release.yml` then:
1. **checks the tag:** it starts with `v` and a digit, and holds only
   letters, digits, `.`, `_` and `-`, since it goes into file names;
2. **runs the gate** on the tagged commit: `AGY_BROWSER_TESTS=1 make ci` and
   `git diff --exit-code` ([CI](/tooling/ci-gates.md));
3. **builds both binaries** for Apple silicon and Intel Macs, with cgo off,
   `-trimpath`, `-ldflags "-s -w -X main.version=${TAG}"` (symbols stripped,
   tag stamped in as their version so `version` names it, [CLI](/modules/cli.md));
4. **packs each Mac's pair** as `agy-sdlc_<tag>_darwin_<arch>.tar.gz`, with
   `arch` `arm64` or `amd64`, copies `scripts/install.sh`, and writes
   `SHA256SUMS` for them all;
5. **creates the release** on this repository with `gh` (`--generate-notes`),
   attaching the tarballs, `SHA256SUMS` and `scripts/install.sh`.

## How it is locked down

- **Only a `v*` tag starts it,** and the tag is read from the environment,
  never spliced into a script.
- **Actions are pinned** to the same full commit SHAs as CI.
- **Only this workflow can write,** with `contents: write`; CI stays
  read-only. Checkout keeps no credentials, and the token reaches `gh`
  alone, in the last step.
- **The job times out after 15 minutes.**

## Installing one

`scripts/install.sh`, attached to every release, installs it:

```sh
gh release download --repo jkjamies/agy-sdlc --pattern install.sh
sh install.sh            # the newest release
sh install.sh v0.1.0     # that release
```

It:
- **downloads with `gh`,** as the person running it, from
  `AGY_SDLC_REPO`, `jkjamies/agy-sdlc` by default;
- **takes this Mac's build:** `uname -m` of `arm64`/`aarch64` or `x86_64`/`amd64`,
  and only on macOS;
- **holds the version** to a release's characters before it names a file;
- **checks the tarball** against its one line in `SHA256SUMS` before
  unpacking in a mode-`700` temp dir (cleaned via `EXIT`/`HUP`/`INT`/`TERM`
  traps), verifying each unpacked binary is a regular file and not a symlink,
  and refusing a mismatch, a missing line or a repeated one;
- **installs both binaries,** mode 755, into `AGY_SDLC_BIN`,
  `~/.local/bin` by default, each through a rename, so an orchestrator
  running then keeps the binary it started with;
- **says to add that folder to `PATH`** where it isn't, then prints each
  binary's `version`.

Running it again with a newer version upgrades; `start` then runs the new
binary ([Running it](/tooling/operations.md)).

## What it doesn't do

- **No code signing or notarization.** Files `gh` downloads carry no
  quarantine mark, so macOS runs them. A company that wants signed builds,
  or to push them to Macs through its MDM, needs an Apple Developer ID and a
  signed `.pkg`, which isn't built.
- **No other platforms.** The framework runs on a Mac, so only macOS
  builds are made.
- **The checksums prove the download, not the release.** `SHA256SUMS` comes
  from the same release as the tarballs, so it catches a broken or
  swapped download, not a release made by someone who could push a tag.
  Who can push tags is this repository's to limit.
