---
type: Tooling
title: Machine setup
description: What the Mac running the framework needs, covering agy's permissions, CodeRabbit, git access, the GitHub App and its key, and the directories.
tags: [setup, agy, coderabbit, github-app, macos]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T01:50:08Z }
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

## Git and toolchains

The worker clones target repos over SSH, using the SSH agent for the clone
alone. Each target repo's toolchain must be installed, such as Node 22 for
KodalityWasm.

## The GitHub App

Create it once, under the account's (or the organization's) **Settings →
Developer settings → GitHub Apps**:

- **Repository permissions:** Contents, Issues and Pull requests set to
  **Read and write**. Everything else stays at no access, Workflows included.
- **Webhook:** off until the orchestrator needs events.
- **Installation:** only on the repos the framework works on.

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
```

Group membership takes effect at the next sign-in. Then, as `agent-runner`,
sign in to `agy` and CodeRabbit, and install the toolchain the checks need,
such as Node 22. Start the two sides:

```sh
# as the owner: the queue and the outputs stay the owner's, mode 700
agy-orchestrator serve --worker-socket /Users/Shared/agy-sdlc/worker.sock --group agy-sdlc --outputs ~/.agy-sdlc/worker-outputs
# as agent-runner, without --shared-user
agy-worker serve --connect /Users/Shared/agy-sdlc/worker.sock --app /Users/<owner>/.agy-sdlc/github-app.json
```

- **The socket's directory** is made by the orchestrator, owned by the owner
  and closed to writes by anyone else, so the socket can't be replaced.
  `/Users/Shared` lets anyone make a directory, and keeps it theirs.
- **`--outputs`** must be the owner's alone, mode 700: the orchestrator
  keeps the files each report brings there, and publishing reads them.
- **`--app`** on the worker, pointed at the owner's App config, makes the key
  guard check the real key: `agent-runner` must not be able to read it, or
  the worker refuses to start.
- **What `agent-runner` can still change:** its own home, so code a check
  runs can alter its tools and settings for later tasks. Install
  `agy-worker`, `config/repos` and agy's permission settings where it can
  read but not write them.
