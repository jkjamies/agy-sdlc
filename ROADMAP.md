# Roadmap

Where the build stands: what is built, what is in review, what comes next,
and what waits on the owner. How anything works is in the
[knowledge bundle](okf/index.md), whose concepts describe the code as it is
and track no status, so status lives here instead. Each step's pull request
updates this file.

## Built

| Step | What | Merged as |
|---|---|---|
| 1 | The run contract, repo configs, the agy and CodeRabbit adapters, and `agy-worker run` | `59bc27a` |
| 2 | `publish` and `resolve`, acting as the GitHub App | `e70290f` |
| 3a | The orchestrator, the GitHub Issues and Jira sources, the store, the queue and polling | `2870d94` |
| 3b | Triage and planning with ADK, Ollama locally, and the owner's approval | `5b85770` |
| 3c-1 | The worker as a user of its own, reaching the queue over the orchestrator's Unix socket | `8e56142` |
| 3c-2 | Signed GitHub and Jira webhooks, to start a pass sooner | `8e2be5e` |
| 3c-3 | Per-run caps on tokens and CodeRabbit reviews | `23421d0` |
| 3c, drafts | The agent's pull requests open as drafts, ask CodeRabbit to review each head, and go ready once it has had its say | `4b486c7` |
| 3c-4 | A spend cap per ticket, over all its runs: retries and every fix round of its pull request | `4468bab` |
| 3c-5 | A wall-clock cap per run | `bc6f62a` |
| 3c-6 | A pull request that can't be read for a day goes to a person | `3c12163` |
| 3c, review | Fixes from a review of the whole system: a limit on the clone, a publish record bound to one run, and a pull request a failing publish opened kept on its ticket | `e9c6599` |
| 3d-1 | Logging in to GitHub as yourself, through the App, with the device flow | `41e0fd6` |
| 3d-2 | Acting on GitHub as the owner instead of as the App, with the agent's work marked as its own, reviewers from the repo config, and macOS notifications | `4db62db` |
| 3d, fix | One login file for every orchestrator command | `e89de8b` |
| 3d-3 | The live test in the owner's name on KodalityWasm, #55 to #56: CodeRabbit reviewed on the agent's request, the draft went ready, and a fix round landed and was told apart from the owner's review | a live test |
| 3d, fixes | From the live test: a refused CLI review waited out, each run's checkout cleared, and notifications that open the pull request | `185b509` |
| 3e | How fix rounds answer review threads: a verdict on each thread, answered on it; whose comments count; and a visible tag on the agent's comments | `73db429` |
| One program | On a single-user Mac, `agy-orchestrator serve --shared-user` runs the tasks itself, through the worker's loop, now `internal/worker` | `d59bb1c` |
| Repo copies | A bare, shallow copy of each repo kept between runs, which each run fetches through and never trusts | `4e710e3` |
| Seatbelt | A repo config's `sandbox_checks` runs its setup and checks under Seatbelt, denied the owner's secrets: a bar, not a wall. Off by default | `c016484` |
| Setup's engine | `init` and `doctor`: the folders, the first configs, agy's permissions, and every check with how to fix it | `7036063` |
| Setup's page and `start` | `start` runs `serve` under launchd with a page on this machine alone: what waits on the owner, what is working, the pull requests and each record's history, with approve, retry, pause and resume | `c063648` |
| Setup on the page | GitHub sign-in, Jira tested before it is saved, the repos and which are tickets, a test notification and every doctor check, on the page | `a8005e5` |
| Scoped Jira tokens | A Jira API token with scopes, through Atlassian's gateway, and a "picked up" comment on the ticket. Neither is tested against real Jira yet | `05a9335` |
| Runbook | "Running it", the day-to-day runbook, with what a company Mac changes | `1bd6815` |
| No sign-offs | The agent never adds a verification, approval or sign-off in anyone's name | `985da12` |
| The page's look | Dark first and accessible, with no scripts, as the owner approved in a mockup | `d69c60f` |
| Jira across repos | A Jira project of several repos, each ticket routed by a `repo:` label or a component, never by a guess | `65adb9e` |
| The CLI tool | Releases of this repository, installed with `gh` and checked against `SHA256SUMS`, with `version` on both binaries and the repo configs in `~/.agy-sdlc/repos` | `0a53eef` |
| Clean breaks | One shape for each config and record, with nothing kept for data from before a change | `16718d9` |
| Setup fixes | A kept Jira token shows as saved, and a setup action that fails says why on setup itself | `f841e13` |
| Managed users' logins | `init --owner`, the App config's `owner` and a repo config's `reviewers` take an enterprise's managed users' logins, such as `octocat_acme` | `af44a3e` |
| The page's buttons | Every action on the page was refused, since under `no-referrer` a browser posts with `Origin: null`; the page now sends a referrer to its own origin alone | `b0ee6ac` |
| Setup from the CLI or the page | `repo add`, `repo set`, `repo issues`, `app set`, `jira set`, `edit`, `agy-rules --write` and `notify`, each matched on the page, every write checked as the orchestrator loads it | `79a613b` |
| The page's buttons, again | The page's HTML set `no-referrer` in a `<meta>`, which a browser takes in the header's place; it is gone, and the tests read the policy a browser applies | `e3efba2` |
| Sources on and off | GitHub's issues under each repo and Jira's tickets in Jira's panel, on and off apart; a source turned off takes no new tickets and serves those it took | `c63a022` |
| Quality gates | CI's `lint`, `test`, `race` and `build` jobs, all required on `main`; the page's forms in Chrome; a coverage gate whose floors, per system, only rise; layering and lint rules; and tests where coverage was thin | `ef60ab6` |
| Google's Go Style Guide | The guide as the module's style, 33 of its rules as lint tests that name its sections, and the code changed to pass them | `dacad79` |
| Each run's model and tokens | The model agy resolved each run's name to, through its `/model`, in the result, on the record's page and in the pull request's body, and the tokens by kind, for each round in the result and each run on the page | `3552565` |
| No dead stop for a missing review | A repo config's `coderabbit_off`, set by `repo coderabbit` or the page's switch; with the review on, one that fails to run or to finish leaves the change, which passed its checks, `unreviewed`, a draft held for the owner. `doctor` checks the CLI is signed in where a repo uses it | `7f0fba9` |

## In review

- **Follow-ups to a missing review,** the owner's finds: an unreviewed
  draft's ticket is linked at once, an unreviewed fix that names no patch
  is refused, and `repo set` and `repo add` take `--coderabbit`: #43.

## Next

In the owner's order, set on 2026-10-16 after a round of ideas. Each item
earns its place by how often its trouble comes and what it costs when it
does, and adds as little as it can. Two ideas were set aside, under Known
gaps.

- **A fix round whose branch moved is planned again.** When someone pushes
  to the agent's pull request, or updates its branch on GitHub, while a fix
  round runs, the round's push is refused, as it must be. That refusal is
  retried like an outage of GitHub's, 10 times, and the pull request then
  goes to the owner with the round lost. A moved branch should drop the
  round and plan it again on the new head, as a run that finds the branch
  moved before it starts already does. *Why first:* it is a bug, and a
  common event sets it off.
- **Choosing each ticket's model,** the owner's ask. A model fixed in a
  config is too blunt: the choice should follow the task, and be easy to
  change. Most specific first:
  - a person's pick for one ticket, approving or retrying it on another
    model, on the page or with the CLI;
  - rules by triage's verdict, such as a stronger model for a high-risk
    feature and Flash for docs, in the orchestrator config, which a repo
    config can set for itself;
  - a default in the orchestrator config, in place of the worker's
    built-in `gemini-3.8-flash-high`, set on the page or with the CLI from
    what `agy models` lists.

  The page then says why each run's model was chosen, beside the model it
  ran on. agy's own default never decides a run, since the worker always
  names one.
- **What a run left, on the page and with `show`,** the owner's ask. For a
  record that waits on the owner or failed: the reason and the agent's
  summary, each check's result with the end of a failing one's log, the
  review's findings, and the patch. All of it is the agent's or its code's,
  so it shows as text, escaped, cut to a size, with whatever looks like a
  credential withheld. A worker of its own user adds the end of a failing
  check's log to what it hands over.
- **CI failures start fix rounds,** the owner's ask. The head's check runs
  and statuses are read with the pull request, and a failing one is
  answered as a thread is: fixed, with the check's name and its output's
  summary fenced as untrusted, or judged not this change's doing. A repo
  config can name checks to ignore, for flaky or unrelated ones, and a
  check still running holds a draft from going ready. *Why:* the worker's
  checks run on a Mac, and CI often on Linux, or checks the Mac can't run.
  It waits on the App reading checks and commit statuses.
- **Pull requests that fall behind or conflict,** the owner's ask. Behind
  its base, where the repository requires branches to be current, the
  agent asks GitHub to update the branch: a merge, never a rewrite. In
  conflict, it goes to the owner, who resolves it.
- **Cancelling a task,** on the page and with `agy-orchestrator cancel`,
  the owner's ask. A queued task leaves the queue; a running one's run is
  cancelled, its agent and checks with it, and reports rather than going
  back to start over. The record then waits for the owner, not counted as
  a failure. `retry` and `approve` need the orchestrator stopped, and
  stopping it puts a running task back in the queue, so the CLI reaches a
  running orchestrator through a request it picks up, which they can use
  too.
- **A usage summary, on the page and with `usage`,** the owner's ask: runs,
  rounds, tokens in, out, thinking and cache reads, CodeRabbit reviews, and
  time, the agent's, the checks' and the reviews'. The last 7 and 30 days,
  by model and by repo, come from the runs each record keeps. All time
  comes from a running total each record keeps, which only grows and which
  pruning never touches, counted from the day it ships.
- **Pruning,** the owner's ask: the files of records merged, closed or
  declined more than 14 days ago, which the orchestrator config can
  change, and the checkouts crashed runs left. A crashed run's checkout is
  about 230 MB for KodalityWasm. The records stay, so a finished ticket
  never starts again.
- **A Stop button on the page,** so the terminal is needed only to start.
- **The rest of easy setup:** `start` running the worker too where it is a
  user of its own, once that user exists.
- **A menu-bar icon,** if the owner wants status at a glance: idle,
  working or needs you, with a short list and a way to open the page. A
  native app or a Go menu-bar library is outside the standard-library rule,
  so it waits on the owner. It sits on top of the page; notifications cover
  "needs you" meanwhile.
- **One ticket across several repos:** a ticket that fans out to a pull
  request in each repo it needs. Until then, a change across repos is one
  ticket each, such as sub-tasks.
- **Smaller options, when they're wanted:**
  - history and tags in the clone, for a repo whose checks need them, as
    `git merge-base` against `main` or a version taken from tags does. One
    commit stays the default: history shows the agent whatever it holds,
    old secrets among them, and a fix round's clone holds only its branch;
  - a severity floor per repo for CodeRabbit's threads: fixed at or above
    it, answered "left as is" below. By default every thread counts.
  - with `sandbox_checks`, denying the checks the repo copies in
    `copies/` as well, which would close the copies' remaining race for
    sandboxed checks.
- **In the cloud:** the orchestrator on Cloud Run, with Firestore, Pub/Sub
  and Cloud Storage behind the same interfaces and tested against their
  emulators, and a worker on each engineer's Mac, since agy runs on each
  person's own sign-in.
  - Holding the App's private key in Secret Manager there, the orchestrator
    could post the agent's comments as the App's bot. Pull requests and the
    request for CodeRabbit's review stay in each person's name, since
    CodeRabbit ignores bots.
  - **Antigravity's remote agy,** when it ships, still on each person's
    sign-in: a second way to run the edit step, from the brief to a patch
    the worker applies and verifies as now.
- The nightly maintenance job: launchd locally, Cloud Scheduler in the cloud.

## Waiting on the owner

- **The `agent-runner` macOS user and its group,** with agy and CodeRabbit
  signed in as that user.
- **Cloud backends:** the emulator images and the dependencies they bring.
- **The nightly job:** what it runs, and when.
- **KodalityWasm:** approvals on `main`. The labels exist since the live
  test.
- **The App reading checks and commit statuses,** for CI failures to start
  fix rounds: Checks and Commit statuses, read, in the App's settings, and
  each installation's approval of them.

## Known gaps

- On CodeRabbit's Free plan its GitHub reviews of private repositories are
  summaries without threads. The CLI review before each push is the one that
  can block a change.
- The agent can't appear on GitHub as itself. Its work is in the owner's
  name, with the App's badge and the agent's marks, until agents can have
  identities of their own.
- A run stopped before it reports, as when `serve` stops, counts nothing
  toward its ticket's spend cap: the next run clears its result first.
- A record waiting on a pull request that GitHub no longer shows, as when
  its repository is deleted or the owner loses access to it, fails on every
  pass, and nobody is told.
- Enterprise cutover: an org-owned App, a company GCP project, agy through
  Gemini Enterprise, CodeRabbit seats, Jira automation and the mobile
  toolchain.
- One agent runs at a time on a machine, by design: agy may write anywhere
  in the work root, so two at once could write into each other's
  checkouts. Running tasks side by side waits on confining each run's agy
  to its own checkout, and would mostly wait anyway on the CodeRabbit CLI's
  3 reviews an hour. Shared worktrees would loosen the isolation each
  task's own clone gives, so they aren't the way.
- Merge conflicts on the agent's pull requests are the owner's to resolve:
  the agent hands them over. Resolving them itself would take merge
  commits in the publisher, the base branch's history and a kind of task of
  its own, for what a handoff handles well.
