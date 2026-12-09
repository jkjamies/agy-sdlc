---
type: Package
title: app
description: The GitHub App people log in through and the person the framework works for, covering the App config, the owner's session, the commits' author, and the guard that keeps the owner's login from agent-written code.
tags: [github-app, configuration, credentials]
resource: internal/platform/app
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:cursor, at: 2026-11-12T21:56:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }]
---

# app

`internal/platform/app` loads the App config and acts as the owner, through the App or
a personal access token, organized across four files: `app.go` (config parsing
and credential-path guards), `session.go` (GitHub session, repo discovery, and
toolchain inspection), `repocache.go` (token-mode repo cache), and `override.go`
(`RepoOverride` resolution).

```json
{
  "auth_mode": "app",
  "client_id": "Iv23li...",
  "owner": "<login>",
  "review_bots": ["coderabbitai[bot]"],
  "max_rounds": 5,
  "cap_label": "needs-human",
  "commit_author": "bot"
}
```

The config holds no secret. The client ID is public by design, and the
owner's login or personal access token has a file of its own
([githubauth](/modules/githubauth.md)).

- **`auth_mode`:** how the owner logs in to GitHub:
  - `app`, the default (`AuthApp`): through the GitHub App's device flow;
  - `token` (`AuthToken`): with a personal access token (`IsTokenAuth()`).
- **`owner`:** the person the agent works for, and acts as. The login must
  be theirs: a user's, or a managed user's, which ends in an underscore and
  the enterprise's short code, as `octocat_acme` does. Their threads count,
  and their new review restarts the round count.
- **`review_bots`:** bots whose review threads count. CodeRabbit,
  `coderabbitai[bot]`, wherever it is listed, is also the reviewer a ready pull
  request waits for before Step 2 reviewer handoff ([resolve](/workflows/resolve.md)).
- **`commit_author`:** whom the agent's commits name as their author:
  - `bot`, the default in `app` mode: the App's bot, with the owner as
    committer;
  - `owner`, the default in `token` mode: the owner, with the bot in a
    `Co-authored-by` line in `app` mode (and no bot trailer in `token` mode,
    since no App bot account exists), for repositories whose push rules accept
    only people's addresses.
- **`login`:** the login file, `~/.agy-sdlc/secrets/github-user.json` by
  default, and the orchestrator's `--github-login` overrides it for every
  command. `LoginFile(path)` reads it alone, so `logout` works with a
  config that is otherwise incomplete. With no config it is the default,
  but a config that can't be read or parsed is an error: it may name a file
  of its own, and falling back on the default would forget the wrong one.
- **`web` and `api`:** where GitHub is, `https://github.com` and
  `https://api.github.com` by default.
- **`app set`** and the page's **The App's settings** (or **Personal access
  token** switch) change the auth mode, client ID, owner, commit author and
  `max_rounds`, and `edit app` anything else ([Running it](/tooling/operations.md)).
  Switching `auth_mode` clears the saved login and adjacent `RepoCache` file
  under the `github-login` lock, rolling both back if writing `github-app.json`
  fails. `Parse` reads a config's JSON as `Load` reads its file, for a change
  checked before it is written.
- **`Load(path)`:**
  - requires `owner` (which must be a login, [ghname](/modules/ghname.md), and
    pass `secretscan.Found`), and requires `client_id` in `app` mode (rejecting
    whitespace, quotes, slashes, fine-grained PAT prefixes, and
    `secretscan.Found` matches so a pasted token cannot be saved as `client_id`;
    optional in `token` mode);
  - defaults `auth_mode` to `app`, `max_rounds` (`DefaultMaxRounds`) to 5,
    `cap_label` to `needs-human`, and `commit_author` to `bot` in `app` mode or
    `owner` in `token` mode;
  - keeps `max_rounds` between `MinMaxRounds` (1) and `MaxMaxRounds` (15);
  - refuses a `web` or `api` that isn't https, so codes and tokens never
    cross a network in the clear. Plain http is allowed only on the
    loopback, as for tests.
- **`LoginApp(path)`:** returns `(githubauth.App, loginFile, error)` reading
  what logging in needs: the client ID (required whenever `auth_mode != "token"`),
  where GitHub is, and the login file, with
  the same check on the addresses. So `agy-orchestrator login` works before
  the rest of the config is set. An `app`-mode config with no client ID
  returns `ErrNoClientID` with the rest, so `login --token` still recognizes
  `app` mode and tells the owner to run `app set --mode token` first.
- **`NewSession(config)` with `Client(ctx)`:** a client that acts as the
  owner, with the login's token, renewed if it's due, and the token itself,
  for git. It refuses a login that isn't the owner's, which would act as
  someone else.
  *Why there is no repo scope in `app` mode:* an App's installation token
  could be cut down to one repo and the permissions a step needs. A person's
  device-flow login can't be: it reaches every repo the App is installed on
  that the owner can reach, with every permission the App has. A fine-grained
  personal access token in `token` mode is scoped to the repositories and
  permissions chosen when the owner creates it on GitHub.
- **`Session.Me()`:** the owner, as the login records them, who commits the
  agent's changes.
- **`Session.Bot(ctx, client)`:** the App's bot account, found from the
  login: a person's token lists only the installations of the App it came
  through, so the first one names the App ([githubapp](/modules/githubapp.md)).
  In `token` mode, it returns an empty `githubapp.Account{}` without calling
  `/user/installations`.
- **`Session.Client(ctx)`** refuses a login that doesn't match the mode: in
  `token` mode one that isn't a fine-grained personal access token, and in
  `app` mode a personal access token, since only a login through the App is
  limited to the App's permissions and repositories.
- **`RepoOverride`, `ReadRepoOverrides(orchPath)`, `ResolveOverride`,
  `Session.InstalledRepos(ctx)`, `RepoInfo(ctx, owner, repo)`,
  `InspectRepo(ctx, owner, repo, ref)`, `ResolveInstalled`, `ResolveRepo`,
  `ResolveRepoFrom(ctx, nameOrFullName, orchPath)` and `ResolveRepoWith`:**
  discover the repositories the App is installed on that the owner can reach
  (capped at `maxPages = 10` per installation list / repo list in `app` mode,
  erroring on truncation; in `token` mode, every page of `/user/repos`, cached
  in `RepoCache` at `Config.RepoCachePath()`, `token-repos.json` beside
  `github-user.json` or `token-repos-<12hex>.json` for a custom login file,
  keyed by owner, API and a domain-separated SHA-256 digest of the token,
  loaded with `os.Lstat` regular-file and `0o077` permission checks and written
  atomically `0600`; `Session.RefreshRepos` drops it),
  read a repository's `ssh_url` and `default_branch`, inspect its root
  toolchain files (`package.json` capped at `2 * maxPackage` = `2 MiB` base64,
  lockfiles, `go.mod`, `gradlew`, `Package.swift`, returning `ErrEmptyRepo` on
  empty repos unless override provides `setup`/`checks`) to infer `setup` and
  `checks` ([repoconfig](/modules/repoconfig.md)), and resolve a short config
  name or `OWNER/REPO` into a full `repoconfig.Config` (rejecting unknown
  fields, trailing JSON, duplicate `github[].repo`, archived repos, and
  ambiguous short names across unarchived installed repos), overlaying the
  owner's per-repo `RepoOverride` settings (`Budget`, including
  `ResetContextTokens`, and `Spend` merged field-by-field so partial overrides
  preserve unset defaults) from `orchestrator.json` when given.
- **`GitHubRepo(cloneURL)`:** reads the owner and name from a github.com
  clone URL in SSH, `ssh://` or HTTPS form.
- **`ReadableSecret(appPath, also...)`:** returns a GitHub credential of the
  owner's that this user can open, if any: the login. It looks at:
  - the paths it is given, such as the owner's login when the worker runs as
    another user;
  - the one the App config names, where `~` is the home of whoever owns the
    config;
  - the default in this user's home.

  `SecretPaths(appPath, also...)` lists every login path `ReadableSecret`
  looks at plus each login's adjacent repository cache (`RepoCachePathFor`),
  whether or not it exists, which is what the Seatbelt sandbox for a repo's
  checks denies ([seatbelt](/modules/seatbelt.md)).

  The worker's guard is built on it ([CLI](/modules/cli.md)), and so is the
  warning `agy-orchestrator serve --shared-user` gives, which names what it
  finds.
