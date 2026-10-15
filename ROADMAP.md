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

## In review

- **Fixes from the live test:** #15.
  - A review the CodeRabbit CLI refuses for its rate limit is waited out,
    within the run's time budget, instead of failing the run.
  - Each run's checkout goes once its result is written, with
    `--keep-checkout` to leave it.
  - With terminal-notifier installed, a click on a notification opens the
    pull request or the ticket.

  A pull request merges once CI is green and the CodeRabbit CLI review is
  clean, and then after CodeRabbit's GitHub summary, or 30 minutes without
  one. The wait stands in for the summary alone.

## Next

- **3e, how fix rounds answer review threads,** as the owner decided after
  the live test, where an unanswered declined thread handed the pull
  request back on every round:
  - **Each thread gets a verdict:**
    - valid: fixed, with a reply naming the fix and its commit, and resolved
      when a bot started the thread;
    - invalid: a reply saying why, and the work carries on;
    - needs a person, for a choice, a doubt whether it is valid, or what
      the agent can't do: it asks in the thread, lands the other fixes, and
      hands the pull request off.
  - **Whose comments count:** the owner's and CodeRabbit's always. A
    teammate's, from the repo config's reviewers, only once the owner
    replies in its thread, reacts to it with 👍 or ❤️, or CodeRabbit replies
    in it. In a thread the owner's word comes first, then CodeRabbit's;
    matters of taste are the owner's.
- **One program on a single-user Mac:** `agy-orchestrator serve` runs the
  tasks itself, and the separate worker stays for a second user, or for an
  orchestrator in the cloud with workers on each engineer's Mac.
- **Easy setup for an enterprise Mac, as a local page,** the owner's idea:
  `agy-orchestrator start` runs the orchestrator, and the worker where it is
  separate, under launchd, and opens a page on `127.0.0.1` for:
  - **setup:**
    - GitHub sign-in through the device flow, the code shown on the page;
    - Jira's site, email and API token, with a connection test;
    - the repos from those the App is installed on, with their checks and
      reviewers;
    - a test notification, so macOS asks its permission before a notice
      that matters (live, the first one was lost while macOS registered
      its sender);
    - every check `doctor` makes, with how to fix each;
  - **status:**
    - what is running and queued, each ticket's history and pull request,
      and what waits on the owner;
    - retry, approve and pause as actions.

  `doctor` and `init` are the engine underneath, and stay commands for
  scripts. The page keeps no database: it reads and writes the configs, the
  login, the token files and the task table in `~/.agy-sdlc`. Only this
  machine reaches it, with a random key in its link, and its actions are
  guarded against cross-site requests. Scoped Jira tokens, and a "picked
  up" comment on the ticket, come with it.
- **A copy of each repo kept between runs, for faster starts.** Every run
  clones afresh, which takes seconds for KodalityWasm but longer for a
  large repo. The copy is the framework's own, kept under `~/.agy-sdlc`,
  never the owner's checkout. Before each run:
  - if the copy is missing, clone it;
  - otherwise fetch, check out the base branch at its newest commit, or a
    fix round's pull request head, and throw away every change and
    untracked file an earlier run left, ignored files included;
  - then start the agent, as now.

  It must keep what the fresh clone guarantees today: the git directory
  stays where the agent can't write, every run starts from exactly the
  commit it names, protected paths are fingerprinted after the reset, and
  only one run at a time uses a copy.
- **Sandboxing the repo's checks on a single-user Mac,** with macOS's
  Seatbelt profiles: setup and the checks run the agent's code as the
  owner, so a profile would deny them the secrets folder, gh's config,
  `~/.ssh` and the keychain. It needs no second macOS user, which an
  enterprise Mac may not allow, and needs testing against real repos, since
  `npm ci` needs the network and parts of the home folder.
- **A menu-bar icon,** if the owner wants status at a glance: idle,
  working or needs you, with a short list and a way to open the page. A
  native app or a Go menu-bar library is outside the standard-library rule,
  so it waits on the owner. It sits on top of the page; notifications cover
  "needs you" meanwhile.
- **Smaller options, when they're wanted:**
  - keeping the agent's pull request current with `main` when GitHub says
    it is behind, by merging, never rewriting;
  - removing a ticket's run state, its outputs and logs, once its pull
    request is merged or closed, as each run's checkout already is;
  - a severity floor per repo for CodeRabbit's threads: fixed at or above
    it, answered "left as is" below. By default every thread counts.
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
- **agy's permissions,** the owner's own config: they still allow read-only
  `git` and `npm run check` and `npm run build`. The design allows no git,
  and only the checks repo configs mark `agent_may_run`, `npm run okf` for
  KodalityWasm.
- **CodeRabbit's learnings:** whether to set an approval delay, so a new
  learning, from anyone's reply or the agent's, waits for an admin.
- **A visible tag on the agent's comments,** such as "🤖 agy-sdlc agent:",
  beside the hidden marker and the App's badge: proposed, not decided.

## Known gaps

- On CodeRabbit's Free plan its GitHub reviews of private repositories are
  summaries without threads. The CLI review before each push is the one that
  can block a change.
- Pull requests the App's bot opened before 3d-2, such as KodalityWasm #54,
  aren't the agent's any more: the resolver leaves them alone, and their
  records wait until each is merged or closed by hand.
- The agent can't appear on GitHub as itself. Its work is in the owner's
  name, with the App's badge and the agent's marks, until agents can have
  identities of their own.
- A record waiting on a pull request that GitHub no longer shows, as when
  its repository is deleted or the owner loses access to it, fails on every
  pass, and nobody is told.
- Enterprise cutover: an org-owned App, a company GCP project, agy through
  Gemini Enterprise, CodeRabbit seats, Jira automation and the mobile
  toolchain.
