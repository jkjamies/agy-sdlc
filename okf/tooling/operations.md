---
type: Tooling
title: Running it
description: The day-to-day runbook for the framework on the owner's Mac, covering first-time setup, what a company Mac changes, the two ways to run the orchestrator, what waits on the owner and how to answer it, where its files live, what to do when something is wrong, updating and uninstalling it, and what to turn on later.
tags: [operations, runbook, setup, launchd, troubleshooting]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T02:16:00Z }
---

# Running it

This is the runbook: what to type, in what order, and what to do when
something needs you. It links to the concepts that explain each part, and
repeats only what you need at the keyboard. Everything here runs as you, on
one Mac, the setup the framework is piloted on
([Machine setup](/tooling/machine-setup.md)).

Every command runs from any folder. The repo configs are in
`~/.agy-sdlc/repos` unless `--config` names others, and `start` records the
absolute paths it was given, so the job it installs finds them too.

## Before the first run

[Machine setup](/tooling/machine-setup.md) covers what the Mac needs once:
- **gh,** GitHub's CLI, signed in as someone who can read this repository,
  to install from a release;
- **agy,** installed and signed in, with the rules `agy-rules --write` adds;
- **the CodeRabbit CLI,** installed and signed in, unless every repo turns
  CodeRabbit off: a review that can't run leaves each change a draft for
  you, and `doctor` fails to say so;
- **git access** to each target repo, over SSH, and each repo's toolchain,
  such as Node 22 for KodalityWasm;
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
agy-orchestrator repo add OWNER/REPO       # once per target repo
agy-orchestrator jira set --site https://yourcompany.atlassian.net --email YOU --project KEY=REPO
agy-orchestrator agy-rules --write
agy-orchestrator doctor
agy-orchestrator start --shared-user
```

Replace `CLIENT_ID` with the App's client ID and `YOUR_LOGIN` with your
GitHub login before you run `init`: the username your GitHub profile shows,
without an `@`. A managed user's, on GitHub Enterprise Cloud, ends in an
underscore and the enterprise's short code, as `octocat_acme` does.

1. **`init`** makes the folders under `~/.agy-sdlc`, mode 700, `repos`
   among them. It writes the first App config, and an orchestrator config
   with no ticket sources yet, keeping any already there. It checks every
   answer before it writes anything, and refuses a work root from which agy
   could reach what the orchestrator trusts.
2. **`login`** shows a code to enter at `github.com/login/device`, and saves
   your login, which renews itself ([githubauth](/modules/githubauth.md)).
   Enter only a code you started yourself.
3. **`repo add OWNER/REPO`** writes a repo config to `~/.agy-sdlc/repos`
   for a repository the App is installed on
   ([repoconfig](/modules/repoconfig.md)). It asks GitHub, as you, where to
   clone it from and its default branch, and tells its toolchain from the
   files at its root:
   - Node, by `package.json`: setup installs with the lockfile's package
     manager, and the checks are its `lint`, `typecheck`, `check`, `test`
     and `build` scripts, where it has them;
   - Go, by `go.mod`: `go vet ./...` and `go test ./...`;
   - Gradle, by `gradlew`: `./gradlew check`;
   - Swift, by `Package.swift`: `swift build` and `swift test`.

   `--preset` picks one instead, and each `--check NAME=COMMAND` gives a
   check in the preset's place, its command's words split at spaces. A
   repository whose toolchain is none of these needs them. Every new
   config points the agent at `AGENTS.md`, `CLAUDE.md` and `GEMINI.md`
   where they exist, and protects `.github/`, `CODEOWNERS` and the folders
   agents and editors read their settings from. It prints the config:
   **make its checks what the repo's CI runs.** `--issues` takes its GitHub
   issues as tickets too; a repo whose tickets are in Jira needs none.
4. **`jira set`**, if your tickets are in Jira, tests the details with
   Jira, then saves the token to `~/.agy-sdlc/secrets/jira-token`, mode
   600, and the rest to the orchestrator config. It asks for the token
   without showing it, or reads it from standard input, as from
   `pbpaste | agy-orchestrator jira set ...`; it is never a flag, which any
   user's `ps` would show. Each `--project` is a line as the page's Jira
   form takes it: `KEY=repo`, `KEY=repo,repo` for a project of several,
   and `KEY/Component=repo`. A project named takes the place of the one
   saved, with the rest kept, and `KEY=` stops taking one. A token with
   scopes needs `--cloud-id`.
   `jira test` tests the same, saving nothing, and a setting left out keeps
   the one saved.
5. **`agy-rules --write`** adds to `permissions.allow` of
   `~/.gemini/antigravity-cli/settings.json` the rules agy needs: to write
   in the work root, and to run the checks a repo config lets it run. It
   keeps everything else there, and the file as it was beside it, as
   `settings.json.agy-sdlc.bak`. Without `--write`, it lists them. A rule
   there holds for every agy session of yours, not only the framework's,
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
| the App's client ID, owner or commit author | `app set --client-id ID --owner LOGIN --commit-author bot\|owner` | GitHub, **The App's settings** |
| a repo's base branch, clone URL, setup, checks, reviewers, sandbox or model | `repo set NAME --base main --check "test=npm test"` | Repos, **Edit its config** |
| which of a repo's pull requests' checks a draft doesn't wait for, such as a flaky one | `repo set NAME --ignore-check "e2e"`, or `--no-ignore-checks` | Repos, **Edit its config** |
| a new repo | `repo add OWNER/REPO` | **The repositories the App is installed on**, **Add it** |
| a repo's GitHub issues as tickets | `repo issues NAME on` or `off` | Repos, **Take its GitHub issues** |
| the CodeRabbit CLI review of a repo's changes | `repo coderabbit NAME on` or `off`, or `--coderabbit=false` on `repo set` or `repo add` | Repos, **Turn CodeRabbit off** |
| how each ticket's model is chosen: the default and the rules | `model set --default M --rule "feature high = M"` | Agent models, **Save** |
| one ticket's model | `model pick ID M`, or `auto` | the record's page, **Use it from the next run** |
| Jira | `jira set` | Jira, **Test and save** |
| Jira's tickets taken, or not | `jira on` or `off` | Jira, **Stop taking Jira tickets** |
| anything else in a file | `edit app`, `edit orchestrator` or `edit repo NAME` | **The config files** |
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
App's client ID or owner needs `login` again.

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
     author, `app set --commit-author owner`, or choose it in the page's
     **The App's settings**.
   - Where GitHub isn't at `github.com`, set `web` and `api` with
     `edit app` ([app](/modules/app.md)).
5. **The work repos' configs, kept out of this repository.** They live in
   `~/.agy-sdlc/repos` by default, outside any checkout. Don't put them in
   a checkout's `config/repos/`: that is agy-sdlc's own repository, so a
   config there could be committed and pushed with the company's repo
   names and commands in it.
   - Add each with `repo add OWNER/REPO`, or **Add it** on the page, then
     make its setup and checks what the repo's CI runs, with `repo set` or
     `edit repo NAME`.
6. **Jira Cloud:** an API token with scopes, and the site's cloud ID, as
   [Machine setup](/tooling/machine-setup.md) says. `jira set --cloud-id`,
   or the page's Jira form, tests both before it saves anything.
   - **A project that spans repos,** such as Android, iOS and a backend,
     names them all: `--project MOB=android-app,ios-app,backend`, or that
     line on the page, with `--project MOB/Android=android-app` for each
     component your team uses.
     Each ticket then names its repo, with a `repo:ios-app` label or one of
     those components. One that names none waits, with a note saying how,
     and starts on the next pass once it names one.
   - **A change across repos** is one ticket per repo, such as a sub-task
     each, so each becomes its own pull request.
7. **A proxy,** where the network needs one: set `HTTPS_PROXY` and
   `NO_PROXY` in the terminal you run `start` from, and the job gets them,
   unless the address holds a user name or password.
8. **A first run you can watch:** `serve --shared-user` in a terminal, on
   one ticket of one repo. Once that pull request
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
- **of a repo it takes tickets for:** on GitHub an issue of a repo whose
  issues are tickets (`repo issues NAME on`), and on Jira a ticket of a
  project the config maps (`jira set --project`);
- **for one repo,** in a Jira project of several:
  - a `repo:<name>` label with a repo config's name, such as
    `repo:kodalitywasm`, in any case, which wins over any components;
  - else a component the project maps, when those it maps all name one
    repo.

  A ticket with two `repo:` labels, or one naming a repo outside the
  project, or else components of two repos, or nothing at all, waits with
  a comment saying how, and starts on the next pass once it names one. A
  change across repos is a ticket per repo, such as a sub-task each, which
  you can order: label the next once the last one's pull request merges.

The ticket is the agent's brief, with the plan when there is one: its
title and description. The agent sees that and the repo's checkout, and
nothing else, so name what it can't find there, such as the exact version
to bump to.

**The page.** `agy-orchestrator page` opens it in your browser, while the
orchestrator runs ([page](/modules/page.md)). It shows what needs you, what
is working and queued, the open pull requests, what is done, and each
record's history, and refreshes every 30 seconds. Its **Usage** sums what
the work used: runs, tokens, reviews and time, the last 7 and 30 days by
model and by repo, and all time. A record's **What its
last run left** shows how its last run ended and why, its checks, with the
end of a failing one's log, the review's findings and the patch. Its link carries a key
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
| "waits for your approval" | a plan waits in `approval`, quoted in a request on the ticket. Approval is on by default with `models` ([orchestrate](/workflows/orchestrate.md)) | approve: a new comment on the ticket saying `/approve` and nothing else, or **Approve** on the page. To change the plan, edit the ticket: it is planned and asked again |
| "needs you", before a pull request | the record is `waiting`, with a note on the ticket saying why: runs failed 3 times, a budget ran out, or triage or planning kept failing | see why on the record's **What its last run left**, or with `show ID`: its checks, the end of a failing one's log, the review's findings and the patch. Fix the cause, then **Retry** on the page, which starts it over |
| a declined ticket: a note on the ticket, and the record under Done on the page, with no notification | triage judged it not workable, and said why | edit the ticket and **Retry**, or leave it |
| "needs you", on a pull request | handed off: labeled `needs-human`, assigned to you, with a comment that says why, such as a conflict with its base, and lists the threads and checks left to you ([resolve](/workflows/resolve.md)) | review it on GitHub. A new review of yours starts the fix rounds again and takes the label off. Or finish it yourself |
| "needs you", with no CodeRabbit review | the change passed its checks, but no CodeRabbit review covers it: the repo turns CodeRabbit off, or the review failed, as with the CLI missing, signed out or rate-limited. It is a draft, handed to you, which stays one until you make it ready | review it yourself, and make it ready when it is. If the review failed, fix the CLI, which `doctor` checks, so later changes get it |
| "is ready for review" | CodeRabbit has had its say on the draft, its checks have finished, or run for an hour, and it went ready, and the repo's reviewers were asked | review and merge it yourself: the agent never merges |
| "Nothing is taking tasks", on the page and in a notification | tasks have waited 5 minutes with none running. Most often the orchestrator started without `--shared-user`, so it runs none, and no `agy-worker serve` takes them; with two users, the worker isn't running. A task a crashed worker left claimed counts as none running | on a single-user Mac, start it again with `agy-orchestrator start --shared-user`, whose worker puts a left task back as it starts; with two users, start the worker or read its log |

**Holding the work.** `agy-orchestrator pause` stops every pass and every
task from starting, until `agy-orchestrator resume`, across restarts. A pass
or a task running when you pause finishes. The page has both buttons.

**At the command line:**
- `agy-orchestrator list` prints every record: its ID, state, pull request,
  when it last changed, and why.
- `agy-orchestrator show KW-12` prints what the record's last run left, as
  its page does, with the patch last. It only reads, so it runs while the
  orchestrator does.
- `agy-orchestrator whoami` says whose the GitHub login is, renewing it first
  if it is due, and when the token renews and the login ends.
- `agy-orchestrator approve --id KW-12`, `retry --id KW-12`,
  `model pick KW-12 M` and `cancel KW-12` do what the page's buttons do. With the orchestrator
  running, each goes to it as a request, which it takes up between passes,
  as it does the page's buttons, since they change a record a pass may be
  changing, and each prints what came of it. With it stopped, they apply
  at once.
- `agy-orchestrator tick` runs one pass and exits, with the orchestrator
  stopped. It is for trying things.

## Where things live

| Path | What | Safe to delete |
|---|---|---|
| `~/.agy-sdlc/github-app.json` | the App config: client ID, owner, review bots ([app](/modules/app.md)) | no |
| `~/.agy-sdlc/orchestrator.json` | the orchestrator config: ticket sources, interval, models, approval | no |
| `~/.agy-sdlc/repos/` | the repo configs, one JSON file per target repo ([repoconfig](/modules/repoconfig.md)) | no |
| `~/.agy-sdlc/secrets/` | your GitHub login, `github-user.json`, the Jira token, and any webhook secrets, each mode 600 | no; `logout` forgets the login |
| `~/.agy-sdlc/orchestrator/` | the orchestrator's own state: the task table in `table/`, publish records, each pull request's resolver state, locks, the page's link while it runs, and in `requests/` what the CLI asks of it while it runs, each request gone once answered | no |
| `~/.agy-sdlc/queue/` | the tasks waiting, claimed and done, and `paused` while the work is paused ([queue](/modules/queue.md)) | no |
| `~/.agy-sdlc/state/` | the worker's state: each run's outputs in `<task>/out/`, its result, patch and logs; agy's report schemas; locks | no; publishing reads the outputs, and a pass clears a record's `prune_days`, 14, after it finishes ([orchestrate](/workflows/orchestrate.md)) |
| `~/.agy-sdlc/state/copies/` | a copy of each repo kept between runs, so a run fetches only what changed ([gitx](/modules/gitx.md)) | yes, while no task runs: the next run clones afresh |
| `~/.agy-sdlc/work/` | each run's checkout, the one place agy may write, removed once its result is written | leftovers, yes, while no task runs; the worker clears a crashed run's as it starts |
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
  Free plan. A run waits out a refusal for its rate limit, up to 3 times and
  within the run's time, and a refusal spends none of its reviews
  ([run](/workflows/run.md)).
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
take fails `doctor`, `start` and `serve` alike, each saying what to write
instead, and the [log](/log.md) names every such change. A Jira project
written as a repo's name alone is one: `"KW": "kodalitywasm"` must now be
`"KW": {"repos": ["kodalitywasm"]}` ([Machine setup](/tooling/machine-setup.md)).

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
| repo configs in the checkout's `config/repos/` | the configs your sources name, the shipped `kodalitywasm.json` perhaps among them | copy each config your sources name into `~/.agy-sdlc/repos`, the default now |
| `mkdir ~/.agy-sdlc/repos`, `chmod 700` | the folder the installed tool reads by default | keep it |
| `init`, `login` | the App and orchestrator configs, the folders and your login in `~/.agy-sdlc` | keep them: the installed tool reads the same files, so neither needs running again |
| `doctor` | nothing | nothing |
| `start --shared-user` | a background job that runs the checkout's binary | stop it with that binary, then start it with the installed one |

In this order, from the checkout:

```sh
./bin/agy-orchestrator stop        # the old job, with the binary that started it
gh release download --repo jkjamies/agy-sdlc --pattern install.sh
sh install.sh                      # installs into ~/.local/bin
mkdir -p ~/.agy-sdlc/repos && chmod 700 ~/.agy-sdlc/repos
cp config/repos/NAME.json ~/.agy-sdlc/repos/   # each config your sources name, kodalitywasm.json too if you use it
agy-orchestrator doctor            # from ~/.local/bin, which must be on your PATH
agy-orchestrator start --shared-user
rm -r bin                          # once start has switched the job
```

**Stop the job before you delete the old build.** Its job file names that
binary, so with the binary gone it fails at every login. `doctor` checks
which binary the job runs: it warns while the job runs another one, and
fails once that binary is gone. `start`, with the installed binary,
switches the job either way. If you passed `--config` before, pass it
again, or move those configs into `~/.agy-sdlc/repos` as above.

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
   the copies of each repo, and the secrets saved there. Copy `repos/` first
   if you may set up again. What the agent made on GitHub and Jira stays:
   pull requests, their `agy/` branches, labels and comments. Remove too
   anything you put elsewhere with flags such as `--config` or `--work`, and
   any secret file a config names outside it.
4. **The binaries** are where `install.sh` put them, `~/.local/bin` unless
   `AGY_SDLC_BIN` named another folder, or in a checkout's `bin/`.
5. **agy's permissions,** by hand: from `permissions.allow` in
   `~/.gemini/antigravity-cli/settings.json`, remove the rules
   `agy-rules` lists, which `agy-rules --write` added. They are a
   `write_file(…)` for the work root, `~/.agy-sdlc/work` unless `--work`
   named another, and a `command(regex:^…$)` for each check agy may run.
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
| `init [--client-id ID --owner LOGIN] [--work DIR]` | makes the folders and the first configs, keeping what is there, and prints agy's rules |
| `repo add OWNER/REPO [--name NAME] [--preset auto\|node\|go\|gradle\|swift\|none] [--check NAME=COMMAND]... [--issues] [--coderabbit=BOOL]` | writes a repo config for a repository the App is installed on, from what GitHub says of it |
| `repo set NAME [--base B] [--clone-url U] [--setup COMMAND]... [--check NAME=COMMAND]... [--reviewer LOGIN]... [--ignore-check NAME]... [--no-ignore-checks] [--sandbox-checks=BOOL] [--coderabbit=BOOL] [--model M]` | changes a repo config's settings; each list given takes the place of the one there |
| `repo issues NAME on\|off` | takes a repo config's GitHub issues as tickets, or stops, keeping it, off, so the issues it took go on |
| `repo coderabbit NAME on\|off` | turns the CodeRabbit CLI review of a repo's changes on, or off, when those that pass their checks go up as drafts for you; it holds from the next run ([repoconfig](/modules/repoconfig.md)) |
| `app set [--client-id ID] [--owner LOGIN] [--commit-author bot\|owner]` | changes the App config, or writes the first |
| `jira set\|test [--site URL] [--email E] [--project KEY=REPO[,REPO]]... [--cloud-id ID]` | tests Jira's details with Jira, and with `set` saves them; the token comes from a hidden prompt or standard input |
| `jira on\|off` | takes Jira's tickets, or stops, keeping every setting and the token; the tickets it took go on |
| `model list` | says how a ticket's model is chosen, its default and its rules, then lists the models agy can run |
| `model set [--default M] [--rule "KIND RISK repo:NAME = M"]... [--no-rules]` | changes the default, the rules, or both, as the page's Agent models form does; a task queued from then on is chosen so ([orchestrate](/workflows/orchestrate.md)) |
| `model pick ID M\|auto` | picks a model for one ticket's runs from the next one, or with `auto` lets the rules choose again, as the record's page does: at once with the orchestrator stopped, or as a request it takes up between passes while it runs |
| `edit app\|orchestrator\|repo NAME` | opens a config in `$VISUAL`, `$EDITOR` or `vi`, and saves it once the orchestrator would load it |
| `agy-rules [--write] [--work DIR] [--agy-settings FILE]` | lists the rules agy needs, and with `--write` adds those its settings lack |
| `notify` | sends a test notification |
| `login` / `logout` / `whoami` | logs you in to GitHub through the App, forgets the login here, or says whose it is |
| `doctor [--work DIR] [--agy-settings FILE]` | checks everything, says how to fix each failure, and exits 1 while any remain |
| `start [serve's flags]` | runs `serve --page` under launchd and opens the page; on a Mac |
| `stop` | stops the job, and keeps it from starting at the next login, as the page's **Stop** does |
| `page [--print]` | opens the page, or prints its link |
| `pause` / `resume` | holds every pass and task, or lets them go |
| `serve [--every D] [--shared-user] [--page ADDR] [--work DIR] [--sandbox=false] [--keep-checkout] [--worker-socket PATH --group G]` | passes until stopped, every `D` or the config's `every` |
| `tick` | one pass, with the orchestrator stopped |
| `list` | the task table |
| `usage` | prints what the work used, as the page's **Usage** does: the last 7 and 30 days, by model and by repo, and all time ([usage](/modules/usage.md)) |
| `show ID` | prints what a record's last run left, as its page's **What its last run left** does: how it ended and why, the agent's summary, its last round's checks with the end of a failing one's log, the review's findings, and the patch, with where the whole patch is ([page](/modules/page.md)) |
| `approve --id ID` / `retry --id ID` | approves a record's plan, or starts a stopped record over: at once with the orchestrator stopped, or as a request it takes up between passes while it runs |
| `cancel ID` | cancels the task a record has queued or running, as the record's **Cancel its task** does: one waiting leaves the queue, and a running one stops within seconds. The record then waits for you, not counted as a failure, and a fix round's pull request is handed to you ([orchestrate](/workflows/orchestrate.md)) |
| `version` | says which build this is: its release, commit and Go version |

**`agy-worker`.** Every command takes `--config`, `--work`, `--state` and
`--app`, and `run` and `serve` take `--sandbox` too ([CLI](/modules/cli.md)):

| Command | What it does |
|---|---|
| `run --task FILE [--shared-user] [--keep-checkout]` | runs one task: the clone, agy, the checks and the review. Exits 0 when ready, 2 when it needs a person, 1 on failure |
| `publish --task FILE` | publishes a verified result in your name: the pull request, or a fix round's push and replies |
| `resolve --repo NAME --pr N` | plans a fix round from a pull request's review, or hands it off at the cap |
| `serve [--queue DIR \| --connect SOCKET --owner-login FILE] [--shared-user] [--idle D] [--once]` | takes tasks from the orchestrator's queue, one at a time, until stopped |
| `version` | says which build this is |
