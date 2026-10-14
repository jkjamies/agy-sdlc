---
type: Tooling
title: Machine setup
description: What the Mac running the framework needs, covering agy's permissions, CodeRabbit, git access, the GitHub App and its key, and the directories.
tags: [setup, agy, coderabbit, github-app, macos]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T14:25:00Z }
---

# Machine setup

## agy

Sign in, then give headless runs exactly the permissions the worker relies
on, in `~/.gemini/antigravity-cli/settings.json`:

```json
{ "permissions": { "allow": [
  "write_file(/Users/<you>/.agy-sdlc/work/)",
  "command(regex:^npm run okf$)"
] } }
```

- **`write_file`:** headless runs can't write files without it. It must cover
  the work root only: git directories and outputs live in the state root,
  which the agent must not be able to write.
- **The command rules:** they must match exactly the checks the repo configs
  mark `agent_may_run`. A denied command can end the agent's turn with no
  output.
- **No git rule.** The agent doesn't need git, and a `git diff` rule isn't
  read-only.
- **The sandbox:** checks that can't run inside agy's `--sandbox` stay off
  `agent_may_run`, and the worker runs them itself. KodalityWasm's Vite-based
  `check` and `build` need to write `node_modules/.vite`. When a sandboxed
  command fails, agy asks to re-run it outside the sandbox, headless mode
  denies that, and the turn ends.
- **Trusted workspaces:** keep `~/.agy-sdlc` out of `trustedWorkspaces`, so a
  target repo's own agy hooks never run.
- **Updates:** agy updates itself whenever it launches, even for
  `agy --version`. Expect the version to move between runs.
- **`agy mcp list`** prints MCP servers' header values, including API keys,
  in plain text. Never run it where its output is logged or shared.

## CodeRabbit

Sign in to the CLI. Each review counts against the account's hourly quota, 3
an hour on the Free plan, and a task can use up to `max_fix_rounds + 1` of
them. The worker sets `CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true` for its
reviews.

**Its GitHub app, on the agent's pull requests.** They open as drafts and go
ready once CodeRabbit has had its say ([resolve](/workflows/resolve.md)).
- **What it skips:** CodeRabbit's GitHub app skips pull requests opened by
  bots ("Bot user detected"), and by default drafts. No setting in its
  configuration schema changes the first, so for each head of a draft the
  App asks for the review itself, with `@coderabbitai review`. A request
  overrides both skips, though whether it takes one from a bot is untested.
  Without a review in 30 minutes, the draft goes ready on the CLI review
  alone, with a note saying so.
- **On the Free plan:** it writes only a summary for private repositories,
  with no threads, and its summaries say it includes one review an hour. A
  push past that gets a rate-limit notice, and the draft goes ready after
  its wait.
- **Permissions:** marking a draft ready goes through GraphQL's
  `markPullRequestReadyForReview`, which GitHub refuses to an App token
  without Contents write, even with Pull requests write ("Resource not
  accessible by integration"). So a token with Contents write, which the
  App already has for its pushes, is minted for that step alone. No live
  promotion has run yet: if one fails, the orchestrator hands the pull
  request off after 10 tries in a row, and the handoff says it may still be
  a draft.
- **What asking costs:** each request for a review uses one of CodeRabbit's
  included reviews, which the owner's own pull requests draw on too. On the
  Free plan, a private repository's review is a summary without threads, so
  asking can delay a draft but never start a fix round.

## Git and toolchains

The worker clones target repos over SSH, using the SSH agent for the clone
alone. Each target repo's toolchain must be installed, such as Node 22 for
KodalityWasm.

## The GitHub App

Create it once, under the account's (or the organization's) **Settings →
Developer settings → GitHub Apps**:

- **Repository permissions:** Contents, Issues and Pull requests set to
  **Read and write**. Everything else stays at no access, Workflows included.
- **Webhook:** off while the orchestrator polls, as it does locally. Where
  GitHub can reach it, set the URL to `https://<host>/webhooks/github` and a
  long random secret, and subscribe to Issues, Issue comment, Pull request,
  Pull request review, Pull request review comment and Pull request review
  thread (see Webhooks below).
- **Installation:** **Install App**, in the App's left sidebar, then only
  the repos the framework works on.
- **Client ID:** on the App's settings page, the General tab. It goes in the
  config.
- **Private key:** on the App's **Credentials** tab, in the left sidebar,
  not on General. Under **Key pairs**, **New key** downloads a `.pem`.

Then save the key and the config. The config isn't secret; the key is.

```sh
mkdir -p ~/.agy-sdlc/secrets && chmod 700 ~/.agy-sdlc/secrets
mv ~/Downloads/<app>.*.private-key.pem ~/.agy-sdlc/secrets/github-app.pem
chmod 600 ~/.agy-sdlc/secrets/github-app.pem
```

The config goes in `~/.agy-sdlc/github-app.json` ([CLI](/modules/cli.md)).

## The orchestrator

`~/.agy-sdlc/orchestrator.json` names the ticket sources:

```json
{
  "label": "AGY",
  "every": "2m",
  "max_attempts": 3,
  "github": [{ "repo": "kodalitywasm" }],
  "jira": {
    "base_url": "https://<company>.atlassian.net",
    "email": "<owner's email>",
    "token_file": "~/.agy-sdlc/secrets/jira-token",
    "projects": { "KW": "kodalitywasm" }
  }
}
```

`github` lists repo configs whose issues are tickets. `jira` is optional; its
token is an API token of the owner's, in a file with mode 600, or it is
refused.

Triage and planning on models, and the approval policy, are optional too:

```json
{
  "models": { "provider": "ollama", "fast": "gemma4:12b", "strong": "gemma4:26b", "num_ctx": 16384 },
  "approval": { "required": true, "skip": [] }
}
```

- **`ollama`:** the models must be pulled (`ollama pull gemma4:26b`) and the
  server running, by default at `http://127.0.0.1:11434`; another host must
  use https. Prompts are never truncated, so `num_ctx` must hold the longest
  ticket expected plus the instruction and the answer. Without it, Ollama's
  own default applies, as little as 4,096 tokens, and a long ticket fails
  triage instead.
- **`gemini`:** genai reads its environment ([models](/modules/models.md)).
- **Approval:** with models, every planned change waits for the owner's
  `/approve`. Each `skip` entry, such as `"docs:low"`, lets that kind and
  risk go ahead unasked, and trusts whoever can write the tickets to not
  dress other work up as it ([orchestrate](/workflows/orchestrate.md)).
- **Unknown keys are errors,** so a misspelt setting can't quietly leave its
  default in place.

### Webhooks

Where GitHub and Jira can reach the orchestrator, such as on Cloud Run, a
signed event starts a pass sooner ([intake](/modules/intake.md)). Polling
goes on regardless.

```json
{
  "webhooks": {
    "listen": ":8080",
    "github_secret_file": "~/.agy-sdlc/secrets/github-webhook",
    "jira_secret_file": "~/.agy-sdlc/secrets/jira-webhook"
  }
}
```

- **Secrets:** each file holds one webhook's secret, at least 32
  characters, such as `openssl rand -hex 32` makes, with mode 600, or it is
  refused. A source without a secret file takes no events.
- **Listen:** `:8080` on Cloud Run. On a machine of your own, listen on
  `127.0.0.1:8080` behind the TLS front end, so the plain HTTP port isn't
  reachable from the network.
- **GitHub:** the App's own webhook, set as above, with the same secret.
- **Jira:** an admin webhook (**System → WebHooks**) with the URL
  `https://<host>/webhooks/jira`, the same secret, a JQL filter such as
  `labels = AGY`, and the issue and comment events.
- **Exposure:** listen only where a TLS front end, such as Cloud Run's or a
  reverse proxy's, terminates https. The endpoint itself speaks plain HTTP.

## Users and directories

**One user, the pilot today.** Everything runs as the owner:
- **The worker:** `run` and `agy-worker serve` pass `--shared-user`, accepting
  that the checks could read the App key ([Security](/standards/security.md)).
- **The orchestrator:** it keeps its own state in `~/.agy-sdlc/orchestrator`
  (`--state`) and reads the worker's results from `~/.agy-sdlc/state`
  (`--outputs`). The two must be separate.
- **The queue:** at `~/.agy-sdlc/queue`, used by both.
- **Directories and files:** mode 700 and 600, so only their owner can use
  them.

**Two users, the target.** The worker runs as `agent-runner`, which can't
read the App key, and touches no file of the owner's: it reaches the queue
through a socket the orchestrator serves ([queue](/modules/queue.md)). The
code is ready. The user and the group are system changes the owner makes:

```sh
sudo sysadminctl -addUser agent-runner -fullName "Agent Runner" -password -
sudo dseditgroup -o create agy-sdlc
sudo dseditgroup -o edit -a "$USER" -t user agy-sdlc
sudo dseditgroup -o edit -a agent-runner -t user agy-sdlc
chmod 700 ~
```

- **`chmod 700 ~`** closes the owner's home to other users. macOS makes
  homes readable by group `staff`, which every user, `agent-runner` too, is
  in. Left as it is, code a check runs could read whatever in the owner's
  home is readable by the group: repos, shell profiles, git and tool
  configs. The App key is safe either way, in `~/.agy-sdlc`, mode 700.
- **`agy-sdlc`** is a group just for the two users. The socket refuses a
  group every user is in, such as `staff`.

Group membership takes effect at the next sign-in. Then, as `agent-runner`,
sign in to `agy` and CodeRabbit, and install the toolchain the checks need,
such as Node 22. Start the two sides:

```sh
# as the owner: the queue and the outputs stay the owner's, mode 700
agy-orchestrator serve --worker-socket /Users/Shared/agy-sdlc/worker.sock --group agy-sdlc --outputs ~/.agy-sdlc/worker-outputs
# as agent-runner, without --shared-user
agy-worker serve --connect /Users/Shared/agy-sdlc/worker.sock --owner-key /Users/<owner>/.agy-sdlc/secrets/github-app.pem
```

- **The socket's directory** is made by the orchestrator in `/Users/Shared`,
  which lets anyone make a directory and keeps it theirs. It is owned by
  the owner, mode 750 in the group, so the socket can't be replaced.
- **`--outputs`** and the queue must be the owner's alone, mode 700: the
  orchestrator keeps the files each report brings in `--outputs`, and
  publishing reads them.
- **`--owner-key`** on the worker names the owner's App key. `agent-runner`
  must not be able to read it, or the worker refuses to start. It is
  required with `--connect`, since `agent-runner` can't read the owner's App
  config to learn where the key is.
- **What `agent-runner` can still change:** its own home, so code a check
  runs can alter its tools and settings for later tasks. Install
  `agy-worker`, `config/repos` and agy's permission settings where it can
  read but not write them.
- **What `agent-runner` holds:** its own sign-ins, to agy and CodeRabbit,
  and any MCP keys it is given. Code a check runs can reach those, so give
  it accounts and keys that are worth little on their own.
