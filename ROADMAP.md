# Roadmap

Where the build stands: what is built, what is in review, what comes next,
and what waits on the owner. How anything works is in the
[knowledge bundle](okf/index.md), whose concepts describe the code as it is
and track no status, so status lives here instead. Each step's pull request
updates this file.

## Built

| Step | What | Pull request |
|---|---|---|
| 1 | The run contract, repo configs, the agy and CodeRabbit adapters, and `agy-worker run` | #1 |
| 2 | `publish` and `resolve`, acting as the GitHub App | #2 |
| 3a | The orchestrator, the GitHub Issues and Jira sources, the store, the queue and polling | #3 |
| 3b | Triage and planning with ADK, Ollama locally, and the owner's approval | #4 |
| 3c-2 | Signed GitHub and Jira webhooks, to start a pass sooner | #6 |

## In review

| Step | What | Pull request |
|---|---|---|
| 3c-1 | The worker as a user of its own, reaching the queue over the orchestrator's Unix socket | #7 |
| 3c | The agent's pull requests open as drafts and go ready once CodeRabbit has had its say | #8 |
| 3c-3 | Per-task caps on tokens and CodeRabbit reviews | #9 |

Each merges on green CI and a clean CodeRabbit CLI review.

## Next

- A spend cap per pull request, over all its fix rounds, as the playbook
  pairs with the round cap, and a wall-clock cap per task.
- Cloud backends behind the same interfaces: Firestore, Pub/Sub and Cloud
  Storage, tested against their emulators.
- The nightly maintenance job: launchd locally, Cloud Scheduler in the cloud.
- An end-to-end run of the draft flow on the pilot, KodalityWasm. It is also
  the first live test of marking a draft ready, and of whether CodeRabbit
  takes a review request from a bot.

## Waiting on the owner

- **CodeRabbit's CLI:** since 2026-10-13 it fails to start any review for
  this account, which holds every merge. The lead is its usage-based review
  setting, which is on without a seat assigned.
- **The `agent-runner` macOS user and its group,** with agy and CodeRabbit
  signed in as that user.
- **Cloud backends:** the emulator images and the dependencies they bring.
- **The nightly job:** what it runs, and when.
- **KodalityWasm:** the `AGY` and `needs-human` labels, approvals on `main`,
  and removing agy's git rule.

## Known gaps

- On CodeRabbit's Free plan its GitHub reviews of private repositories are
  summaries without threads. The CLI review before each push is the one that
  can block a change.
- Enterprise cutover: an org-owned App, a company GCP project, agy through
  Gemini Enterprise, CodeRabbit seats, Jira automation and the mobile
  toolchain.
