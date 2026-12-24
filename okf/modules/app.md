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

`internal/platform/app` loads the shared GitHub defaults (`~/.agy-sdlc/github-app.json`)
and per-account configs (`~/.agy-sdlc/accounts/<id>.json`) and acts as each
account's owner, through a GitHub App or a fine-grained personal access token,
organized across five files: `app.go` (shared defaults, merged `Config`, and
credential-path guards), `registry.go` (`Account`, `Registry`, `LoadRegistry`,
and fail-closed account/repo resolution), `session.go` (GitHub session, repo
discovery, and toolchain inspection), `repocache.go` (per-account token-mode
repo cache), and `override.go` (`RepoOverride` resolution).

Global defaults (`~/.agy-sdlc/github-app.json`):

```json
{
  "review_bots": ["coderabbitai[bot]"],
  "max_rounds": 5,
  "cap_label": "needs-human"
}
```

Per-account config (`~/.agy-sdlc/accounts/<id>.json`, where `<id>` matches
`^[a-z0-9][a-z0-9-]{0,31}$`, suggested as `<owner>-<mode>` such as
`alice-acme-app` or `alice-token`):

```json
{
  "id": "alice-acme-app",
  "auth_mode": "app",
  "client_id": "Iv23li...",
  "owner": "<login>",
  "commit_author": "bot"
}
```

The configs hold no secret. The client ID is public by design, and each
account's login or personal access token has a file of its own
([githubauth](/modules/githubauth.md)). Individual `accounts/<id>.json` files
may optionally override `review_bots`, `max_rounds`, or `cap_label` and
otherwise inherit them from `github-app.json`.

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
- **`login`:** optional per-account login file override, defaulting to
  `~/.agy-sdlc/secrets/github-user-<id>.json` (`DefaultLoginFor(id)`).
  `LoginFileFor(acctPath)` reads it alone from an account config, so `logout`
  works with a config that is otherwise incomplete. When `--github-login` is
  passed with a single configured account it overrides that account's login
  path; with multiple accounts, each account uses its own login file.
- **`web` and `api`:** where GitHub is, `https://github.com` and
  `https://api.github.com` by default.
- **`app set`** changes the shared defaults in `github-app.json`
  (`--max-rounds`, `--cap-label`, `--review-bot`), **`account add|set|remove|list`**
  manages per-account files under `accounts/<id>.json` (and `edit app` /
  `edit account ID` edits them directly; [Running it](/tooling/operations.md)).
  Switching an account's `auth_mode` clears that account's saved login and
  adjacent `RepoCache` file under its per-file renewal lock, rolling both back
  if writing `accounts/<id>.json` fails.
- **`LoadDefaults(appPath)` / `ParseDefaults` and `LoadAccount(acctPath)` / `ParseAccount`:**
  - disallow unknown fields and reject `secretscan.Found` matches on non-secret
    fields without echoing the match;
  - require `id` (`ValidAccountID`, matching `<id>.json`), `owner` (which must
    be a login, [ghname](/modules/ghname.md)), and `client_id` in `app` mode
    (rejecting whitespace, quotes, slashes, fine-grained PAT prefixes, and
    `secretscan.Found` matches);
  - default `auth_mode` to `app`, `max_rounds` (`DefaultMaxRounds`) to 5,
    `cap_label` (`DefaultCapLabel`) to `needs-human`, and `commit_author` to
    `bot` in `app` mode or `owner` in `token` mode;
  - keep `max_rounds` between `MinMaxRounds` (1) and `MaxMaxRounds` (15);
  - refuse a `web` or `api` that isn't https, so codes and tokens never
    cross a network in the clear. Plain http is allowed only on the
    loopback, as for tests.
- **`LoadRegistry(appPath)`:** loads `github-app.json` defaults and every
  regular `*.json` file under `accounts/` beside `appPath`, rejecting symlinks
  on `accounts/` or its entries, filename/ID mismatches, duplicate IDs, and
  invalid account configs. `ResolveAccount(id)` and `ResolveForRepo(ov)` merge
  defaults + account into a `Config` carrying `AccountID` and fail closed
  (`ErrUnboundAccount`, `ErrUnknownAccount`, `ErrNoAccounts`,
  `ErrAccountRequired`) without ever falling back across accounts or tokens.
- **`LoginAppFor(acctPath)`:** returns `(githubauth.App, loginFile, error)`
  reading what logging in needs from one account file: the client ID (required
  whenever `auth_mode != "token"`), where GitHub is, and the login file, with
  the same check on the addresses. An `app`-mode account with no client ID
  returns `ErrNoClientID` with the rest, so `login --token` still recognizes
  `app` mode and tells the owner to run `account set <id> --mode token` first.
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
  in `RepoCache` (`version: 2`, refreshing earlier cached SSH URLs) at
  `Config.RepoCachePath()`, `token-repos-<id>.json` beside
  `github-user-<id>.json` (or `token-repos.json` beside `github-user.json`, or
  `token-repos-<12hex>.json` for another custom login file),
  keyed by version, owner, API and a domain-separated SHA-256 digest of the token,
  loaded with `os.Lstat` regular-file and `0o077` permission checks and written
  atomically `0600`; `Session.RefreshRepos` drops it),
  build each discovered repository's credential-free HTTPS `clone_url` (or
  permitted loopback `http://` when `web` uses loopback HTTP and the API
  supplies no non-credentialed `https://` `clone_url`, via `HTTPSCloneURL` from
  the account's `web` origin or the API's non-credentialed HTTPS `clone_url`)
  alongside `default_branch`, inspect its root
  toolchain files (`package.json` capped at `2 * maxPackage` = `2 MiB` base64,
  lockfiles, `go.mod`, `gradlew`, `Package.swift`, returning `ErrEmptyRepo` on
  empty repos unless override provides `setup`/`checks`) to infer `setup` and
  `checks` ([repoconfig](/modules/repoconfig.md)), and resolve a short config
  name or `OWNER/REPO` into a full `repoconfig.Config` (rejecting unknown
  fields, trailing JSON, duplicate `github[].repo`, archived repos,
  conflicting `full_name` / `clone_url` repositories in `RepoOverride.Validate`,
  `ResolveOverride`, and `Session.ResolveRepoWith`, and
  ambiguous short names across unarchived installed repos), overlaying the
  owner's per-repo `RepoOverride` settings (`Budget`, including
  `ResetContextTokens`, `Spend` merged field-by-field so partial overrides
  preserve unset defaults, and `PRTemplate` / `PRAuthor`—each validated via
  `ApplyTo(...).Validate()` and counted by `HasBaseSettings` / `IsSetUp`) from
  `orchestrator.json` when given. Each
  `RepoOverride` also carries `account` (bound account ID), `full_name`
  (`OWNER/REPO`), and `ambiguous` (`true` with `account: ""` and `off: true`
  when newly discovered by 2+ accounts, failing closed until bound via
  `repo set --account`).
- **`HTTPSCloneURL(web, owner, repo)`, `GitHubRepo(cloneURL)`, and
  `GitHubRepoFor(fullName, cloneURL, web)`:** `HTTPSCloneURL` trims `web`
  (defaulting to `https://github.com` when empty) and appends
  `/<owner>/<repo>.git`; it does not enforce HTTPS or strip userinfo itself, so
  its credential-free HTTPS (or permitted loopback `http://`) clone URL
  guarantee requires a validated, credential-free `web` origin. `GitHubRepo`
  reads the owner and name from a
  `github.com` clone URL in SSH, `ssh://`, or HTTPS form. `GitHubRepoFor`
  resolves owner and repository from `fullName` (`OWNER/REPO`) and/or
  `cloneURL` against `github.com` or `web`'s host (using canonical origin
  normalization for HTTPS and permitted loopback HTTP so equivalent default
  ports `:443`/`:80` match while non-default ports stay distinct, plus
  `git@`/`ssh://` hostname matching), and fails closed when both `fullName` and
  a remote `cloneURL` are present and identify different repositories.
- **`ReadableSecret(appPath, also...)`:** returns any GitHub credential of the
  owner's that this user can open, if any: any account's login file or adjacent
  token repo cache. It looks at:
  - the paths it is given, such as `--owner-login` when the worker runs as
    another user;
  - every account config under `accounts/*.json` beside `appPath` (both its
    configured `login` and its default `github-user-<id>.json`), where `~` is
    the home of whoever owns the config;
  - any `github-user*.json` files in `~/.agy-sdlc/secrets/` (for both the
    config owner's home and the current user's home), plus the legacy default
    path;
  - every adjacent `RepoCachePathFor` cache for each candidate login path.

  `SecretPaths(appPath, also...)` lists every login path and adjacent
  repository cache `ReadableSecret` looks at, whether or not it exists, which
  is what the Seatbelt sandbox for a repo's checks denies
  ([seatbelt](/modules/seatbelt.md)).

  The worker's guard is built on it ([CLI](/modules/cli.md)), and so is the
  warning `agy-orchestrator serve --shared-user` gives, which names what it
  finds.
