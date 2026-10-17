---
type: Platform-Package
title: githubapp
description: The REST and GraphQL client every call to GitHub goes through, acting as the owner with their login, and why the App never acts as itself.
tags: [github, api, client]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/githubapp
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T02:27:00Z }
---

# githubapp

`internal/githubapp` calls GitHub's REST and GraphQL APIs with the standard
library alone, acting as the owner with the token
[githubauth](/modules/githubauth.md) keeps.

- `Client` sends each call with one `Authorization` header and the API
  version header. Calls time out after 60 seconds, and responses are capped
  at 16 MB.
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
- CodeRabbit skips a pull request a bot opens, and didn't act on the
  App's bot asking it to review one, live on KodalityWasm #54.

A login does what three things all allow: the owner's access, the App's
permissions, and the repositories the App is installed on. The App is
created with exactly Contents, Pull requests and Issues read and write, and
no Workflows permission, so no login through it can change CI
([Machine setup](/tooling/machine-setup.md)).
