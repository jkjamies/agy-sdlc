---
type: Tooling
title: Machine setup
description: What the Mac running the framework needs, covering agy's permissions, CodeRabbit, git access, the GitHub App and the owner's login, notifications, and the directories.
tags: [setup, agy, coderabbit, github-app, macos]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-11T17:58:00Z }, { by: agent:cursor, at: 2026-11-12T22:03:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }]
---

# Machine setup

## agy

Sign in, then give headless runs exactly the permissions the worker relies
on, in `~/.gemini/antigravity-cli/settings.json`:

```json
{
  "permissions": {
    "allow": [
      "write_file(/Users/<you>/.agy-sdlc/work/)",
      "command(regex:^npm run okf$)"
    ],
    "deny": [
      "mcp(*)"
    ]
  }
}
```

- **`write_file`:** headless runs can't write files without it. `settings.json`
  keeps a single top-level `write_file` rule covering the work root only (so
  changing worker concurrency never requires rewriting `settings.json`), while
  git directories and outputs live in the state root, which the agent must not
  be able to write. At runtime, each worker slot (`slot-1` .. `slot-<N>`)
  passes session-scoped `--settings` (`SlotSettings`) that scope `write_file`
  to the active task checkout `<work>/slot-<slot>/<task-id>` without trailing
  slashes (so `agy`'s `exebox` Seatbelt sandbox mounts the checkout read-write
  even under `~/.agy-sdlc/work`) and keep host paths
  outside the checkout default-closed (allowing surgical `read_file(<dir>)` only
  for worker-staged `readOnlyDirs` validated outside `<state>` and sibling slots,
  plus `TreeCommandRules()` when sandboxed for standalone repo-relative
  read-only `ls`, `find`, and `grep` alongside `mkdir [-p]`, `mv [-f]`,
  and `rm -f|-rf|-fr` inside the checkout)
  while explicitly denying sibling slots' `read_file` and `write_file`,
  `read_file(<state>/plans)` and `write_file(<state>)`, and read-only
  triage/planning passes run outside the work root with `ReadOnlySettings()`
  denying `write_file(*)`, `command(*)` and `mcp(*)` ([agy](/modules/agy.md)).
- **The command rules:** they must match exactly the checks the repo configs
  mark `agent_may_run`, each character taken literally, as `init` writes
  them. A denied command can end the agent's turn with no output.
- **`mcp(*)` in `permissions.deny`:** global MCP servers in
  `~/.gemini/config/mcp_config.json` default to `ask` in `agy`, and in headless
  `-p` mode an `ask` MCP tool call immediately aborts the turn (`agy denied
  mcp`). Denying `mcp(*)` (`Deny > Ask > Allow`, checked by `doctor` and written
  by `agy-rules --write`) keeps headless triage, planning and worker runs from
  reaching user MCP credentials or aborting on unconfigured MCP tools.
- **No git rule, no shell, no catch-all, no MCP allow.** The agent doesn't need
  git, and a `git diff` rule isn't read-only. `doctor` fails a rule that lets
  agy run git, a shell, an MCP tool, or anything at all.
- **The sandbox:** checks that can't run inside agy's `--sandbox` stay off
  `agent_may_run`, and the worker runs them itself. When a sandboxed
  command fails, agy asks to re-run it outside the sandbox, headless mode
  denies that, and the turn ends.
- **Trusted workspaces:** keep `~/.agy-sdlc` out of `trustedWorkspaces`, so a
  target repo's own agy hooks never run.
- **Updates:** agy updates itself whenever it launches, even for
  `agy --version`. Expect the version to move between runs.
- **`agy mcp list`** prints MCP servers' header values, including API keys,
  in plain text. Never run it where its output is logged or shared.

## CodeRabbit

Sign in to the CLI. Local CLI reviews are risk-tiered and bounded to 0 or 1
fresh pass (`--deep --fresh --agent`, or `--fresh --agent` when
`coderabbit_deep_off` is set) on medium/high-risk, untriaged, or branch-only
`new` tasks (skipped on low-risk `new` PR tasks and `resolve` PR fix rounds),
counting against the account's quota (3 an hour on the Free plan) and bounded
across retries by `spend.max_reviews` (`60` by default). `coderabbit.Runner` sets `NODE_USE_SYSTEM_CA=1` by default so the CLI's
Bun/Node runtime trusts the system's root certificate store (such as macOS's
`System.keychain` behind an enterprise TLS proxy) without requiring an
exported PEM bundle, and the worker sets
`CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true` for its reviews.

**Its GitHub app, on the agent's pull requests.** Promotion is two-step so
drafts spend zero CodeRabbit PR usage ([resolve](/workflows/resolve.md)):

```mermaid
sequenceDiagram
    participant O as Orchestrator (Owner's Login)
    participant GH as GitHub PR
    participant CR as CodeRabbit GitHub App
    participant R as Repo Reviewers

    O->>GH: Open Draft PR (agent-authored)
    Note over GH: Phase 1 (Draft): wait for CI checks (1h grace) + Gate A sync<br/>Zero CodeRabbit PR comments while Draft
    O->>GH: Step 1: markPullRequestReadyForReview (checkpoint ReadyAt)
    O->>GH: Phase 2 (Ready): @coderabbitai review (+ once/PR @coderabbitai verify on medium/high)
    CR->>GH: Review / summary (30m grace + 2m settle)
    O->>GH: Step 2 (HandOffReview): RequestReview + ReadyNote
    GH->>R: Human review requested (+ macOS & Teams owner notification)
```

- **What it skips:** CodeRabbit's GitHub app skips pull requests opened by
  bots ("Bot user detected"), and by default drafts. The agent's pull
  requests are in the owner's name, and stay Draft only while CI checks and
  Gate A base sync settle—spending zero CodeRabbit PR comments on Draft. Once
  Step 1 marks the pull request Ready for Review, the agent posts
  `@coderabbitai review` on each unreviewed non-clean-merge head (unless
  `coderabbit_off` or positive Ready `auto_review` evidence already exists) and,
  when `coderabbit_verify` is enabled for `medium`/`high` risk tickets, posts
  `@coderabbitai verify` at most once per PR. Without a review in 30 minutes
  (`reviewGrace`, plus `2m` `reviewSettle`), Step 2 proceeds to request human
  reviewers and post `ReadyNote` with a note saying so.
- **On the Free plan:** it writes only a summary for private repositories,
  with no threads, and its summaries say it includes one review an hour. A
  push past that gets a rate-limit notice, and Step 2 hands off to reviewers
  after its 30-minute wait.
- **Permissions:** Step 1 (`MarkReady`) calls GraphQL
  `markPullRequestReadyForReview`, which GitHub refuses to a token without
  Contents write, even with Pull requests write ("Resource not accessible by
  integration"). The App has Contents write for pushes, so a login through
  it can. If marking ready keeps failing, the orchestrator hands the pull
  request off after 10 tries in a row, and the handoff says it may still be
  a draft.
- **What asking costs:** each Ready-phase request uses one of CodeRabbit's
  included reviews, which the owner's own pull requests draw on too. Keeping
  draft CI failures, held drafts, and Gate A syncs off CodeRabbit avoids
  wasting PR reviews.

## Git and toolchains

Newly synced repositories default to credential-free HTTPS URLs
(`https://<host>/<OWNER>/<REPO>.git`), requiring **no GitHub SSH keys or
`~/.ssh/config` aliases** across multiple GitHub handles: the orchestrator
fetches and deepens each repository's bare mirror under `<state>/copies/` over
HTTPS using the repo's bound GitHub account token, while `agy-worker` clones
and merges strictly offline from `file://` (in `--shared-user` mode) or a
claimed `git bundle` streamed from `POST /v1/mirror/<claim>` (in two-user
`--worker-socket` mode) without tokens or `SSH_AUTH_SOCK`
([gitx](/modules/gitx.md), [queue](/modules/queue.md)). Repositories explicitly
configured with an SSH `clone_url` (`git@...` or `ssh://...`)—including
existing pre-Step-2 entries left untouched by `repo sync`—and standalone
`agy-worker run` continue to clone over SSH via the SSH agent. A copy takes
about the space of one checkout's git directory, and grows a little with each
fetch. Deleting `copies/`, or one copy in it, is safe: the next run clones
afresh. Each target repo's toolchain must be installed, such as Go 1.27.4+ for
`agy-sdlc`.

## The GitHub App and the login

The App is the door the owner logs in through, and what limits the login.
It never acts as itself. Create it once, under the account's (or the
organization's) **Settings → Developer settings → GitHub Apps**:

- **Repository permissions:** Contents, Issues and Pull requests set to
  **Read and write**, and Actions, Checks and Commit statuses to **Read-only**,
  so a draft waits for its checks and fix rounds can read failed GitHub
  Actions job logs ([resolve](/workflows/resolve.md)). Everything else stays
  at no access, Workflows included. An App made before checks or Actions logs
  were read lacks them: add them, then approve them on each installation, as
  GitHub asks the account's owner to. Until then, drafts go ready without
  waiting for their checks or fix rounds see only check summaries, and
  `doctor` warns.
- **Logging in:** tick **Enable Device Flow**, so the owner can log in from
  a terminal, and leave **Expire user authorization tokens** ticked, so a
  login lasts 8 hours at a time and renews itself. No callback URL is
  needed.
- **Webhook:** off while the orchestrator polls, as it does locally. Where
  GitHub can reach it, set the URL to `https://<host>/webhooks/github` and a
  long random secret, and subscribe to Issues, Issue comment, Pull request,
  Pull request review, Pull request review comment and Pull request review
  thread (see Webhooks below).
- **Installation:** **Install App**, in the App's left sidebar, then only
  the repos the framework works on. A login reaches no others.
- **Client ID:** on the App's settings page, the General tab. It goes in the
  config, and is public by design.
- **No private key and no client secret.** Logging in and renewing take the
  client ID alone, so neither is made, and nothing secret ships with the
  tool.

`agy-orchestrator init --client-id <it> --owner <your login>` checks
every answer, then makes the folders private and writes this config and
the orchestrator's, keeping any already there; it also lists the rules
agy needs. Repositories are discovered from the App's installations and
their root toolchain files, with per-repo switches and overrides in
`~/.agy-sdlc/orchestrator.json` ([repoconfig](/modules/repoconfig.md)). It refuses a
work root that holds what the orchestrator trusts, as
`serve --shared-user` does. `app set` changes the config later, and
`edit app` anything in it ([Running it](/tooling/operations.md)). It goes
in `~/.agy-sdlc/github-app.json` ([app](/modules/app.md)):

```json
{
  "client_id": "Iv23li...",
  "owner": "<your login>",
  "review_bots": ["coderabbitai[bot]"]
}
```

Where the organization's push rules accept only commits whose author is one
of its people, add `"commit_author": "owner"`: the owner authors the
agent's commits, and the App's bot is credited as co-author.

**Or a personal access token (`auth_mode: "token"`).** Where creating or
installing a GitHub App isn't practical, use a fine-grained personal access
token with **Repository access** set to **All repositories**, or to **Only
select repositories** (GitHub allows at most 50) naming the target
repositories (Contents, Issues and Pull requests set
to **Read and write**, and **Actions** and **Commit statuses** to **Read-only**
so fix rounds can read failed GitHub Actions job logs; fine-grained
tokens offer no Checks permission, so GitHub Check Runs can go unread and a
draft can be marked ready before its CI finishes). Leave Workflows off, so the token can't
push changes to `.github/workflows` files (scripts those workflows invoke, such
as `package.json` scripts, remain editable unless listed in `protected_paths`):
`doctor` can't see a token's permissions. The
page's **Generate a token on GitHub** link opens GitHub's form with the
name, a 90-day expiry and these permissions filled in; GitHub can't fill in
the resource owner or the repositories, so pick those there:
`agy-orchestrator init --token --owner <your login>`, then
`agy-orchestrator login --token` (or toggle **Personal access token** on the
page's **GitHub** panel). In token mode, `client_id` is omitted and the owner
authors the agent's commits directly. The repositories the token reaches are
the ones discovered, as an App installation's are: with All repositories,
every one its resource owner (you, or the one organization it is made for)
holds. The first sync lists them all, page by page, which for a large
organization takes minutes, and caches the list in `token-repos.json` beside
the login; later syncs read the cache. Saving a new token drops it, and
`agy-orchestrator repo sync --refresh` lists the repositories again, to pick
up ones made or granted since. A sync adds each new repository turned off,
with the clone URL and base branch the listing gives, and asks GitHub nothing
more about it: its setup and checks are inferred from its root files and saved
when it is starred, enabled or configured, or the first time a ticket, a
schedule or a command needs it. The token is saved in the same login
file without a refresh token, so it lasts as long as GitHub lets it: when
it expires or is revoked, run `login --token` again with a new one.

In `app` mode, log in, as the owner, and check the machine:

```sh
agy-orchestrator login    # shows a code to enter at github.com/login/device
agy-orchestrator doctor   # every check, with how to fix what fails
```

- **The code:** enter only a code you started yourself. Whoever gets you to
  enter theirs gets your login.
- **The login** lands in `~/.agy-sdlc/secrets/github-user.json`, mode 600 in
  a mode 700 directory, and in `app` mode renews itself for 6 months. After
  that, or once GitHub refuses its refresh token, run `login` again.
- **`whoami`** says whose it is. **`logout`** forgets it here; revoking it
  is done on GitHub, under **Settings → Applications → Authorized GitHub
  Apps**.

**One App for everyone.** Each person who runs the tool logs in through the
same App, as themselves. Their agent's work shows in their own name, with
the App's badge, its bot as the commits' author and the `agent-authored`
label ([publish](/workflows/publish.md)).

**An App key from before logins** is used by nothing, and nothing looks for
it: the worker's guard doesn't refuse a user that can read one. Revoke it on
the App's page under **Private keys**, and delete it from the machine. A
`private_key` line left in the App config does nothing.

## The orchestrator

`~/.agy-sdlc/orchestrator.json` names the ticket sources and per-repo settings.
`init` writes it with none; `login`, `serve` startup and `repo sync`
automatically sync each repository the App or token reaches into `github` with
`"off": true` until enabled (inferring `setup` and `checks` immediately in `app`
mode, and lazily in `token` mode when a repository is starred, enabled,
configured or first needed), while `repo issues`, `repo set`, `repo infer`,
`repo coderabbit` and
`jira set` add or update settings, as the page does, and `edit orchestrator`
changes the rest ([Running it](/tooling/operations.md)):

```json
{
  "label": "AGY",
  "every": "2m",
  "max_attempts": 3,
  "max_concurrent": 3,
  "prune_days": 14,
  "github": [{ "repo": "agy-sdlc" }],
  "jira": {
    "base_url": "https://<company>.atlassian.net",
    "email": "<owner's email>",
    "token_file": "~/.agy-sdlc/secrets/jira-token",
    "projects": ["PROJ", "KW"]
  }
}
```

`github` lists repositories and their settings; `"off": true` in an
entry, or in `jira`, takes no new tickets from it, while those it took go
on, as `repo issues NAME off` and `jira off` write it. `jira` is optional; its
token is an API token of the owner's, in a file with mode 600, or it is
refused. Its `projects` list the Jira project keys to watch, with no
pre-mapping to specific repositories: each ticket can target one or more of the
machine's configured repositories with `repo:<name>` labels or matching Jira
components, or let a configured `Router` infer the target repository or
repositories from the ticket and checkouts (and wait with a comment on the
ticket when no `Router` is configured or routing is ambiguous)
([tickets](/modules/tickets.md)).

- **A token with scopes,** which Atlassian lets you limit and which suits an
  enterprise's rules better: create it at id.atlassian.com, under **Security
  → API tokens → Create API token with scopes**, for Jira, with
  `read:jira-work`, `write:jira-work` and `read:jira-user`
  ([tickets](/modules/tickets.md)). Jira takes such a token only through
  Atlassian's gateway, so give `jira set --cloud-id`, or the page's Jira
  form, the site's cloud ID, which goes in `jira` as `"cloud_id"`. The admin console's address shows it after `/s/`, and
  `https://<company>.atlassian.net/_edge/tenant_info` answers with it too.
  The page's Jira form takes it as well. The page and `doctor` ask that
  address, with no credential, to check the cloud ID is the site's own
  before the token goes anywhere, and only warn where it doesn't answer.
- **`"max_concurrent"`** sets both the orchestrator's asynchronous `ModelPool`
  concurrency (`Route`, `Triage`, `GrillPlan`/`Plan` on all `serve` / `start`
  runs) and, independently, how many coding worker tasks `serve --shared-user`
  runs in parallel across isolated slots (`3` by default, `1..8`, editable in
  Setup → **The config files** → `orchestrator.json` + **Restart**, and
  overridable with `--concurrency` on `serve` or `start` even without
  `--shared-user`; on a separate worker process, `agy-worker serve --concurrency`
  sets the worker's task pool size) ([worker](/modules/worker.md),
  [orchestrate](/workflows/orchestrate.md)).
- **`"picked_up": false`** stops the comment the orchestrator posts on a
  ticket when the agent starts its work ([orchestrate](/workflows/orchestrate.md)).
- **`"schedules"`** lists scheduled prompts (`id`, `repo`, `title`, `prompt`,
  `cadence` as `once`, `1h`, `3h`, `6h`, `12h`, `daily` or `weekly`, `day`, `at`,
  `pr`, and `off`), added and managed from the page's **Scheduled prompts**
  panel or with `agy-orchestrator schedule`
  ([orchestrate](/workflows/orchestrate.md)).
- **`"teams"`** configures optional Microsoft Teams Workflows channel threads
  (`webhook_file`, `off`), managed via `teams set|test|on|off` and the Setup
  page ([notify](/modules/notify.md)).
- **`"agent_model"`** sets `default`, `route`, `triage`, `plan`, `hydrator`,
  `verify`, and `rules`
  (managed via `model set` and Setup; [orchestrate](/workflows/orchestrate.md)).
- **`"hydrator"`** sets native attachment/MCP token `limits` (`max_file_mb`,
  `max_total_mb`, `max_files`, `max_tokens`) and opt-in `mcp` exact
  `server/tool` allowlists (managed via `hydrator set` / `hydrator mcp` and
  Setup; [hydrator](/modules/hydrator.md)).

### Notifications

The orchestrator shows a macOS notification when a ticket needs the owner
or a pull request goes ready ([orchestrate](/workflows/orchestrate.md)).
They are on by default on a Mac, and `"notify": false` in the config turns
them off.

```sh
brew install terminal-notifier
```

- **With terminal-notifier,** a click opens the pull request, or the ticket
  before there is one. The first notice asks macOS's permission. Allow it,
  then pick **Persistent** in **System Settings → Notifications →
  terminal-notifier** to keep notices on screen until dismissed.
- **Without it,** notices go through `osascript`, and macOS files them
  under Script Editor: a click opens Script Editor, not the pull request.
  The very first one can be lost while macOS registers Script Editor as a
  sender. If none appear, allow notifications for Script Editor there.
- Either way, each notice waits in Notification Center, under the date in
  the menu bar, until cleared.

Under `serve --shared-user`, headless `planner.Agy` (with shared-checkout
unified hydration) is wired automatically—superseding any `models` block.
Without `--shared-user`, add `models` to run triage and planning on ADK
models. The `approval` policy applies to **both** execution modes:

```json
{
  "models": { "provider": "ollama", "fast": "gemma4:12b", "strong": "gemma4:26b", "num_ctx": 16384 },
  "approval": { "skip": [] }
}
```

- **`ollama`:** the models must be pulled (`ollama pull gemma4:26b`) and the
  server running, by default at `http://127.0.0.1:11434`; another host must
  use https. Prompts are never truncated, so `num_ctx` must hold the longest
  ticket expected plus the instruction and the answer. Without it, Ollama's
  own default applies, as little as 4,096 tokens, and a long ticket fails
  triage instead.
- **`gemini`:** genai reads its environment ([models](/modules/models.md)).
- **Approval:** every planned change waits for the owner's `/approve` by
  default (`serve --shared-user` and `models` alike). Each `skip` entry, such
  as `"docs:low"`, lets that kind and risk go ahead unasked when there are no
  open questions, and trusts whoever can write the tickets to not dress other
  work up as it ([orchestrate](/workflows/orchestrate.md)).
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

## Starting it, and the page

On a Mac, `start` runs `serve` under launchd, as the owner's agent, so it
runs at login and again after a failure, and opens its page
([launchd](/modules/launchd.md)):

```sh
agy-orchestrator start --shared-user    # with serve's flags, which it passes on
agy-orchestrator page                   # open the page again, later
agy-orchestrator stop                   # stop it, and keep it from starting at login
```

- **Run `doctor` first:** `start` checks the config, but a job that fails at
  once fails again each minute. Its log, `~/.agy-sdlc/logs/orchestrator.log`,
  says why.
- **Its environment** is the terminal's `PATH`, so agy, CodeRabbit and the
  repos' tools are found as there, Gemini/Vertex settings
  (`GOOGLE_CLOUD_PROJECT`, `GOOGLE_CLOUD_LOCATION`,
  `GOOGLE_GENAI_USE_VERTEXAI`, `GOOGLE_APPLICATION_CREDENTIALS`), TLS root
  certificate settings (`NODE_USE_SYSTEM_CA`, `NODE_EXTRA_CA_CERTS`,
  `SSL_CERT_FILE`, `SSL_CERT_DIR`, `REQUESTS_CA_BUNDLE` and `CURL_CA_BUNDLE`,
  resolving relative CA paths to absolute paths),
  `NO_PROXY`/`no_proxy`, and `HTTPS_PROXY`/`HTTP_PROXY` (withholding any proxy
  URL containing `@` or failing URL parse).
  A Gemini API key isn't passed on; use `GOOGLE_APPLICATION_CREDENTIALS`,
  or Ollama. The SSH agent is launchd's own, which a Mac's terminals use
  too unless told otherwise; one a shell profile starts isn't passed on.
- **Login Items:** macOS lists the job under **System Settings → General →
  Login Items → Allow in the Background**, where it must stay allowed; on a
  managed Mac, the MDM may decide.
- **The page** is on `127.0.0.1:8249` (`--page` to change it), and opens with
  the link `page` hands the browser ([page](/modules/page.md)). Keep the link
  to yourself: it is what opens the page, until `serve` next starts, which
  makes a new one.
- **Elsewhere,** run `agy-orchestrator serve --page 127.0.0.1:8249` under
  what keeps services running there, and `page --print` gives the link.
- **Setup on the page:** once `init` has written the first configs and
  `start` runs, the page's **Setup** logs in to GitHub, sets up Jira after
  testing its token, chooses which repos' issues are tickets, lists the
  repositories the App is installed on with a first config for each one
  without, sends a test notification, and runs every `doctor` check. What
  it saves holds from the next pass; under launchd, its **Restart** makes a
  setting changed by hand take effect. Its **Stop** stops the orchestrator,
  as `stop` does, so the terminal is needed only to start it.

## Users and directories

**One user, one program.** Everything runs as the owner, in one process:

```sh
agy-orchestrator serve --shared-user    # or start --shared-user, under launchd
```

- **`--shared-user`** runs the tasks in the orchestrator, accepting that the
  checks could read the owner's GitHub login
  ([Security](/standards/security.md)). It says so at every start.
- **The directories:** the orchestrator's own state in
  `~/.agy-sdlc/orchestrator` (`--state`); the tasks' git directories and
  results in `~/.agy-sdlc/state` (`--outputs`), with a copy of each repo in
  `copies/` there, kept between runs and safe to delete; their checkouts in
  `~/.agy-sdlc/work` (`--work`), the one place agy's `write_file`
  permission covers; and the queue in `~/.agy-sdlc/queue`. The state and
  the outputs must be separate. The work root must hold none of the
  others, and must hold neither the configs in `~/.agy-sdlc` nor the login.
- **agy and CodeRabbit** are signed in as the owner.
- **Stopping it**, with `stop`, the page's **Stop** or Ctrl-C, stops the
  task it is running, which starts over once it is back. Closing its
  terminal stops it too, unless it runs under nohup or launchd. The
  `approve`, `retry`, `model pick` and `cancel` commands don't need it
  stopped: while it runs, each goes to it as a request.
- **A worker of its own** still works on one user:
  `agy-worker serve --shared-user` beside a plain `agy-orchestrator serve`.
  It takes the lock `serve --shared-user` takes, so the two can't both run
  tasks.
- **Directories and files:** mode 700 and 600, so only their owner can use
  them.

**Sandboxing the checks, on one user.** A repo config's `"sandbox_checks":
true` runs its setup and checks in macOS's Seatbelt sandbox, where they
can't themselves read or write the owner's login, the framework's secrets
folder, `~/.ssh`, gh's config, agy's settings in `~/.gemini` or the
keychains ([seatbelt](/modules/seatbelt.md)). It stops code that reads the
keys where they lie, not a check bent on leaving a program for something
outside the sandbox to run; only a second user stops that. It is off by
default. To turn it on for a repo:
1. Run the gate on the Mac, `go test ./...`. Its macOS-only test runs
   `sandbox-exec` with the profile, and fails if Seatbelt doesn't deny what
   the profile names.
2. Set `"sandbox_checks": true` in the repo's config, and run one task of
   the repo by hand, `agy-worker run --task FILE --shared-user`.
3. If setup or a check fails where it passed before, its log, under
   `<state>/<task>/out/logs/`, says what was denied. A build that needs one
   of these, such as SSH for a dependency or the keychain to sign code,
   can't be sandboxed so, and the repo leaves the setting off.

**Two users, the stricter setup.** The worker runs as `agent-runner`,
which can't read the owner's login, and touches no file of the owner's: it
reaches the queue through a socket the orchestrator serves
([queue](/modules/queue.md)). The user and the group are system changes
the owner makes:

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
  configs. The owner's GitHub login is safe either way: its file is mode
  600.
- **`agy-sdlc`** is a group just for the two users. The socket refuses a
  group every user is in, such as `staff`.

Group membership takes effect at the next sign-in. Then, as `agent-runner`,
sign in to `agy` and CodeRabbit, and install the toolchain the checks need,
such as Node 22. Each task sent over the socket carries its own resolved
`repo_config` ([task](/modules/task.md)), so the worker needs no repo config
files on disk.

Start the two sides:

```sh
# as the owner: the queue and the outputs stay the owner's, mode 700
agy-orchestrator serve --worker-socket /Users/Shared/agy-sdlc/worker.sock --group agy-sdlc --outputs ~/.agy-sdlc/worker-outputs
# as agent-runner, without --shared-user
agy-worker serve --connect /Users/Shared/agy-sdlc/worker.sock --owner-login /Users/<owner>/.agy-sdlc/secrets/github-user.json
```

- **The socket's directory** is made by the orchestrator in `/Users/Shared`,
  which lets anyone make a directory and keeps it theirs. It is owned by
  the owner, mode 750 in the group, so the socket can't be replaced.
- **`--outputs`** and the queue must be the owner's alone, mode 700: the
  orchestrator keeps the files each report brings in `--outputs`, and
  publishing reads them.
- **`--owner-login`** on the worker names the owner's GitHub login.
  `agent-runner` must not be able to read it, or the worker refuses to
  start. It is required with `--connect`, since `agent-runner` can't read
  the owner's App config to learn where the login is.
- **What `agent-runner` can still change:** its own home, so code a check
  runs can alter its tools and settings for later tasks. Install
  `agy-worker` and agy's permission settings where it can
  read but not write them ([CLI](/modules/cli.md)).
- **What `agent-runner` holds:** its own sign-ins, to agy and CodeRabbit,
  and any MCP keys it is given. Code a check runs can reach those, so give
  it accounts and keys that are worth little on their own.
