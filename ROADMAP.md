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

## In review

- **One login file for every orchestrator command:** #14. `login`, `logout`
  and `whoami` read `--github-login`, while the rest acted with the App
  config's `login`.

  A pull request merges once CI is green and the CodeRabbit CLI review is
  clean, and then after CodeRabbit's GitHub summary, or 30 minutes without
  one. The wait stands in for the summary alone.

## Next

- **3d-3, a live test on KodalityWasm in the owner's name,** fix round
  included. It is the first live run of:
  - CodeRabbit taking the owner's `@coderabbitai review` on a draft;
  - marking a draft ready with the owner's login;
  - telling the agent's replies from the owner's review.
- **Waiting out the CodeRabbit CLI's rate limit.** A review the CLI refuses
  as rate-limited, which it marks recoverable and says how long to wait,
  fails the run today, and the retry repeats the whole agy run. Live on
  KodalityWasm #55, a wait of 8 seconds cost a run. The worker should wait,
  within the run's time budget, and review again.
- **Easy setup for an enterprise Mac:**
  - `doctor`, which checks the whole setup and says how to fix it;
  - `init`, which writes the configs and asks for secrets with hidden input;
  - `start`, which runs both processes, with launchd;
  - scoped Jira tokens;
  - a "picked up" comment on the ticket;
  - deleting a run's checkout when the run ends, since publishing reads only
    the patch and logs, and the run's state once its ticket's pull request
    is merged or closed. Today each checkout, about 230 MB for KodalityWasm,
    stays until the same ticket runs again.
- **A local dashboard:** a page on `127.0.0.1` showing the task table, each
  ticket's history and pull request, and what waits on the owner, with
  `retry` and `approve` as actions guarded against cross-site requests.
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
- Cloud backends behind the same interfaces: Firestore, Pub/Sub and Cloud
  Storage, tested against their emulators.
- The nightly maintenance job: launchd locally, Cloud Scheduler in the cloud.

## Waiting on the owner

- **The `agent-runner` macOS user and its group,** with agy and CodeRabbit
  signed in as that user.
- **Cloud backends:** the emulator images and the dependencies they bring.
- **The nightly job:** what it runs, and when.
- **KodalityWasm:** approvals on `main`, and removing agy's git rule. The
  labels exist since the live test.
- **The App's old private key:** nothing uses it now. Delete
  `~/.agy-sdlc/secrets/github-app.pem` from the Mac, and revoke it on the
  App's page.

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
