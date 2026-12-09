---
type: Package
title: githubapp
description: The REST and GraphQL client every call to GitHub goes through, acting as the owner with their login, and why the App never acts as itself.
tags: [github, api, client]
resource: internal/platform/githubapp
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-16T02:27:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:antigravity, at: 2026-11-13T19:18:00Z }, { by: human:jkjamies, at: 2026-11-18T15:52:00Z }]
---

# githubapp

`internal/platform/githubapp` calls GitHub's REST and GraphQL APIs with the standard
library alone, acting as the owner with the token
[githubauth](/modules/githubauth.md) keeps. Least-privilege
[architecture tests](/tooling/architecture-tests.md) restrict `githubapp`,
`githubauth`, and `app` to `internal/publisher/`, `internal/orchestrator/`
(excluding `page`), and `cmd/`, keeping them out of `worker/`, `validator/`,
`planner/`, `orchestrator/page`, and non-GitHub `platform/` packages.

- `Client.Do` and `Client.DoAccept` send each call with one `Authorization` header,
  the API version header, and `Accept` (`application/vnd.github+json` by default or
  an explicit media type such as `application/vnd.github.full+json`), refusing
  redirects to non-`https` (non-loopback) targets so tokens never cross a network
  in the clear. Calls time out after 60 seconds
  (preserving any explicit positive `Timeout` on a custom `Client.HTTP` and
  defaulting zero timeouts back to 60 seconds), and responses are capped at
  16 MB.
- `Client.Download(ctx, rawURL, dst, maxBytes)` streams an authenticated GitHub
  attachment (such as `github.com/user-attachments/files/...`) into `dst` up to
  `maxBytes` (default `50 MiB`, `2m` default timeout, capped at 10 redirects),
  attaching `Authorization` only for `github.com`, `api.github.com`, or
  `Client.API`'s host, restricting requests and redirects to HTTPS (plus
  loopback when `Client.API` is loopback), stripping `Authorization` and
  `Cookie` headers on any cross-origin redirect, and scrubbing nested transport
  or redirect errors so pre-signed CDN URLs never leak.
- `Client.JobLogTail(ctx, owner, repo, jobID, maxBytes)` fetches a bounded
  trailing log from `GET /repos/{owner}/{repo}/actions/jobs/{job_id}/logs`
  after validating `owner`, `repo`, and positive `jobID`. It restricts
  redirects to HTTPS GitHub (`github.com`, `*.github.com`, `Client.API`'s host),
  `githubusercontent.com` / `*.githubusercontent.com`, and
  `*.blob.core.windows.net` hosts (plus loopback when `Client.API` itself is
  loopback), strips `Authorization` and `Cookie` headers across cross-origin
  redirects, caps kept bytes at 8 MiB (reading up to 4 KiB of bounded scan
  lookahead past the limit), scans the full downloaded buffer with
  [secretscan](/modules/secretscan.md) before slicing—withholding the **entire**
  returned log behind rule-only `[credential withheld: ...]` if any match is
  found—drops any incomplete trailing line when truncated (prepending
  `[job log truncated at download limit]\n` within `maxBytes`), and returns a
  whole-line UTF-8 tail of at most `maxBytes` (defaulting to 64 KiB).
- `API`, `Account` (`Email()` returning GitHub's noreply address
  `<id>+<login>@users.noreply.github.com`), and `BotFor(ctx, api)` (resolving
  the App's `<slug>[bot]` account from `/user/installations` and `/users/{slug}[bot]`)
  live here so [app](/modules/app.md) and [publish](/modules/publish.md) share
  GitHub account contracts without upward coupling.
- A non-2xx response becomes an `*Error` with the status and the start of
  the body. GraphQL reports errors in a 200 response, so those become a
  `*GraphQLError`, with GitHub's type for it. `Forbidden(err)` says whether
  either is GitHub refusing what the login may not do: a 403, or
  `FORBIDDEN`, as for what the App has no permission to read.

The package is named for the App, which it once signed in as. It no longer
does: the App never acts as itself, so nothing here holds a key or mints a
token. *Why:*
- Acting as the App needed its private key on every machine that ran the
  tool, and the key can act on every repository the App is installed on.
- CodeRabbit skips a pull request a bot opens, and doesn't act on the
  App's bot asking it to review one.

A login does what three things all allow: the owner's access, the App's
permissions, and the repositories the App is installed on. The App is
created with exactly Contents, Pull requests and Issues read and write, and
no Workflows permission, so no login through it can modify `.github/workflows`
files on GitHub
([Machine setup](/tooling/machine-setup.md)).
