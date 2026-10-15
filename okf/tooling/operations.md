---
type: Tooling
title: Running it
description: The day-to-day runbook for the framework on the owner's Mac, covering first-time setup, what a company Mac changes, the two ways to run the orchestrator, what waits on the owner and how to answer it, where its files live, what to do when something is wrong, upgrades, and what to turn on later.
tags: [operations, runbook, setup, launchd, troubleshooting]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T22:03:00Z }
---

# Running it

This is the runbook: what to type, in what order, and what to do when
something needs you. It links to the concepts that explain each part, and
repeats only what you need at the keyboard. Everything here runs as you, on
one Mac, the setup the framework is piloted on
([Machine setup](/tooling/machine-setup.md)).

Run every command from the agy-sdlc checkout. The repo configs are found at
`config/repos` relative to where you are, unless `--config` names them.
`start` records the absolute paths it was given, so the job it installs
finds them from anywhere.

## Before the first run

[Machine setup](/tooling/machine-setup.md) covers what the Mac needs once:
- **agy,** installed and signed in, with the permissions `init` prints;
- **the CodeRabbit CLI,** installed and signed in;
- **git access** to each target repo, over SSH, and each repo's toolchain,
  such as Node 22 for KodalityWasm;
- **the GitHub App,** installed on the target repos, with **Enable Device
  Flow** ticked;
- **terminal-notifier,** optional, `brew install terminal-notifier`, so a
  click on a notification opens its pull request.

## First-time setup

```sh
go build -o bin/ ./cmd/...

./bin/agy-orchestrator init --client-id CLIENT_ID --owner YOUR_LOGIN --repo kodalitywasm
./bin/agy-orchestrator login
./bin/agy-orchestrator doctor
./bin/agy-orchestrator start --shared-user
```

Replace `CLIENT_ID` with the App's client ID and `YOUR_LOGIN` with your
GitHub login before you run `init`.

1. **Build** both binaries into `bin/`.
2. **`init`** makes the folders under `~/.agy-sdlc`, mode 700, and writes the
   first App config and orchestrator config, keeping any already there.
   `--repo`, once per repo, names the repo configs whose GitHub issues are
   tickets. It checks every answer before it writes anything, and refuses a
   work root from which agy could reach what the orchestrator trusts. It ends
   by printing the rules agy needs in `permissions.allow` of
   `~/.gemini/antigravity-cli/settings.json`: put exactly those there.
3. **`login`** shows a code to enter at `github.com/login/device`, and saves
   your login, which renews itself ([githubauth](/modules/githubauth.md)).
   Enter only a code you started yourself.
4. **Jira,** if your tickets are there, can wait for the page in step 6,
   whose Jira form tests the token with Jira, then saves it to
   `~/.agy-sdlc/secrets/jira-token`, mode 600, and the settings to the
   orchestrator config. To set it up now instead, by hand, write the `jira`
   block in [Machine setup](/tooling/machine-setup.md). A token with scopes
   needs the site's cloud ID.
5. **`doctor`** checks everything `serve --shared-user` needs, says how to
   fix each failure, and exits 1 while any remain
   ([doctor](/modules/doctor.md)). Fix them all before `start`: a job that
   fails at once fails again every minute.
6. **`start --shared-user`** runs the orchestrator under launchd and opens
   its page. The page's **Setup** finishes the rest: Jira, which repos'
   issues are tickets, a starter config to save for a repository the App is
   installed on that has none, a test notification, and every `doctor`
   check ([page](/modules/page.md)).

**Send the test notification once.** macOS asks permission for the first
notification it sees, and the first real one can be lost while it does.

## On a company Mac

The same steps, with what a company machine changes, in order:

1. **What the Mac allows:** Homebrew installs, and a background item for
   the launchd job. Both are usually allowed; where a managed Mac's MDM
   limits either, ask IT.
2. **The tools:** Go 1.27 or later, as `go.mod` asks, git, and, if you
   want clickable notifications, terminal-notifier.
3. **Company sign-ins:** agy with the company's account, through Gemini
   Enterprise where the company has it, and the CodeRabbit CLI with the
   company's seat.
4. **The organization's GitHub App,** made by an organization owner under
   the organization's **Settings → Developer settings → GitHub Apps**, as
   [Machine setup](/tooling/machine-setup.md) describes, and installed on
   the work repos alone. Its client ID goes to `init`.
   - Where the organization's push rules accept only commits its people
     author, add `"commit_author": "owner"` to the App config.
   - Where GitHub isn't at `github.com`, set `web` and `api` in the App
     config ([app](/modules/app.md)).
5. **The work repos' configs, kept out of this checkout.** `config/repos/`
   is in agy-sdlc's own repository, so a config there could be committed
   and pushed with the company's repo names and commands in it.
   - Keep them in a folder of their own, such as `~/.agy-sdlc/repos`, and
     give `--config ~/.agy-sdlc/repos` to `init`, `doctor` and `start`.
     `start` records it for the job.
   - Begin each from the starter config the page's **Setup** shows for a
     repository with none, or from a copy of
     `config/repos/kodalitywasm.json`. Then make its setup and checks what
     the repo's CI runs.
6. **Jira Cloud:** an API token with scopes, and the site's cloud ID, as
   [Machine setup](/tooling/machine-setup.md) says. The page's Jira form
   tests both before it saves anything.
   - **A project that spans repos,** such as Android, iOS and a backend,
     names them all: `MOB=android-app,ios-app,backend` on the page, with
     `MOB/Android=android-app` lines for the components your team uses.
     Each ticket then names its repo, with a `repo:ios-app` label or one of
     those components. One that names none waits, with a note saying how,
     and starts on the next pass once it names one.
   - **A change across repos** is one ticket per repo, such as a sub-task
     each, so each becomes its own pull request.
7. **A proxy,** where the network needs one: set `HTTPS_PROXY` and
   `NO_PROXY` in the terminal you run `start` from, and the job gets them,
   unless the address holds a user name or password.
8. **A first run you can watch:** `serve --shared-user` in a terminal, with
   the same `--config`, on one ticket of one repo. Once that pull request
   looks right, stop it with Ctrl-C and `start --shared-user` for every
   day.
9. **If you commit to agy-sdlc there,** set this checkout's own git
   identity first, with `git config user.name` and `git config user.email`
   in it, so the machine's company identity doesn't go into its history.
10. **A teammate's review,** which needs a second person, so it is tested
    at work rather than alone:
    - add one teammate to the repo config's `reviewers`, and check that
      they are asked once a draft goes ready;
    - have them leave a review comment, and check that nothing starts;
    - react 👍 to it, and check that the next pass plans a fix round and
      answers in their thread ([resolve](/workflows/resolve.md)).

## Two ways to run it

The same program either way: `start` runs `serve --page` under launchd, with
the `serve` flags you give it.

| | `agy-orchestrator serve` | `agy-orchestrator start` |
|---|---|---|
| Runs | in your terminal | in the background, under launchd, as `agy-sdlc.orchestrator` |
| Stops | on Ctrl-C, or when the terminal closes, unless under `nohup` | on `agy-orchestrator stop` |
| After a login | nothing; start it again | starts again |
| After a crash | nothing | launchd starts it again, at most once a minute |
| Its output | the terminal | `~/.agy-sdlc/logs/orchestrator.log` |
| The page | with `--page 127.0.0.1:8249` | always, on `127.0.0.1:8249` unless `--page` says otherwise |
| Good for | trying things, and watching a run | every day |

- **`--shared-user`** has the orchestrator run the tasks itself: agy, the
  repo's checks and the CodeRabbit CLI, in its own process
  ([worker](/modules/worker.md)). The checks then run as the user who holds
  your GitHub login, which the flag accepts, and `serve` warns at every
  start ([Security](/standards/security.md)). Without it, the orchestrator
  runs no agent code, and a worker must take the tasks.
- **A worker of its own,** `agy-worker serve`, takes the tasks instead: as a
  second macOS user beside `serve --worker-socket`, or on one user as
  `agy-worker serve --shared-user` beside a plain `serve`. Both take the
  same worker lock, so two never take tasks from one queue.
- **Stopping either** stops the task running then. Its programs are
  stopped, and the task goes back to the queue to start over. A run stopped
  this way reports nothing, so what it spent doesn't count toward its
  ticket's cap.
- **Only while you're logged in and the Mac is awake.** The job is yours, so
  logging out stops it and the next login starts it. A sleeping Mac runs
  nothing, and carries on when it wakes.
- **Allowed in the background:** macOS lists the job under **System Settings
  → General → Login Items → Allow in the Background**, where it must stay
  allowed. On a managed Mac, the MDM may decide.

## Every day

**The page.** `agy-orchestrator page` opens it in your browser, while the
orchestrator runs ([page](/modules/page.md)). It shows what needs you, what
is working and queued, the open pull requests, what is done, and each
record's history, and refreshes every 30 seconds. Its link carries a key
made afresh each time the orchestrator starts, so an old tab needs `page`
again after a restart. `page --print` prints the link instead; keep it to
yourself, since it opens the page.

**Notifications** tell you when a ticket needs you, when a plan waits for
your approval, and when a pull request is ready for review. With
terminal-notifier, a click opens the pull request or the ticket
([notify](/modules/notify.md)).

**What waits on you:**

| You see | What it means | What to do |
|---|---|---|
| "waits for your approval" | a plan waits in `approval`, quoted in a request on the ticket. Approval is on by default with `models` ([orchestrate](/workflows/orchestrate.md)) | approve: a new comment on the ticket saying `/approve` and nothing else, or **Approve** on the page. To change the plan, edit the ticket: it is planned and asked again |
| "needs you", before a pull request | the record is `waiting`, with a note on the ticket saying why: runs failed 3 times, a budget ran out, or triage or planning kept failing | fix the cause, then **Retry** on the page, which starts it over |
| a declined ticket: a note on the ticket, and the record under Done on the page, with no notification | triage judged it not workable, and said why | edit the ticket and **Retry**, or leave it |
| "needs you", on a pull request | handed off: labeled `needs-human`, assigned to you, with a comment that says why and lists the threads left to you ([resolve](/workflows/resolve.md)) | review it on GitHub. A new review of yours starts the fix rounds again and takes the label off. Or finish it yourself |
| "is ready for review" | CodeRabbit has had its say on the draft, which went ready, and the repo's reviewers were asked | review and merge it yourself: the agent never merges |

**Holding the work.** `agy-orchestrator pause` stops every pass and every
task from starting, until `agy-orchestrator resume`, across restarts. A pass
or a task running when you pause finishes. The page has both buttons.

**At the command line:**
- `agy-orchestrator list` prints every record: its ID, state, pull request,
  when it last changed, and why.
- `agy-orchestrator whoami` says whose the GitHub login is, renewing it first
  if it is due, and when the token renews and the login ends.
- `agy-orchestrator approve --id KW-12` and `retry --id KW-12` do what the
  page's buttons do, but only with the orchestrator stopped, since they
  change a record a pass may be changing. The page's buttons apply between
  passes instead.
- `agy-orchestrator tick` runs one pass and exits, with the orchestrator
  stopped. It is for trying things.

## Where things live

| Path | What | Safe to delete |
|---|---|---|
| `~/.agy-sdlc/github-app.json` | the App config: client ID, owner, review bots ([app](/modules/app.md)) | no |
| `~/.agy-sdlc/orchestrator.json` | the orchestrator config: ticket sources, interval, models, approval | no |
| `~/.agy-sdlc/secrets/` | your GitHub login, `github-user.json`, the Jira token, and any webhook secrets, each mode 600 | no; `logout` forgets the login |
| `~/.agy-sdlc/orchestrator/` | the orchestrator's own state: the task table in `table/`, publish records, each pull request's resolver state, locks, and the page's link while it runs | no |
| `~/.agy-sdlc/queue/` | the tasks waiting, claimed and done, and `paused` while the work is paused ([queue](/modules/queue.md)) | no |
| `~/.agy-sdlc/state/` | the worker's state: each run's outputs in `<task>/out/`, its result, patch and logs; agy's report schemas; locks | no; publishing reads the outputs |
| `~/.agy-sdlc/state/copies/` | a copy of each repo kept between runs, so a run fetches only what changed ([gitx](/modules/gitx.md)) | yes, while no task runs: the next run clones afresh |
| `~/.agy-sdlc/work/` | each run's checkout, the one place agy may write, removed once its result is written | leftovers, yes, while no task runs |
| `~/.agy-sdlc/logs/orchestrator.log` | the launchd job's output | it grows until trimmed |
| `~/Library/LaunchAgents/agy-sdlc.orchestrator.plist` | the job `start` writes, mode 600 ([launchd](/modules/launchd.md)) | `stop` removes it |
| `~/.gemini/antigravity-cli/settings.json` | agy's own settings, where its permissions are | no |

A task's checkout is kept only with `--keep-checkout`, for debugging.

## When something is wrong

- **Run `doctor` first.** It checks the programs, the folders, the configs,
  the login with GitHub, each repo's remote and tools, agy's permissions,
  and Jira, the models and the webhooks where configured, each with how to
  fix it. The page's **Setup** runs the same checks.
- **Under launchd, read the log,** `~/.agy-sdlc/logs/orchestrator.log`.
  Each line is timestamped, and a task's lines say `worker:`.
- **The job fails once a minute:** a config that doesn't load stops `serve`
  at once, and launchd tries again each minute. `start` checks the flags and
  the orchestrator config before it installs the job, but an edit made
  later isn't checked until the job starts again. Fix it, then `start`
  again.
- **`start` says the orchestrator is running, though not under launchd:** a
  `serve` in a terminal holds its lock. Stop that one first.
- **A command says to run `login`:** GitHub refused the refresh token. It
  lasts 6 months, and using it anywhere else spends it here. Run `login`
  again. `doctor` warns when the login ends within 14 days.
- **A review waits for CodeRabbit:** the CLI allows 3 reviews an hour on the
  Free plan. A run waits out a refusal for its rate limit, up to 3 times and
  within the run's time, and a refusal spends none of its reviews
  ([run](/workflows/run.md)).
- **A task keeps starting over:** a task claimed 3 times without a report is
  failed by the queue itself, so a run that keeps dying stops there, and its
  record goes on as a failure would.
- **A record is stuck in `waiting`:** nothing runs until you act on it, as
  the table above says. `list` shows its reason.
- **The page doesn't open:** `page` refuses while the orchestrator isn't
  running, and says so. Run `start`, or `serve` with `--page`.
- **Nothing happens on a ticket:** it must be assigned to you and labeled
  `AGY`, the config's `label`, and its repo must be one of the ticket
  sources, on GitHub or as a Jira project's work. Passes run every 2 minutes
  by default, the config's `every`, 30 seconds at the least.

## Upgrading

```sh
git pull
go build -o bin/ ./cmd/...
./bin/agy-orchestrator doctor
./bin/agy-orchestrator start --shared-user    # with the flags you started it with
```

`start` stops the job running now, waits for it to let go of its lock, and
installs it again, so the new binary runs. The task running then starts
over. Under `serve`, stop it and start it again.

## Turning more on

- **Sandboxing a repo's checks,** with `"sandbox_checks": true` in its repo
  config: setup and the checks run under macOS's Seatbelt, denied your
  login, the secrets folder, `~/.ssh`, gh's config, agy's settings and the
  keychains ([seatbelt](/modules/seatbelt.md)). It is a bar to reading the
  keys, not a wall. Try a repo's own build under it first, as
  [Machine setup](/tooling/machine-setup.md) says. KodalityWasm's setup and
  its five checks passed under the profile on the owner's Mac on
  2026-10-15, with nothing denied that they needed, and again in two real
  runs that day, a ticket and its fix round.
- **Webhooks,** where GitHub and Jira can reach the orchestrator, start a
  pass sooner than polling would ([intake](/modules/intake.md),
  [Machine setup](/tooling/machine-setup.md)).
- **A second macOS user,** `agent-runner`, keeps the agent's code away from
  your login altogether. Its user, group and sign-ins are system changes
  you make, in [Machine setup](/tooling/machine-setup.md).
- **Triage, planning and approval,** with `models` in the orchestrator
  config ([triage](/modules/triage.md), [models](/modules/models.md)).

## Commands

**`agy-orchestrator`.** Every command takes `--orchestrator`, `--app`,
`--github-login`, `--config`, `--state`, `--outputs` and `--queue`:

| Command | What it does |
|---|---|
| `init [--client-id ID --owner LOGIN] [--repo NAME] [--work DIR]` | makes the folders and the first configs, keeping what is there, and prints agy's permissions |
| `login` / `logout` / `whoami` | logs you in to GitHub through the App, forgets the login here, or says whose it is |
| `doctor [--work DIR] [--agy-settings FILE]` | checks everything, says how to fix each failure, and exits 1 while any remain |
| `start [serve's flags]` | runs `serve --page` under launchd and opens the page; on a Mac |
| `stop` | stops the job, and keeps it from starting at the next login |
| `page [--print]` | opens the page, or prints its link |
| `pause` / `resume` | holds every pass and task, or lets them go |
| `serve [--every D] [--shared-user] [--page ADDR] [--work DIR] [--sandbox=false] [--keep-checkout] [--worker-socket PATH --group G]` | passes until stopped, every `D` or the config's `every` |
| `tick` | one pass, with the orchestrator stopped |
| `list` | the task table |
| `approve --id ID` / `retry --id ID` | approves a record's plan, or starts a stopped record over, with the orchestrator stopped |

**`agy-worker`.** Every command takes `--config`, `--work`, `--state` and
`--app`, and `run` and `serve` take `--sandbox` too ([CLI](/modules/cli.md)):

| Command | What it does |
|---|---|
| `run --task FILE [--shared-user] [--keep-checkout]` | runs one task: the clone, agy, the checks and the review. Exits 0 when ready, 2 when it needs a person, 1 on failure |
| `publish --task FILE` | publishes a verified result in your name: the pull request, or a fix round's push and replies |
| `resolve --repo NAME --pr N` | plans a fix round from a pull request's review, or hands it off at the cap |
| `serve [--queue DIR \| --connect SOCKET --owner-login FILE] [--shared-user] [--idle D] [--once]` | takes tasks from the orchestrator's queue, one at a time, until stopped |
