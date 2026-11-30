---
type: Package
title: ghname
description: What can be a name on GitHub, a login a user's or a managed user's, checked with nothing of GitHub's API, so a run links no GitHub client.
tags: [github, names, validation]
resource: internal/platform/ghname
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-16T02:27:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# ghname

`internal/platform/ghname` says what can be a name on GitHub, with nothing of
GitHub's API in it.

- `IsLogin(s)` says whether `s` can be a GitHub login: letters, digits and
  hyphens, at most 39 characters, or a managed user's, which adds an
  underscore and the enterprise's short code, as `octocat_acme` does. It
  is looser than GitHub's rules for a new name, which allow no doubled
  hyphen, on purpose: refusing a real login would stop its owner, while a
  wrong one only fails to match the login GitHub reports.

The App config's `owner` ([app](/modules/app.md)), `init --owner`, `app
set --owner` and a repo config's reviewers
([repoconfig](/modules/repoconfig.md)) all ask it, so they can't disagree.

*Why a package of its own:* it was [githubapp](/modules/githubapp.md)'s,
the GitHub client, so a repo config, and the run that links the repo
configs, linked the client with it. The run executes agent code and never
reaches GitHub, which the [architecture tests](/tooling/architecture-tests.md)
now hold: nothing `internal/worker/run` links is a GitHub client.
