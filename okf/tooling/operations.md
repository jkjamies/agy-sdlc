---
type: Tooling
title: Running it
description: The day-to-day runbook for the framework on the owner's Mac, covering first-time setup, what a managed Mac changes, the two ways to run the orchestrator, what waits on the owner and how to answer it, where its files live, what to do when something is wrong, updating and uninstalling it, and what to turn on later.
tags: [operations, runbook, setup, launchd, troubleshooting]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-11T19:00:00Z }, { by: agent:cursor, at: 2026-11-12T16:10:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }]
---

# Running it

This is the runbook: what to type, in what order, and what to do when
something needs you. It links to the concepts that explain each part, and
repeats only what you need at the keyboard. Everything here runs as you, on
one Mac, the setup the framework is piloted on
([Machine setup](/tooling/machine-setup.md)).

Every command runs from any folder. Repositories are discovered from the
GitHub App installation, with per-repo switches and overrides in
`~/.agy-sdlc/orchestrator.json`, and `start` records the
absolute paths it was given, so the job it installs finds them too.

## Before the first run

[Machine setup](/tooling/machine-setup.md) covers what the Mac needs once:
- **gh,** GitHub's CLI, signed in as someone who can read this repository,
  to install from a release;
- **agy,** installed and signed in, with the rules `agy-rules --write` adds;
- **the CodeRabbit CLI,** installed and signed in, unless every repo turns
  CodeRabbit off: a review that can't run leaves each change a draft for
  you, and `doctor` fails to say so;
- **git access** to each target repo—automatic over HTTPS using each repo's
  bound GitHub account token for newly synced repos (zero SSH keys needed), or
  over SSH when explicitly overridden via `repo set NAME --clone-url
  git@...`—and each repo's toolchain, such as Go 1.27.4+ for `agy-sdlc`;
- **the GitHub App,** installed on the target repos, with **Enable Device
  Flow** ticked;
- **terminal-notifier,** optional, `brew install terminal-notifier`, so a
  click on a notification opens its pull request.

## First-time setup

### Install

From a release of this repository, with `gh`:

```sh
gh release download --repo jkjamies/agy-sdlc --pattern install.sh   # the newest release's script
sh install.sh                                                      # or: sh install.sh v0.1.0
```

`install.sh` downloads that release's build for this Mac with `gh`, as
you, checks it against the release's `SHA256SUMS`, and installs
`agy-orchestrator` and `agy-worker` into `~/.local/bin`. It says to add
that folder to your `PATH` if it isn't there ([Releases](/tooling/releases.md)).
Or build them from a checkout, with the Go version `go.mod` names:
`go build -o ~/.local/bin/ ./cmd/...`.

### Set up

```sh
agy-orchestrator init --client-id CLIENT_ID --owner YOUR_LOGIN
agy-orchestrator login
agy-orchestrator repo issues REPO on       # take GitHub issues for a repo the App is installed on
agy-orchestrator jira set --site https://yourcompany.atlassian.net --email YOU --project KEY
agy-orchestrator agy-rules --write
agy-orchestrator doctor
agy-orchestrator start --shared-user
```

Replace `CLIENT_ID` with the App's client ID and `YOUR_LOGIN` with your
GitHub login before you run `init`: the username your GitHub profile shows,
without an `@`. A managed user's, on GitHub Enterprise Cloud, ends in an
underscore and the enterprise's short code, as `octocat_acme` does.

1. **`init`** makes the folders under `~/.agy-sdlc`, mode 700. It writes
   the first App config, and an orchestrator config
   with no ticket sources yet, keeping any already there. It checks every
   answer before it writes anything, and refuses a work root from which agy
   could reach what the orchestrator trusts.
2. **`login`** shows a code to enter at `github.com/login/device`, and saves
   your login, which renews itself ([githubauth](/modules/githubauth.md)).
   Enter only a code you started yourself.
3. **Repositories** are discovered automatically from the GitHub App's
   installations ([repoconfig](/modules/repoconfig.md)). The orchestrator asks
   GitHub, as you, where to clone each repository from and its default branch,
   and tells its toolchain from the files at its root:
   - Node, by `package.json`: setup installs with the lockfile's package
     manager, and the checks are its `lint`, `typecheck`, `check`, `test`
     and `build` scripts, where it has them;
   - Go, by `go.mod`: `go vet ./...` and `go test ./...`;
   - Gradle, by `gradlew`: `./gradlew check`;
   - Swift, by `Package.swift`: `swift build` and `swift test`.

   `repo issues REPO on` takes a repository's GitHub issues as tickets; a
   repository whose tickets are in Jira needs only to be in the App's
   installation. **Its settings** on the Setup page overrides its base branch,
   model, per-run check-fix/CodeRabbit/token/duration limits, or per-ticket
   spend ceilings, and `repo set NAME` (or **The config files** on the Setup page)
   overrides its clone URL, setup, checks, reviewers or sandbox in
   `orchestrator.json` when needed. By default (unless overridden in the
   repository config's `instruction_files` or `protected_paths`), every
   repository points the agent at `AGENTS.md`, `CLAUDE.md` and `GEMINI.md` where
   they exist, blocks edits to `.github/` and the folders agents and editors
   read their settings and hooks from (`.claude/`, `.gemini/`, `.cursor/`,
   `.vscode/`), holds Git-visible edits outside those blocked paths to configured instruction files, `.agents/`,
   `CODEOWNERS` and `.coderabbit.yaml`/`.coderabbit.yml` as a draft pull request
   (`needs-human`) for your review on pull-request tasks, and refuses `.gitignore`-hidden
   or branch-only (`pr: false` / `--no-pr`) review-held edits (`needs-human`).
4. **`jira set`**, if your tickets are in Jira, tests the details with
   Jira and discovers projects from your issue activity and recent projects,
   then saves the token to
   `~/.agy-sdlc/secrets/jira-token`, mode
   600, and the rest to the orchestrator config. It asks for the token
   without showing it, or reads it from standard input, as from
   `pbpaste | agy-orchestrator jira set ...`; it is never a flag, which any
   user's `ps` would show. On the Setup page, testing or saving Jira
   credentials loads the discovered projects as switches (`KEY — Name`, such as
   `PROJ — Example Project`, with **Add project key** for any project without recent
   activity) so you can toggle which projects' tickets are taken;
   on the CLI, each `--project` names a Jira project key to watch,
   such as `PROJ` or `KW`, added to the saved list, and `-KEY` (or `KEY=`)
   stops taking one. Credentials can be saved before any projects are selected
   (polling is a no-op and `doctor` warns until a project is selected). A token
   with scopes needs `--cloud-id`.
   `jira test` tests the same, saving nothing, and a setting left out keeps
   the one saved.
5. **`agy-rules --write`** adds to `permissions.allow` and `permissions.deny`
   of `~/.gemini/antigravity-cli/settings.json` the rules agy needs: to write
   in the work root, to run the checks a repo config lets it run, and to deny
   `mcp(*)` so global MCP servers can't abort headless turns or expose MCP
   credentials. It keeps everything else there, and the file as it was beside
   it, as `settings.json.agy-sdlc.bak`. Without `--write`, it lists them. A
   rule there holds for every agy session of yours, not only the framework's,
   so it adds nothing you haven't asked for.
6. **`doctor`** checks everything `serve --shared-user` needs, says how to
   fix each failure, and exits 1 while any remain
   ([doctor](/modules/doctor.md)). Fix them all before `start`: a job that
   fails at once fails again every minute.
7. **`start --shared-user`** runs the orchestrator under launchd and opens
   its page ([page](/modules/page.md)). Its **Setup** does what steps 3 to
   6 do, so a machine can be set up from the page once `init` and `start`
   have run, and from the CLI alone as well.

**Send the test notification once,** with `agy-orchestrator notify` or the
page's button. macOS asks permission for the first notification it sees,
and the first real one can be lost while it does.

### Changing a setting later

Every file setup writes changes from the CLI or the page, never by hand:

| To change | From the CLI | On the page's Setup |
|---|---|---|
| shared GitHub defaults (`review_bots`, `max_rounds`, `cap_label`) | `app set --max-rounds N --cap-label LABEL --review-bot BOT` | **Global PR defaults**, **Save defaults** |
| GitHub accounts (add, list, sign in / save PAT, log out, update auth mode / client ID / owner / commit author / `api` / `web` / per-account overrides, or remove) | `account list`, `account add [ID] --owner LOGIN ...`, `account set ID ...`, `login --account ID [--token]`, `logout --account ID`, `account remove ID [--force] [--delete-secrets]` | **GitHub accounts** (**Add account**, **Sign in** / **Sign in with PAT**, **Edit**, **Log out**, **Remove**) |
| a repo's bound account, base branch, model override, per-run check-fix/CodeRabbit/token/duration limits (`max_check_fixes`, `minor_threshold`, `max_tokens`, `max_duration`), or per-ticket spend ceilings (`spend_tokens`, `spend_reviews`) | `repo set NAME --account ID --base main --model M --max-check-fixes 5 --minor-threshold 3 --max-tokens 7500000 --max-duration 3h --spend-tokens 75000000 --spend-reviews 60` | Repos, inline **Bind account** (for unbound/ambiguous repos) or **Settings** (**GitHub account** selector) |
| a repo's inferred `setup` and `checks` from its current root files on GitHub | `repo infer NAME` | Repos, **Settings**, **Infer toolchain** |
| the repositories synced from GitHub, or a personal access token's cached repository list | `repo sync [--account ID] [--refresh]` | **GitHub accounts**, per-account **Refresh repos** or panel-level **Sync all repos** (and on `login` / `serve` startup) |
| a repo's clone URL, setup, checks, reviewers or sandbox | `repo set NAME --check "test=npm test"`, or `edit orchestrator` | **The config files** |
| which of a repo's pull requests' checks a draft doesn't wait for, such as a flaky one | `repo set NAME --ignore-check "e2e"`, or `--no-ignore-checks` | **The config files** |
| a repo's GitHub issues as tickets | `repo issues NAME on` or `off` | Repos, **Take its GitHub issues** |
| the CodeRabbit CLI review of a repo's changes | `repo coderabbit NAME on` or `off`, or `--coderabbit=false` on `repo set` | Repos, **CodeRabbit review** switch |
| CodeRabbit CLI deep review (`--deep`) on the local CLI review | `repo coderabbit-deep NAME on` or `off`, or `--coderabbit-deep=false` on `repo set` (requires CodeRabbit review on) | Repos, **Settings**, **Deep review** switch |
| CodeRabbit Verify (PR-comment-only: posts `@coderabbitai verify` once per PR on Ready for `medium`/`high`-risk tickets; CodeRabbit-side Verify setup is manual per project) | `repo coderabbit-verify NAME on` or `off`, or `--coderabbit-verify=true` on `repo set` | Repos, **CodeRabbit Verify** switch |
| how each ticket's model is chosen: the default, the plan model, the hydrator model and the rules | `model set --default M --plan P --hydrator H --rule "feature high = M"` | Agent models, **Save** |
| ticket context hydrator attachment limits, MCP token ceiling and opt-in MCP tools | `hydrator status\|set [--max-file-mb N] [--max-total-mb N] [--max-files N] [--max-tokens N]` / `hydrator mcp sync\|status\|set [--tool SERVER/TOOL]... [--no-tools]` | Context hydrator, **Save** / **Hydrator MCP settings** |
| scheduled prompts (`once`, `1h`, `3h`, `6h`, `12h`, `daily` or `weekly`, with pull request or branch-only delivery) | `schedule set --repo R --title T --prompt P`, `schedule on\|off ID`, `schedule run ID`, `schedule remove ID` | Scheduled prompts |
| one ticket's model | `model pick ID M`, or `auto` | the record's page, **Use it from the next run** |
| Jira | `jira set` | Jira, **Test and save** |
| Jira's tickets taken, or not | `jira on` or `off` | Jira, **Stop taking Jira tickets** |
| Microsoft Teams channel notifications | `teams set\|test\|on\|off` | Teams, **Post to Teams** switch and **Test and save** |
| how many model calls and worker tasks run in parallel (`1..8`, `3` by default, capped independently) | `edit orchestrator` (`"max_concurrent"`), `--concurrency N` on `start` / `serve` (model pool in all modes, plus worker tasks with `--shared-user`), or `agy-worker serve --concurrency N` | **The config files** (`orchestrator.json`), then **Restart** |
| anything else in a file | `edit app`, `edit account ID`, or `edit orchestrator` | **The config files** |
| agy's rules, after a check it may run is added | `agy-rules --write` | **agy's rules**, **Add them** |

A source turned off takes no new tickets, and those it took go on to the
end: their pull requests, fix rounds and replies. It keeps every setting,
Jira's token among them, so turning it on needs nothing entered again.

Each change is saved only once the orchestrator would load the file, and
the file is left as it was otherwise; `edit` opens it again to fix. Two
things change through their own setup alone: Jira's site, email, cloud ID
and token file, with `jira set` or the Jira form, which test the token with
them; and a secret, which goes in a file of its own that a config names, so
a config holding what looks like a credential is refused. A change to the
App's auth mode, client ID or owner needs `login` again (switching `auth_mode`
clears the saved login and any token repository cache).

## On a managed Mac

The same steps, with what a managed machine changes, in order:

1. **What the Mac allows:** Homebrew installs, and a background item for
   the launchd job. Both are usually allowed; where a managed Mac's MDM
   limits either, ask IT.
2. **The tools:** Go 1.27.4 or later, as `go.mod` asks, git, and, if you
   want clickable notifications, terminal-notifier.
3. **Organization sign-ins:** agy with the organization's account, and the
   CodeRabbit CLI with its seat.
4. **The organization's GitHub App,** made by an organization owner under
   the organization's **Settings → Developer settings → GitHub Apps**, as
   [Machine setup](/tooling/machine-setup.md) describes, and installed on
   the target repos alone. Its client ID goes to `init`.
   - Where the organization's push rules accept only commits its people
     author, `account set ID --commit-author owner`, or choose it under
     **GitHub accounts → Edit** on the Setup page.
   - Where GitHub isn't at `github.com`, set `web` and `api` with
     `account set ID --api URL --web URL`, `edit account ID`, or **GitHub
     accounts → Edit** ([app](/modules/app.md)).
5. **The target repos' settings.** Repositories are discovered from the
   organization's GitHub App installation, and any per-repo switches or
   overrides live in `~/.agy-sdlc/orchestrator.json`, outside any checkout:
   - Turn on GitHub issues where needed with `repo issues NAME on` or the
     Setup page's switch, and override setup or checks if a repo's CI differs
     from the inferred toolchain with `repo set` or `edit orchestrator`.
6. **Jira Cloud:** an API token with scopes, and the site's cloud ID, as
   [Machine setup](/tooling/machine-setup.md) says. `jira set --cloud-id`,
   or the page's Jira form, tests both before it saves anything.
   - **A project that spans repos:** `--project PROJ` (or `PROJ` on the
     page) watches the project without pinning it to a single repository. Each
     ticket can target one or more repositories with `repo:<name>` labels or
     matching Jira components, or let triage infer the target repository or
     repositories from the ticket and codebases (and wait with a comment on the
     ticket if ambiguous).
   - **A change across repos** can be a single ticket naming or inferred for
     multiple repositories (which spawns a separate record and pull request per
     repository, all linked back to the ticket), or one ticket per repository.
7. **A proxy or TLS inspection,** where the network needs it: `coderabbit`
   trusts the macOS `System.keychain` automatically via `NODE_USE_SYSTEM_CA=1`,
   `start` passes `NODE_USE_SYSTEM_CA`, `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE`,
   `SSL_CERT_DIR`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `HTTPS_PROXY`,
   `HTTP_PROXY` and `NO_PROXY` from the terminal to the `launchd` job (withholding
   any proxy address that holds a user name or password), and `proc.CleanEnv`
   passes those TLS root certificate variables through to child processes
   (`HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` stay in the orchestrator process
   unless a caller passes them explicitly).
8. **A first run you can watch:** `serve --shared-user` in a terminal, on
   one ticket of one repo. Once that pull request
   looks right, stop it with Ctrl-C and `start --shared-user` for every
   day.
9. **If you commit to agy-sdlc there,** set this checkout's own git
   identity first, with `git config user.name` and `git config user.email`
   in it, so a managed machine's organization identity doesn't go into its history.
10. **A collaborator's review,** which needs a second person:
    - add one collaborator to the repo config's `reviewers`, and check that
      they are asked in Step 2 once the ready pull request's CodeRabbit review
      and checks settle;
    - have them leave a review comment, and check that nothing starts;
    - react 👍 to it, and check that the next pass plans a fix round and
      answers in their thread ([resolve](/workflows/resolve.md)).

## Two ways to run it

The same program either way: `start` runs `serve --page` under launchd, with
the `serve` flags you give it.

| | `agy-orchestrator serve` | `agy-orchestrator start` |
|---|---|---|
| Runs | in your terminal | in the background, under launchd, as `agy-sdlc.orchestrator` |
| Stops | on Ctrl-C, the page's **Stop**, or when the terminal closes, unless under `nohup` | on `agy-orchestrator stop`, or the page's **Stop** |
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
  runs no agent code, and a worker must take the tasks: `start` and `serve`
  warn that nothing there runs them, and the page says so once they have
  waited 5 minutes.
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

**Handing the agent a ticket.** A pass, every 2 minutes by default, picks
up a ticket that is:
- **assigned to you,** whose GitHub login or Jira token the orchestrator
  holds;
- **labeled `AGY`,** the config's `label`, in any case. The label is what
  hands a ticket over;
- **not done:** on GitHub an open issue, and on Jira a ticket in any
  status outside Jira's Done category. No column counts for more: To Do,
  Backlog, Ready for Dev and In Progress all do;
- **of a repo or project it takes tickets for:** on GitHub an issue of a repo
  whose issues are tickets (`repo issues NAME on`), and on Jira a ticket of a
  project in `jira.projects` (`jira set --project KEY`);
- **routed to one or more repositories,** on Jira:
  - one or more `repo:<name>` labels matching configured repository names, in
    any case, which win over any components (if any `repo:` label names a
    repository that isn't configured, routing selects none—even when another
    `repo:` label is valid—and leaves a note so you can fix or remove it
    without triage overriding your label);
  - else any Jira components on the ticket whose names match configured
    repository names;
  - else the sole configured repository when there is only one, or triage
    inference (`Router.Route`, when a `Router` is configured) across the
    configured repositories. When a ticket targets multiple repositories, each
    repository gets its own record (`<key>` and `<key>-<repo>`) and pull
    request; when no `Router` is configured or routing is ambiguous, it waits
    with a comment saying how to name one.

The ticket is the agent's brief, with the plan when there is one: its
title and description. The agent sees that and the repo's checkout, and
nothing else, so name what it can't find there, such as the exact version
to bump to.

**The page.** `agy-orchestrator page` opens it in your browser, while the
orchestrator runs ([page](/modules/page.md)). It shows what needs you, what
is working and queued, the open pull requests, what is done (collapsed by
default with a total count and compact rows for the latest 20), and each
record's history, and refreshes in place every **5 seconds** while work is
active or **10 seconds** when idle (pausing while typing, selecting text, or
viewing a dialog; **30 seconds** `<meta>` refresh is the `<noscript>` fallback). Its **Usage** sums what
the work used: runs, tokens, reviews and time, the last 7 and 30 days and all
time by model, by repo and by stage, plus tracked
ticket/record outcomes (`Done`, `Merged`, `Closed`, `Declined`, `Open PR`,
`Active` and `7`/`30`-day finished activity) and deduplicated pull request
totals and activity. A record's **What its
last run left** shows how its last run ended and why, its checks, with the
end of a failing one's log (or the end of the agent's step log when no check
failed), the review's findings and the patch. Its link carries a key
made afresh each time the orchestrator starts, so an old tab needs `page`
again after a restart. `page --print` prints the link instead; keep it to
yourself, since it opens the page.

**Notifications** tell you when a ticket needs you, when a plan waits for
your approval, when a pull request is ready for review, and when tasks wait
with nothing taking them. With
terminal-notifier, a click opens the pull request or the ticket
([notify](/modules/notify.md)).

**What waits on you:**

| You see | What it means | What to do |
|---|---|---|
| "waits for your approval" | a plan waits in `approval`, quoted in a request on the ticket (with open questions if any, or `Open questions: none (0 open questions).`) ([orchestrate](/workflows/orchestrate.md)) | approve: a new comment on the ticket saying `/approve` and nothing else, or **Approve the plan** on the page. To change the plan, edit the ticket (or, when a planner is active, reply to open questions or comment `/replan` with feedback): it is planned and asked again; or **Cancel** (`cancel ID`) to close it, clear local outputs, and remove the `AGY` label (or, when another repository record shares the ticket and remains active, leave `AGY` on and leave the sibling record running while removing `repo:<repo>` when present or suppressing immediate re-pickup of the cancelled record) |
| "needs you", before a pull request | the record is `waiting`, with a note on the ticket saying why: runs failed 3 times, a budget ran out, or triage or planning kept failing | see why on the record's **What its last run left**, or with `show ID`: its checks, the end of a failing one's log (or the agent's step log), the review's findings and the patch. Fix the cause if external, then **Continue** on the page (or `retry --id ID --continue`) to resume from its saved patch and approved plan on a fresh budget, **Retry** (`retry --id ID`) to run a clean checkout keeping the approved plan (unless the ticket changed), **Start over** (`retry --id ID --reset`) to wipe plan and triage back to `found`, or **Cancel** (`cancel ID`) to close it, clear local outputs, and remove the `AGY` label (or, when another repository record shares the ticket and remains active, leave `AGY` on and leave the sibling record running while removing `repo:<repo>` when present or suppressing immediate re-pickup of the cancelled record) |
| a declined ticket: a note on the ticket, and the record under Done on the page, with no notification | triage judged it not workable, and said why | edit the ticket and **Retry** (or **Start over**), or leave it |
| "needs you", on a pull request | handed off: labeled `needs-human`, assigned to you, with a comment that says why, such as a protected-path conflict with its base, repeated round failures, or the round cap, and lists the threads and checks left to you ([resolve](/workflows/resolve.md)) | review it on GitHub. A new review of yours resumes the waiting record, starts the fix rounds again, and takes the `needs-human` label off; once unlabeled (or resumed by your review), commenting `/sync` on a behind or conflicting pull request requests a base-sync and harmonization pass on the next poll once GitHub has computed mergeability and `base_ref` has an unsynced commit (subject to the fix-round cap when review threads or failing checks are bundled). Or finish it yourself |
| "needs you", with no CodeRabbit review | the change passed its checks, but no CodeRabbit review covers it: the repo turns CodeRabbit off, or the review failed, as with the CLI missing, signed out or rate-limited. It is a draft, handed to you, which stays one until you make it ready | review it yourself, and make it ready when it is. If the review failed, fix the CLI, which `doctor` checks, so later changes get it |
| "is ready for review" | Draft checks (or `CheckGrace`) and any Gate A base sync settled (Step 1 marked the PR ready), Ready-phase CodeRabbit review settled (or timed out / `coderabbit_off`), checks settled or `CheckGrace` elapsed, and Step 2 requested the repo's configured reviewers | review and merge it yourself (checking GitHub if any checks were still running): the agent never merges |
| "Nothing is taking tasks", on the page and in a notification | tasks have waited 5 minutes with none running. Most often the orchestrator started without `--shared-user`, so it runs none, and no `agy-worker serve` takes them; with two users, the worker isn't running. A task a crashed worker left claimed counts as none running | on a single-user Mac, start it again with `agy-orchestrator start --shared-user`, whose worker puts a left task back as it starts; with two users, start the worker or read its log |

**Holding the work.** `agy-orchestrator pause` (**Pause orchestrator** on the
page) stops every pass and every task from starting, until
`agy-orchestrator resume` (**Resume orchestrator**), across restarts. A pass
or a task running when you pause finishes. To pause a single active record into
`waiting` without removing `AGY`, run `agy-orchestrator pause ID` or click
**Pause** on its row.

**At the command line:**
- `agy-orchestrator list` prints active records by default (hiding `merged`,
  `closed`, and `declined` with an omitted-count footer; pass `--all` to show
  finished records too): each record's ID, live display state (`running`,
  `fixing`, `triaging`, or `planning`—including `found` records running a
  combined `planner.Agy` `planning` pass—falling back to the persisted state when
  paused or idle), pull request,
  when it last changed, and its live round/phase/step/check/review/planning
  progress with elapsed and ceiling gauges while in flight (or why it is where
  it is when idle/waiting).
- `agy-orchestrator show KW-12` prints any in-flight live run or planning
  snapshot (`Current run` with budget gauges, `Rounds (1..N)` table, streamed
  findings, and scrubbed active log tail) along with what the record's last run
  left (including its finished `Rounds (1..N)` trajectory and patch), as its page
  does. It only reads, so it runs while the orchestrator does.
- `agy-orchestrator whoami` says whose the GitHub login is, renewing it first
  if it is due, and when the token renews and the login ends.
- `agy-orchestrator approve --id KW-12`, `retry --id KW-12 [--continue|--reset]`,
  `model pick KW-12 M`, `pause KW-12`, `cancel KW-12`, `adopt OWNER/REPO#N`
  (or a pull request's URL or a dropped record's ID), `drop KW-12` and
  `schedule run ID` do what the
  page's buttons and form do. With the orchestrator
  running, each goes to it as a request, which it takes up between passes,
  as it does the page's buttons, since they change a record a pass may be
  changing, and each prints what came of it. With it stopped, they apply
  at once.
- `agy-orchestrator tick` runs one pass and exits, with the orchestrator
  stopped. It is for trying things.

## Where things live

| Path | What | Safe to delete |
|---|---|---|
| `~/.agy-sdlc/github-app.json` | shared GitHub defaults: `review_bots`, `max_rounds`, `cap_label` ([app](/modules/app.md)) | no |
| `~/.agy-sdlc/accounts/<id>.json` | per-account GitHub configs (`id`, `auth_mode`, `client_id`, `owner`, `commit_author`, `api`, `web`, optional overrides) ([app](/modules/app.md)) | no |
| `~/.agy-sdlc/orchestrator.json` | the orchestrator config: ticket sources, per-repo account bindings, switches and overrides, interval, models, approval ([repoconfig](/modules/repoconfig.md)) | no |
| `~/.agy-sdlc/secrets/` | per-account GitHub logins (`github-user-<id>.json`) and token repo caches (`token-repos-<id>.json`), Jira token, Teams webhook URL (`teams-webhook`), and any webhook secrets, each mode 600 | no; `logout` forgets a login |
| `~/.agy-sdlc/orchestrator/` | the orchestrator's own state: the task table in `table/`, publish records, each pull request's resolver state, cached ticket context in `context/` and discovered MCP catalog `hydrator-mcp.json` (`0600`) ([hydrator](/modules/hydrator.md)), locks, the page's link while it runs, and in `requests/` what the CLI asks of it while it runs, each request gone once answered | no |
| `~/.agy-sdlc/queue/` | the tasks waiting, claimed and done, and `paused` while the work is paused ([queue](/modules/queue.md)) | no |
| `~/.agy-sdlc/state/` | the worker's state: each run's outputs in `<task>/out/` (or `out.stage/` while a resumed run is in flight), including live `progress.json` snapshots while executing and final results, patches and logs (`agent-*.steps.log`, `review-*.ndjson`); active planning `<record>.progress.json` and step logs under `plans/`; agy's report schemas; locks | no; publishing reads the outputs, and a pass clears a record's `prune_days`, 14, after it finishes ([orchestrate](/workflows/orchestrate.md)) |
| `~/.agy-sdlc/state/copies/` | a copy of each repo kept between runs, so a run fetches only what changed ([gitx](/modules/gitx.md)) | yes, while no task runs: the next run clones afresh |
| `~/.agy-sdlc/work/` | each worker slot's checkouts (`slot-1/<task>/` .. `slot-<N>/<task>/`), the one tree agy may write, narrowed per session with `--settings` and removed once each result is written | leftovers, yes, while no task runs; the worker clears crashed runs' checkouts across `work/` and `work/slot-*` as it starts |
| `~/.agy-sdlc/logs/orchestrator.log` | the launchd job's output | it grows until trimmed |
| `~/Library/LaunchAgents/agy-sdlc.orchestrator.plist` | the job `start` writes, mode 600 ([launchd](/modules/launchd.md)) | `stop` removes it, and so does the page's **Stop** |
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
  Free plan. A run waits out rate-limit refusals (wait time + 10s, up to 3
  times) and retries recoverable transient connection errors (`15s`, `45s`,
  `90s` backoff, up to 3 times independently) within the run's time, and
  neither spends a review ([run](/workflows/run.md)).
- **A task keeps starting over:** a task claimed 3 times without a report is
  failed by the queue itself, so a run that keeps dying stops there, and its
  record goes on as a failure would.
- **A record is stuck in `waiting`:** nothing runs until you act on it, as
  the table above says. `list` shows its reason, and `show ID` what its
  last run left.
- **The page doesn't open:** `page` refuses while the orchestrator isn't
  running, and says so. Run `start`, or `serve` with `--page`.
- **Nothing happens on a ticket:** check it against **Handing the agent a
  ticket**, under Every day: assigned to you, labeled `AGY`, not done, and
  one repo's work that the orchestrator takes tickets for. Passes run every
  2 minutes by default, the config's `every`, 30 seconds at the least.
  When the page says nothing is taking tasks, the ticket was taken and its
  task waits for a worker.

## Updating an install

```sh
gh release download --repo jkjamies/agy-sdlc --pattern install.sh --clobber
sh install.sh                                   # the newest release, or name one
agy-orchestrator version
agy-orchestrator doctor
agy-orchestrator start --shared-user            # with the flags you started it with
```

From a checkout, `git pull` and build again into the folder you built into
before, such as `go build -o ~/.local/bin/ ./cmd/...`, in place of the first
two lines.

**Fix what `doctor` names before `start`.** An update can change what a
config must say, and nothing rewrites yours. A config the new build won't
take fails `doctor`, `start` and `serve` alike, and the [log](/log.md) names
every such change. `jira.projects`
written as an object is one: `{"KW": {"repos": ["agy-sdlc"]}}` must now be
a list of project keys, `["KW"]` ([Machine setup](/tooling/machine-setup.md)).
That removes the static project-to-repository mapping: when multiple
repositories are configured, tickets without a matching `repo:<name>` label or
Jira component are routed by triage reasoning across the configured
repositories when a `Router` is configured, or wait for a `repo:<name>` label
when no `Router` is configured or routing is ambiguous. If an earlier installation had per-repository overrides in
`~/.agy-sdlc/repos/*.json` (such as `sandbox_checks`, custom `checks`, `setup`,
`protected_paths`, `instruction_files` or per-check `agent_may_run`), move
those overrides into the repository's entry under `github` in
`orchestrator.json` with `agy-orchestrator repo set`—or with
`agy-orchestrator edit orchestrator` for fields `repo set` doesn't take, such as
`protected_paths`, `instruction_files` and per-check `agent_may_run`—and verify
the resulting configuration before `start`, since standalone repo files are no
longer read and `sandbox_checks` defaults to off.

`install.sh` replaces each binary through a rename, so the job running now
keeps the one it started with until `start` runs. `start` then stops the
job, waits for it to let go of its lock, and installs it again, so the new
binary runs. The task running then starts over. Under `serve`, stop it and
start it again.

## Moving from a source build

If you built from a checkout before installing from a release, here's what
that setup left behind, and what to do with each part:

| What you did | What it left | What to do |
|---|---|---|
| `go build -o bin/ ./cmd/...` | the binaries in the checkout's `bin/` | remove them once the job runs the installed ones, and take `bin/` off your `PATH` if you added it |
| `init`, `login` | the App and orchestrator configs, the folders and your login in `~/.agy-sdlc` | keep them: the installed tool reads the same files, so neither needs running again |
| `doctor` | nothing | nothing |
| `start --shared-user` | a background job that runs the checkout's binary | stop it with that binary, then start it with the installed one |

In this order, from the checkout:

```sh
./bin/agy-orchestrator stop        # the old job, with the binary that started it
gh release download --repo jkjamies/agy-sdlc --pattern install.sh
sh install.sh                      # installs into ~/.local/bin
agy-orchestrator doctor            # from ~/.local/bin, which must be on your PATH
agy-orchestrator start --shared-user
rm -r bin                          # once start has switched the job
```

**Stop the job before you delete the old build.** Its job file names that
binary, so with the binary gone it fails at every login. `doctor` checks
which binary the job runs: it warns while the job runs another one, and
fails once that binary is gone. `start`, with the installed binary,
switches the job either way.

## Uninstalling

In this order, since `stop` and `logout` read what the later steps remove:

```sh
agy-orchestrator stop                                      # the job, and its file
agy-orchestrator logout                                    # your login, on this Mac
rm -rf ~/.agy-sdlc                                         # loses every record and its history
rm ~/.local/bin/agy-orchestrator ~/.local/bin/agy-worker   # or the checkout's bin/
```

1. **`stop`** stops the job and the task running then, and removes
   `~/Library/LaunchAgents/agy-sdlc.orchestrator.plist`, so nothing starts at
   the next login. Stop a `serve` or `agy-worker serve` in a terminal with
   Ctrl-C first.
2. **`logout`** deletes the login here. The App stays authorized until you
   revoke it on GitHub, under **Settings → Applications → Authorized GitHub
   Apps**. Revoke a Jira API token made for this at id.atlassian.com, under
   **Security → API tokens**.
3. **Removing `~/.agy-sdlc` loses state for good:** the configs, every
   ticket's record and its history, the queue, the runs' results and logs,
   the copies of each repo, and the secrets saved there. What the agent made on GitHub and Jira stays:
   pull requests, their `agy/` branches, labels and comments. Remove too
   anything you put elsewhere with flags such as `--work`, and
   any secret file a config names outside it.
4. **The binaries** are where `install.sh` put them, `~/.local/bin` unless
   `AGY_SDLC_BIN` named another folder, or in a checkout's `bin/`.
5. **agy's permissions,** by hand: from `permissions.allow` and
   `permissions.deny` in `~/.gemini/antigravity-cli/settings.json`, remove the
   rules `agy-rules` lists, which `agy-rules --write` added. They are a
   `write_file(…)` for the work root, `~/.agy-sdlc/work` unless `--work`
   named another, a `command(regex:^…$)` for each check agy may run, and
   `mcp(*)` in `permissions.deny`.
   Keep any you added for other work; `settings.json.agy-sdlc.bak` is the
   file as it was before the last `--write`.

Only step 3 loses what setting up again can't make. Anything from Turning
more on, below, is undone where you set it up: the webhooks, and a second
macOS user.

## Turning more on

- **Sandboxing a repo's checks,** with `"sandbox_checks": true` in its repo
  config: setup and the checks run under macOS's Seatbelt, denied your
  login, the secrets folder, `~/.ssh`, gh's config, agy's settings and the
  keychains ([seatbelt](/modules/seatbelt.md)). It is a bar to reading the
  keys, not a wall. Try a repo's own build under it first, as
  [Machine setup](/tooling/machine-setup.md) says.
- **Webhooks,** where GitHub and Jira can reach the orchestrator, start a
  pass sooner than polling would ([intake](/modules/intake.md),
  [Machine setup](/tooling/machine-setup.md)).
- **A second macOS user,** `agent-runner`, keeps the agent's code away from
  your login altogether. Its user, group and sign-ins are system changes
  you make, in [Machine setup](/tooling/machine-setup.md).
- **Triage, planning and approval:** `serve --shared-user` runs headless
  `planner.Agy` triage, grill-me planning, and posts approval requests
  automatically (waiting for the owner's `/approve` unless `approval.skip`
  applies); without `--shared-user`, add `models` in `orchestrator.json` for
  ADK agents on Ollama or Gemini/Vertex AI ([planner](/modules/planner.md),
  [models](/modules/models.md)).

## Commands

**`agy-orchestrator`.** Every command takes `--orchestrator`, `--app`,
`--github-login`, `--state`, `--outputs` and `--queue`:

| Command | What it does |
|---|---|
| `init [--account ID] [--client-id ID \| --token] [--owner LOGIN] [--work DIR]` | makes the folders, global defaults (`github-app.json`), initial account (`accounts/<id>.json`), and orchestrator config, keeping what is there, and prints agy's rules |
| `account list\|add\|set\|remove` | lists, adds, updates, or removes GitHub accounts under `accounts/<id>.json` (`remove` refuses bound repos or active records unless `--force`, and keeps login/cache files unless `--delete-secrets`) ([app](/modules/app.md)) |
| `repo set NAME [--account ID] [--base B] [--clone-url U] [--setup COMMAND]... [--check NAME=COMMAND]... [--reviewer LOGIN]... [--ignore-check NAME]... [--no-ignore-checks] [--sandbox-checks=BOOL] [--coderabbit=BOOL] [--coderabbit-deep=BOOL] [--coderabbit-verify=BOOL] [--model M] [--max-check-fixes N] [--minor-threshold N] [--max-tokens N] [--max-duration D] [--spend-tokens N] [--spend-reviews N]` | changes a repo's settings (and binds/clears ambiguous account binding with `--account`) in `orchestrator.json`; each list given takes the place of the one there |
| `repo verify NAME [--off] [--provider P] [--mode M] [--platform ios\|android\|web] [--app-id ID] [--url U] [--device D] [--mcp-server S] [--build CMD]... [--install CMD]... [--start CMD]... [--ready-check CMD]... [--teardown CMD]... [--record-video=BOOL] [--strict-deviations=BOOL] [--max-verify-fixes N] [--timeout D] [--model M]` | shows or configures per-repo `ui_verify` target settings in `orchestrator.json` (`--off` clears them) ([uiverify](/modules/uiverify.md), [repoconfig](/modules/repoconfig.md)) |
| `repo infer NAME` | re-inspects a repo's root files on GitHub at its base branch and replaces its `setup` and `checks` in `orchestrator.json`, keeping every other setting ([repoconfig](/modules/repoconfig.md)) |
| `repo issues NAME on\|off` | takes a repo's GitHub issues as tickets, or stops, keeping it, off, so the issues it took go on |
| `repo coderabbit NAME on\|off` | turns local CodeRabbit CLI review and Ready-for-Review `@coderabbitai review` comment/wait on, or off (when verified changes open as drafts for you); target repos configure CodeRabbit-side `auto_review` manually (typically with draft auto-reviews off): existing positive review evidence on the head (including from Ready `auto_review` or a repo that left draft auto-reviews on) is recognized so `agy-sdlc` skips a duplicate ask, while manual `@coderabbitai review` comments still review later unreviewed heads regardless of automatic-review settings; holds from the next run ([repoconfig](/modules/repoconfig.md)) |
| `repo coderabbit-deep NAME on\|off` | turns CodeRabbit CLI `--deep` on (default) or off for a repo's single-pass local CLI review while keeping `--fresh`; refuses changes while CodeRabbit review is off ([repoconfig](/modules/repoconfig.md)) |
| `repo coderabbit-verify NAME on\|off` | turns PR-comment-only CodeRabbit Verify on or off for a repo: posts `@coderabbitai verify` at most once per medium/high-risk Ready pull request (skipping low-risk and untriaged adopted PRs) without blocking Step 2 reviewer handoff while CodeRabbit-side Verify setup remains manual per project; it holds from the next run ([repoconfig](/modules/repoconfig.md)) |
| `repo sync [--account ID] [--refresh]` | syncs repositories across all configured accounts (or one account with `--account`) into `orchestrator.json`, preserving existing bindings, marking newly colliding repos unbound/`off: true`/`ambiguous: true`, and with `--refresh` drops token-mode cached listings first ([repoconfig](/modules/repoconfig.md)) |
| `app set [--max-rounds N] [--cap-label LABEL] [--review-bot BOT]...` | changes the shared GitHub defaults in `github-app.json` |
| `jira set\|test [--site URL] [--email E] [--project KEY]... [--cloud-id ID]` | tests Jira's details with Jira, and with `set` saves them; the token comes from a hidden prompt or standard input |
| `jira on\|off` | takes Jira's tickets, or stops, keeping every setting and the token; the tickets it took go on |
| `teams set\|test\|on\|off` | tests a Microsoft Teams Workflows webhook URL, and with `set` saves it; the URL comes from a hidden prompt or standard input, and `on` or `off` turns posting on or off while keeping the URL ([notify](/modules/notify.md)) |
| `model list` | says how a ticket's model is chosen, its default, its plan model, its hydrator model, its verify model and its rules, then lists the models agy can run |
| `model set [--default M] [--plan M] [--hydrator M] [--verify M] [--rule "KIND RISK repo:NAME = M"]... [--no-rules]` | changes the default, the plan model, the hydrator model, the verify model, the rules, or any of them, as the page's Agent models form does; a step or task run from then on is chosen so ([orchestrate](/workflows/orchestrate.md)) |
| `model pick ID M\|auto` | picks a model for one ticket's runs from the next one, or with `auto` lets the rules choose again, as the record's page does: at once with the orchestrator stopped, or as a request it takes up between passes while it runs |
| `schedule list\|set\|on\|off\|run\|remove` | lists, adds, updates, enables, pauses, runs or removes scheduled prompts in `orchestrator.json`; `schedule run ID` goes as a request while `serve` runs ([orchestrate](/workflows/orchestrate.md)) |
| `edit app\|account ID\|orchestrator` | opens a config in `$VISUAL`, `$EDITOR` or `vi`, and saves it once the orchestrator would load it |
| `agy-rules [--write] [--work DIR] [--agy-settings FILE]` | lists the rules agy needs, and with `--write` adds those its settings lack |
| `hydrator status\|set [--max-file-mb N] [--max-total-mb N] [--max-files N] [--max-tokens N]` / `hydrator mcp sync\|status\|set [--tool SERVER/TOOL]... [--no-tools]` | shows or configures ticket context hydrator attachment limits, live MCP turn token ceiling (`max_tokens`), and opt-in exact `server/tool` MCP allowlists in `orchestrator.json`, or syncs/inspects `hydrator-mcp.json` |
| `verifier status\|set [--mcp-server S] [--tool T]... [--default-tools] [--record-video=BOOL] [--default-mode gate\|advisory\|off] [--max-video-mb N] [--max-screenshot-mb N] [--max-screenshots N] [--timeout D]` | shows or configures global UI verification MCP driver settings, default mode, video recording, and media/timeout limits in `orchestrator.json` ([uiverify](/modules/uiverify.md)) |
| `notify [on\|off]` | sends a test notification, or with `on` or `off` turns macOS notifications on or off |
| `login [--account ID] [--token]` / `logout [--account ID]` / `whoami [--account ID]` | logs an account in to GitHub through its App or with a personal access token, forgets its login here, or says whose it is (`--account` required when 2+ accounts exist) |
| `doctor [--work DIR] [--agy-settings FILE]` | checks everything, says how to fix each failure, and exits 1 while any remain |
| `start [serve's flags]` | runs `serve --page` under launchd and opens the page; on a Mac |
| `stop` | stops the job, and keeps it from starting at the next login, as the page's **Stop** does |
| `page [--print]` | opens the page, or prints its link |
| `pause [ID]` / `resume` | with no ID, holds every pass and task globally until `resume` (**Pause orchestrator** / **Resume orchestrator**); with `ID`, pauses an active `found`/`triaged`/`queued`/`fixing` record into `waiting` (keeping `AGY`, plan, and checkpoint intact, and handing a fix round's pull request to you): at once with the orchestrator stopped, or as a request it takes up between passes while it runs |
| `serve [--every D] [--shared-user] [--concurrency N] [--page ADDR] [--work DIR] [--sandbox=false] [--keep-checkout] [--worker-socket PATH --group G]` | passes until stopped, every `D` or the config's `every` |
| `tick` | one pass, with the orchestrator stopped |
| `list [--all]` | active records in the task table (`merged`, `closed` and `declined` hidden with a count footer unless `--all` is passed) |
| `usage` | prints what the work used, as the page's **Usage** does: the last 7 and 30 days and all time, by model, by repo and by stage, tracked ticket/record outcomes and activity, and deduplicated pull request totals and activity ([usage](/modules/usage.md)) |
| `show ID` | prints what a record's last worker run left, as its page's **What its last run left** does: how it ended and why, the agent's summary, its last round's checks with the end of a failing one's log (or the end of the agent's step log when no check failed), the review's findings, and the patch, with where the whole patch is ([page](/modules/page.md)) |
| `approve --id ID` / `retry --id ID [--continue\|--reset]` | approves a record's plan, retries a stopped record cleanly keeping the approved plan (or restarts declined/pre-execution work from `found`), resumes a `waiting` record from its saved patch and plan with `--continue`, or wipes plan, discussion and triage back to `found` with `--reset`: at once with the orchestrator stopped, or as a request it takes up between passes while it runs |
| `adopt OWNER/REPO#N\|URL\|ID` / `drop ID` | takes over an open pull request on GitHub, reconnects a dropped record, or disconnects an open pull request (`PR > 0`) into `dropped` (cancelling any queued/running fix round and keeping the pull request, branch, JSON record, and `AGY` label intact for `adopt`; refusing `PR == 0` with a pointer to `cancel`): at once with the orchestrator stopped, or as a request it takes up between passes while it runs ([orchestrate](/workflows/orchestrate.md)) |
| `cancel ID` | aborts a non-final, non-`dropped` pre-PR record (`PR == 0`), removing its `AGY` or `repo:<repo>` label at the ticket source, cancelling any queued/running work, clearing local outputs via `ClearReset` once settled, and closing the record (`"cancelled by the owner"`; refusing records with an open PR and pointing to `drop`): at once with the orchestrator stopped, or as a request it takes up between passes while it runs ([orchestrate](/workflows/orchestrate.md)) |
| `version` | says which build this is: its release, commit and Go version |

**`agy-worker`.** Every command takes `--work`, `--state`, `--outputs`,
`--app`, and `--owner-login`, and `run` and `serve` take `--sandbox` too ([CLI](/modules/cli.md)):

| Command | What it does |
|---|---|
| `run --task FILE [--shared-user] [--keep-checkout]` | runs one task: the clone, agy, the checks and the review. Exits `0` when ready, `2` when it needs a person, `3` when unreviewed, `1` on failure |
| `publish --task FILE [--account ID] [--orchestrator FILE]` | publishes a verified result in the bound account's name: the pull request, or a fix round's push and replies |
| `resolve --repo NAME --pr N [--sync] [--account ID] [--orchestrator FILE]` | plans a fix round or base sync from a pull request's review using the repo's bound account, or hands it off at the cap |
| `serve [--queue DIR \| --connect SOCKET --owner-login FILE] [--shared-user] [--keep-checkout] [--concurrency N] [--idle D] [--once]` | takes tasks from the orchestrator's queue, up to `--concurrency` (3 by default, 1..8) in parallel, until stopped |
| `version` | says which build this is |
