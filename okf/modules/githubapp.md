---
type: Platform-Package
title: githubapp
description: Signing in as the GitHub App, covering the JWT, installation tokens scoped to one repo, and the REST and GraphQL client.
tags: [github, github-app, auth, tokens]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/githubapp
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T00:00:00Z }
---

# githubapp

`internal/githubapp` signs in as the GitHub App with the standard library
alone.

- `LoadKey(path)` reads the App's PEM key, PKCS#1 as GitHub issues it, or
  PKCS#8.
- `App.JWT()` signs an RS256 token as the App, with `iss` set to the client
  ID. `iat` is backdated 60 seconds for clock drift, and `exp` is 9 minutes
  ahead, inside GitHub's 10-minute limit.
- `App.InstallationToken(ctx, owner, repo, perms)` finds the App's
  installation on the repo, then mints a token limited to that one repo and to
  the named permissions, such as `{"contents": "write"}`. Tokens last an hour,
  so callers mint one just before they need it.
- `Client` sends REST and GraphQL calls with one `Authorization` header and
  the API version header. Calls time out after 60 seconds, and responses are
  capped at 16 MB. A non-2xx response becomes an `*Error` with the status and
  the start of the body. GraphQL reports errors in a 200 response, so those
  become errors too.

Who needs which permissions:

| Step | Permissions |
|---|---|
| `resolve`, reading | contents, pull requests and issues read |
| `resolve`, labels and handoffs | pull requests and issues write |
| `publish` | contents, pull requests and issues write |

The App itself is created with exactly Contents, Pull requests and Issues
read and write, and no Workflows permission, so no token can change CI
([Machine setup](/tooling/machine-setup.md)).
