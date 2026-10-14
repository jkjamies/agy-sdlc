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
| 3c-4 | A spend cap per ticket, over all its runs: retries and every fix round of its pull request | #5 |

## In review

Nothing. A step merges on green CI and a clean CodeRabbit CLI review. While
the CLI can't start reviews, see below, it merges on green CI, an
independent review with no critical or major finding open, and CodeRabbit's
review on the pull request where it has one, and the CLI reviews what merged
that way once it is back.

## Next

- A wall-clock cap per run: each agy turn is capped, not the whole run.
- Cloud backends behind the same interfaces: Firestore, Pub/Sub and Cloud
  Storage, tested against their emulators.
- The nightly maintenance job: launchd locally, Cloud Scheduler in the cloud.
- An end-to-end run of the draft flow on the pilot, KodalityWasm. It is also
  the first live test of marking a draft ready, and of whether CodeRabbit
  takes a review request from a bot.

## Waiting on the owner

- **CodeRabbit's CLI:** since 2026-10-13 it fails to start any review for
  this account, so merges go on the interim gate above. The lead is its
  usage-based review setting, which is on without a seat assigned. Once it
  works, it owes a review of what merged on the interim gate: `8e56142`,
  `4b486c7` and `23421d0`, and whatever merges after them that way.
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
