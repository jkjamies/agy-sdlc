---
type: Platform-Package
title: app
description: The GitHub App people log in through and the person the framework works for, covering the App config, the owner's session, the commits' author, and the guard that keeps the owner's login from agent-written code.
tags: [github-app, configuration, credentials]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/app
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T01:00:00Z }
---

# app

`internal/app` loads the App config and acts as the owner, through the App.

```json
{
  "client_id": "Iv23li...",
  "owner": "<login>",
  "review_bots": ["coderabbitai[bot]"],
  "max_rounds": 3,
  "cap_label": "needs-human",
  "commit_author": "bot"
}
```

The config holds no secret. The client ID is public by design, and the
owner's login has a file of its own ([githubauth](/modules/githubauth.md)).

- **`owner`:** the person the agent works for, and acts as. The login must
  be theirs: a user's, or a managed user's, which ends in an underscore and
  the enterprise's short code, as `octocat_acme` does. Their threads count,
  and their new review restarts the round count.
- **`review_bots`:** bots whose review threads count. CodeRabbit,
  `coderabbitai[bot]`, wherever it is listed, is also the reviewer a draft
  waits for ([resolve](/workflows/resolve.md)).
- **`commit_author`:** whom the agent's commits name as their author:
  - `bot`, the default: the App's bot, with the owner as committer;
  - `owner`: the owner, with the bot in a `Co-authored-by` line, for
    repositories whose push rules accept only people's addresses.
- **`login`:** the login file, `~/.agy-sdlc/secrets/github-user.json` by
  default, and the orchestrator's `--github-login` overrides it for every
  command. `LoginFile(path)` reads it alone, so `logout` works with a
  config that is otherwise incomplete. With no config it is the default,
  but a config that can't be read or parsed is an error: it may name a file
  of its own, and falling back on the default would forget the wrong one.
- **`web` and `api`:** where GitHub is, `https://github.com` and
  `https://api.github.com` by default.
- **`app set`** and the page's **The App's settings** change the client ID,
  the owner and the commit author, and `edit app` anything else
  ([Running it](/tooling/operations.md)). `Parse` reads a config's JSON as
  `Load` reads its file, for a change checked before it is written.
- **`Load(path)`:**
  - requires `client_id` and `owner`, and an `owner` that can be a login
    ([githubapp](/modules/githubapp.md));
  - defaults `max_rounds` to 3, `cap_label` to `needs-human` and
    `commit_author` to `bot`;
  - keeps `max_rounds` between 1 and 10;
  - refuses a `web` or `api` that isn't https, so codes and tokens never
    cross a network in the clear. Plain http is allowed only on the
    loopback, as for tests.
- **`LoginApp(path)`:** reads only what logging in needs, the client ID,
  where GitHub is and the login file, with the same check on the
  addresses. So
  `agy-orchestrator login` works before the rest of the config is set.
- **`NewSession(config)` with `Client(ctx)`:** a client that acts as the
  owner, with the login's token, renewed if it's due, and the token itself,
  for git. It refuses a login that isn't the owner's, which would act as
  someone else.
  *Why there is no repo scope:* an App's installation token could be cut
  down to one repo and the permissions a step needs. A person's login
  can't be: it reaches every repo the App is installed on that the owner
  can reach, with every permission the App has.
- **`Session.Me()`:** the owner, as the login records them, who commits the
  agent's changes.
- **`Session.Bot(ctx, client)`:** the App's bot account, found from the
  login: a person's token lists only the installations of the App it came
  through, so the first one names the App ([publish](/modules/publish.md)).
- **`GitHubRepo(cloneURL)`:** reads the owner and name from a github.com
  clone URL in SSH, `ssh://` or HTTPS form.
- **`ReadableSecret(appPath, also...)`:** returns a GitHub credential of the
  owner's that this user can open, if any: the login. It looks at:
  - the paths it is given, such as the owner's login when the worker runs as
    another user;
  - the one the App config names, where `~` is the home of whoever owns the
    config;
  - the default in this user's home.

  `SecretPaths(appPath, also...)` lists every path it looks at, whether or
  not it exists, which is what the Seatbelt sandbox for a repo's checks
  denies ([seatbelt](/modules/seatbelt.md)).

  The worker's guard is built on it ([CLI](/modules/cli.md)), and so is the
  warning `agy-orchestrator serve --shared-user` gives, which names what it
  finds.
