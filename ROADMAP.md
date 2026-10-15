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

## In review

- **One program on a single-user Mac,** which the owner decided: #18.
  - `agy-orchestrator serve --shared-user` runs the tasks itself, in its
    own process, through the worker's loop, now shared as
    [`internal/worker`](okf/modules/worker.md). It takes the worker's
    opt-in and warning, and the worker's lock, so the two never serve one
    queue at once.
  - Each pass wakes the worker, and each report starts a pass sooner.
  - The separate worker stays for a second user, or for an orchestrator in
    the cloud.
  - `AGENTS.md`, [Security](okf/standards/security.md) and
    [How work flows](okf/orientation/how-work-flows.md) say when the
    orchestrator runs agent code.

  The CodeRabbit CLI review is still to run, on the owner's Mac.
- **Easy setup, its engine: `init` and `doctor`:** #21, the first part of
  the page below.
  - `init` checks every answer, then makes the folders private, writes the
    first App and orchestrator configs from its flags, keeping what is
    there, and lists the permissions agy needs. It refuses a work root
    from which agy could write what the orchestrator trusts.
  - `doctor` checks, each with how to fix it:
    - the programs, the work root, the folders, the configs, and the
      login, with GitHub;
    - each repo's remote and tools;
    - agy's permissions against the work root and the repos'
      `agent_may_run` checks, failing any rule that lets agy run git, a
      shell or anything at all;
    - Jira, the models and the webhooks where configured.
  - An independent review's findings are fixed. Among them, `gitx.Reach`
    no longer reads the config of a repository around it, and a repo config
    can't hold a token in its clone URL.

  Built on #18. The CodeRabbit CLI review is still to run, on the owner's
  Mac.
- **Easy setup, its page and `start`:** #22, the status half of the page
  below.
  - `agy-orchestrator start` runs `serve` under launchd, as the owner's
    agent, with the page, and opens it; `stop` stops it, and `page` opens
    the page again.
  - The page shows what waits on the owner, what is working and queued,
    the open pull requests, what is done, and each record's history.
    Approve, retry, pause and resume are actions on it; approve and retry
    run between passes.
  - `pause` and `resume`, as commands too, hold every pass and task.
  - Only this machine, and only the page's link, open it: a loopback
    address, a random key in every path, made afresh each run, its own
    address as the Host, actions as POSTs from the page, and no scripts.

  Built on #21. That it runs under real launchd is for the owner's Mac, as
  is the CodeRabbit CLI review.
- **Easy setup, its setup half on the page:** #23.
  - GitHub sign-in through the device flow, the code shown on the page.
  - Jira's site, email, API token and projects, tested on Jira before
    anything is saved; the token to its file, mode 600, and never shown
    back.
  - Each repo config's checks and reviewers, and which repos' issues are
    tickets; the repositories the App is installed on, with a first config
    for each one no config names.
  - A test notification, and every check `doctor` makes, with how to fix
    each.
  - Saving keeps every other setting, and refuses a config `serve` wouldn't
    take; what the page saves holds from the next pass, since the ticket
    sources are now read on every pass. Under launchd, Restart makes a
    setting changed by hand take effect.

  Built on #22. The CodeRabbit CLI review is still to run, on the owner's
  Mac.

- **Scoped Jira tokens, and a "picked up" comment:** #24.
  - A Jira API token with scopes works: with the site's `cloud_id` in the
    config, or on the page's Jira form, requests go through Atlassian's
    gateway, which such a token needs, while tickets still link to the
    site. Machine setup names the scopes.
  - When the agent starts a ticket's work, the ticket hears it, with its
    pull request to follow; again when a retry starts it over.
    `"picked_up": false` turns it off.

  An independent review's findings are fixed. Among them, the page and
  the doctor check that a cloud ID is the site's own before the token goes
  to the gateway.

  Built on #23. Neither is tested against real Jira yet. The CodeRabbit
  CLI review is still to run, on the owner's Mac.

## Next

- **The rest of easy setup:** `start` running the worker too where it is a
  user of its own, once that user exists.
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
- A run stopped before it reports, as when `serve` stops, counts nothing
  toward its ticket's spend cap: the next run clears its result first.
- A record waiting on a pull request that GitHub no longer shows, as when
  its repository is deleted or the owner loses access to it, fails on every
  pass, and nobody is told.
- Enterprise cutover: an org-owned App, a company GCP project, agy through
  Gemini Enterprise, CodeRabbit seats, Jira automation and the mobile
  toolchain.
