---
type: Platform-Package
title: githubauth
description: Logging the owner in to GitHub through the App with the device flow, covering the login file, renewal under a lock, and why no App secret is involved.
tags: [github, login, oauth, credentials]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/githubauth
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T07:18:00Z }
---

# githubauth

`internal/githubauth` logs the owner in to GitHub through the framework's
GitHub App, with GitHub's device flow, and keeps the login fresh:

```sh
agy-orchestrator login    # shows a code to approve at github.com/login/device
agy-orchestrator whoami   # whose the login is, renewing it first if it's due
agy-orchestrator logout   # forgets it here; revoking it is done on GitHub
```

The token acts as the person who logged in:
- GitHub shows their name with the App's badge.
- Its audit log names them as the actor of a "GitHub App user-to-server
  token".
- It can do only what three things all allow: the person's own access, the
  App's permissions, and the App's installation.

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

The login file is `~/.agy-sdlc/secrets/github-user.json`, unless the App
config's `login` names another ([app](/modules/app.md)). Every orchestrator
command uses that one file, so the login it acts with is the one `login`
saved, and `--github-login` names another for all of them. The file holds:
- the person's login and account ID;
- the access token, which lasts 8 hours;
- the refresh token, which lasts 6 months and is replaced each time it is
  used;
- when each expires.

It is written through a temporary file and a rename, mode 600 in a mode 700
directory, and refused if other users can read it. `Tokens` prints as the
person's login, never the tokens.

## Renewal

`Source.Token` hands out the access token, renewing it 5 minutes before it
expires.
- **One renewal at a time:**
  - Renewing spends the refresh token, which GitHub then refuses.
  - So a renewal happens under the `github-login` lock beside the login
    file, which every process using the login shares, waiting up to 30
    seconds for another process's.
  - It also works from the login as stored at that moment. A process that
    waited uses the other's renewal, rather than spend the old refresh token
    twice.
- **Logging in again:** no login, a refresh token GitHub refuses
  (`bad_refresh_token`), or one past its expiry each return
  `ErrLoginNeeded`, which says to run `login`.
- **A new pair that can't be saved fails loudly,** since the refresh token
  it replaced is spent.
- **A new login is saved under the same lock** (`Source.Replace`), by
  `login` and by the page, so a renewal of the old login under way can't
  write it back over the new one.

## What it can't protect

On a single-user Mac, anything running as the person can read the login
file, including code the agent's checks run (`--shared-user`). What limits
the damage:
- the token's own limits: the person's access, the App's permissions, the
  App's repositories, and 8 hours at a time;
- the refresh token is the part worth stealing, and using it anywhere else
  makes the next renewal here fail, which says to log in again.

Anyone can start a login with the public client ID, and whoever gets a
person to enter *their* code gets that person's login. So `login` says to
enter only a code you started yourself, there
([Security](/standards/security.md)).
