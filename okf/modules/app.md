---
type: Platform-Package
title: app
description: The GitHub App the framework acts as and the person it works for, covering the App config, sessions that mint tokens for one repo, and the guard that keeps the key from agent-written code.
tags: [github-app, configuration, credentials]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/app
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T21:55:00Z }
---

# app

`internal/app` loads the App config and acts as the App.

```json
{
  "client_id": "Iv23li...",
  "private_key": "~/.agy-sdlc/secrets/github-app.pem",
  "owner": "<login>",
  "review_bots": ["coderabbitai[bot]"],
  "max_rounds": 3,
  "cap_label": "needs-human"
}
```

- **`review_bots`:** bots whose review threads count. CodeRabbit,
  `coderabbitai[bot]`, wherever it is listed, is also the reviewer a draft
  waits for ([resolve](/workflows/resolve.md)).
- **`Load(path)`:**
  - requires `client_id`, `private_key` and `owner`;
  - defaults `max_rounds` to 3 and `cap_label` to `needs-human`;
  - keeps `max_rounds` between 1 and 10.
- **`Config.App()`:** loads the key, and refuses a file other users can read,
  as ssh does.
- **`LoginApp(path)`:** reads only what logging in needs: the client ID,
  which is public, and where GitHub is (`web`, default `https://github.com`,
  and `api`). It needs no key, so `agy-orchestrator login` works where the
  App's key isn't kept ([githubauth](/modules/githubauth.md)). It refuses a
  `web` or `api` that isn't https, so codes and tokens never cross a network
  in the clear. Plain http is allowed only on the loopback, as for tests.
- **`NewSession(config, owner, repo)` with `Client(ctx, perms)`:** mints an
  installation token for that one repo, limited to `perms`
  ([githubapp](/modules/githubapp.md)).
- **`Session.Bot(ctx, client)`:** finds the App's bot user, for commit
  authorship.
- **`GitHubRepo(cloneURL)`:** reads the owner and name from a github.com
  clone URL in SSH, `ssh://` or HTTPS form.
- **`ReadableKey(configPath)`:** says whether this user can open the App key,
  either the one the config names or the default at
  `~/.agy-sdlc/secrets/github-app.pem`. The worker's key guard is built on it
  ([CLI](/modules/cli.md)).
