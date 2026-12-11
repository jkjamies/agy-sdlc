---
type: Package
title: githubauth
description: Logging the owner in to GitHub through the App with the device flow, covering the login file, renewal under a lock, and why no App secret is involved.
tags: [github, login, oauth, credentials]
resource: internal/platform/githubauth
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T07:18:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:cursor, at: 2026-11-12T16:56:00Z }, { by: agent:antigravity, at: 2026-11-14T02:30:00Z }, { by: human:jkjamies, at: 2026-11-18T15:52:00Z }]
---

# githubauth

`internal/platform/githubauth` logs the owner in to GitHub through the framework's
GitHub App, with GitHub's device flow, or verifies and stores a personal access
token, and keeps the login fresh:

```sh
agy-orchestrator login [--account ID]          # shows a code to approve at github.com/login/device (or prompts for a token in token mode)
agy-orchestrator login [--account ID] --token  # prompts for a personal access token (or reads from stdin)
agy-orchestrator whoami [--account ID]         # whose the login is, renewing it first if it's due
agy-orchestrator logout [--account ID]         # forgets it here; revoking it is done on GitHub
```

The token acts as the person who logged in:
- In `app` mode:
  - GitHub shows their name with the App's badge.
  - Its audit log names them as the actor of a "GitHub App user-to-server
    token".
  - It can do only what three things all allow: the person's own access, the
    App's permissions, and the App's installation.
- In `token` mode:
  - `VerifyToken` requires a fine-grained personal access token
    (`github_pat_...`), checks it against `/user`, and stores a non-expiring
    `Tokens{Login, ID, Access}` in the login file. Classic tokens (`ghp_...`)
    are refused.
  - A fine-grained personal access token is scoped on GitHub to the specific
    repositories and permissions the owner grants it, plus read-only access to
    public repositories outside that selected set.

Everything the framework does on GitHub uses it: reading tickets, publishing,
fix rounds and handoffs ([app](/modules/app.md)).

## Logging in

1. **`Start`** asks GitHub for a code, with the App's client ID alone. A
   reply that doesn't say how long the code lasts is refused, since the code
   would read as expired before anyone entered it.
2. **The person** opens `github.com/login/device`, enters the code, and
   approves the App.
3. **`Wait`** polls at the interval GitHub gives:
   - `authorization_pending`: it keeps waiting.
   - `slow_down`: it waits as long as GitHub says, or 5 seconds more.
   - An expired code, or a login turned down: the login ends.
   - `device_flow_disabled`: it says to tick **Enable Device Flow** in the
     App's settings.
4. **It asks GitHub whose the login is**, from `/user`, and keeps the login
   and the account ID with the tokens.

*Why the device flow:* it is GitHub's login for terminals, and needs no
secret of the App's. The client ID is public by design, as `gh` publishes
its own, and a login renews without the client secret too. So a copy of the
tool carries no App secret, and someone who has the client ID can only log
in as themselves.

## The login file

Each configured account in `~/.agy-sdlc/accounts/<id>.json` defaults to its own
login file at `~/.agy-sdlc/secrets/github-user-<id>.json`, unless the account
config's `login` names another ([app](/modules/app.md)). When exactly one
account is configured, `login`, `whoami`, and `logout` target it automatically
(and `--github-login` overrides its path); when 2+ accounts exist, `--account
ID` is required so commands never act on the wrong account. Each file holds:
- the person's login and account ID;
- the access token, which in `app` mode lasts 8 hours;
- in `app` mode, the refresh token, which lasts 6 months and is replaced
  each time it is used;
- when each expires. In `token` mode the file holds the personal access
  token alone, with no refresh token or expiry: it lasts as long as GitHub
  lets it.

It is written through a temporary file and a rename, mode 600 in a mode 700
directory, and refused if other users can read it. `Tokens` prints as the
person's login, never the tokens.

## Renewal

`Source.Token` hands out the access token, renewing it 5 minutes before it
expires. A token-mode login has no expiry and is never renewed; when GitHub
refuses it, `login --token` saves a new one.
- **One renewal at a time:**
  - Renewing spends the refresh token, which GitHub then refuses.
  - So a renewal happens under a per-login-file lock beside the login file
    (`github-login` for `github-user.json`, or `github-login-<12hex>` keyed to
    the cleaned path for per-account and custom login files), which every
    process using that account shares, waiting up to 30 seconds for another
    process's without blocking concurrent renewals of separate accounts.
  - It also works from the login as stored at that moment. A process that
    waited uses the other's renewal, rather than spend the old refresh token
    twice.
- **Logging in again:** no login, a refresh token GitHub refuses
  (`bad_refresh_token`), or one past its expiry each return
  `ErrLoginNeeded`, which says to run `login`.
- **A new pair that can't be saved fails loudly,** since the refresh token
  it replaced is spent.
- **A new login is saved under the same lock** (`Source.Replace` and
  `Source.Lock`), by `login` and by the page, so a renewal of the old login
  under way can't write it back over the new one, a failed cache clear or
  config save rolls back to the previous login and repository cache under that
  lock, `auth_mode` switches clear the saved login and repository cache under
  same lock (and a login finishing after a mode or owner change rechecks
  `accounts/<id>.json` under the lock and refuses to overwrite the new mode's or
  owner's login), and both `login` and the Setup page sync repositories into
  `orchestrator.json` after saving a token.

## What it can't protect

On a single-user Mac, anything running as the person can read the login
file, including code the agent's checks run (`--shared-user`). What limits
the damage:
- in `app` mode, the token's own limits: the person's access, the App's
  permissions, the App's repositories, and 8 hours at a time;
- in `token` mode, the personal access token's own limits: the
  repositories and permissions it was made with, until it expires or is
  revoked on GitHub;
- in `app` mode, the refresh token is the part worth stealing, and using it anywhere else
  makes the next renewal here fail, which says to log in again.

Anyone can start a login with the public client ID, and whoever gets a
person to enter *their* code gets that person's login. So `login` says to
enter only a code you started yourself, there
([Security](/standards/security.md)).
