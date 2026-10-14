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

## In review

- **3d-2, acting on GitHub as the owner instead of as the App:** #13.
  - Everything on GitHub goes through the owner's login, and the App never
    acts as itself, so no App key is needed anywhere.
  - The agent's work is marked as its own: a banner and the
    `agent-authored` label on each pull request, the App's bot as the
    commits' author, and a hidden marker that tells its comments from the
    owner's.
  - Reviewers come from the repo config, since GitHub won't ask a pull
    request's author.
  - The owner hears through macOS notifications, since GitHub doesn't tell
    people about their own actions.

  A step merges on green CI, a clean CodeRabbit CLI review, and CodeRabbit's
  GitHub summary, or 30 minutes without one.

## Next

- **3d-3, a live test on KodalityWasm in the owner's name,** fix round
  included. It is the first live run of:
  - CodeRabbit taking the owner's `@coderabbitai review` on a draft;
  - marking a draft ready with the owner's login;
  - telling the agent's replies from the owner's review.
- **Easy setup for an enterprise Mac:**
  - `doctor`, which checks the whole setup and says how to fix it;
  - `init`, which writes the configs and asks for secrets with hidden input;
  - `start`, which runs both processes, with launchd;
  - scoped Jira tokens;
  - a "picked up" comment on the ticket.
- **A local dashboard:** a page on `127.0.0.1` showing the task table, each
  ticket's history and pull request, and what waits on the owner, with
  `retry` and `approve` as actions guarded against cross-site requests.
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
