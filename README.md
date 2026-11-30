# agy-sdlc

A framework that connects ticket sources (GitHub Issues and Jira) to GitHub
repos.
- **When it runs:** for a ticket assigned to its owner and labeled `AGY`, for a
  scheduled prompt (`once`, `daily` or `weekly`) in `orchestrator.json`, or
  when the owner adopts an open pull request on GitHub (`adopt`).
- **What it does:** [Antigravity](https://antigravity.google) (`agy`) makes the
  change on a Mac, and the repo's own checks and a CodeRabbit review verify it.
  A repo can turn CodeRabbit off, and a review that fails doesn't stop the
  work: either way the change goes up as a draft for the owner, saying no
  review covers it.
- **What it delivers:** a pull request in the owner's name, opened through a
  GitHub App and marked as the agent's work (or, for a branch-only schedule
  with `pr: false`, an incremental verified commit pushed directly to
  `agy/sched-<id>`). A pull request opens as a draft, asks
  CodeRabbit to review it, and goes ready for review once CodeRabbit has had
  its say. Review threads on it become fix rounds, up to a cap, and then go
  to a person; the owner can also `drop` a pull request to pause automation on
  it and `adopt` it again later. Each run has a budget of tokens, CodeRabbit
  reviews and time, and each ticket a cap on the tokens and reviews of all its
  runs. The owner hears of each step through macOS notifications and an
  optional Microsoft Teams channel thread.

Target repos stay unchanged. Everything the framework knows about a repo comes
from the GitHub App installation and optional per-repo settings in
`~/.agy-sdlc/orchestrator.json` on the Mac that runs it.

| Part | Job | Read |
| --- | --- | --- |
| Worker | `agy` edits; the worker runs the checks and the review, and feeds failures back | [run](okf/workflows/run.md) |
| Publisher | Opens the pull request in the owner's name, or pushes a fix and answers its threads | [publish](okf/workflows/publish.md) |
| Resolver | Turns review threads into fix rounds, up to a cap, then hands off to `needs-human`; takes a draft out of draft once CodeRabbit has had its say | [resolve](okf/workflows/resolve.md) |
| Orchestrator | Polls GitHub Issues and Jira, evaluates wake-aware scheduled prompts, adopts or drops pull requests, hands tasks to the worker, publishes, links the ticket, and runs review rounds | [orchestrate](okf/workflows/orchestrate.md) |

## Quick start

```sh
gh release download --repo jkjamies/agy-sdlc --pattern install.sh
sh install.sh                                # installs both binaries into ~/.local/bin, checked against SHA256SUMS
# or from this checkout: go build -o ~/.local/bin/ ./cmd/...

agy-orchestrator init --client-id ID --owner LOGIN   # once: folders, the App config and the orchestrator's
agy-orchestrator login                       # once: log in to GitHub as yourself, through the App
agy-orchestrator repo issues REPO on         # take GitHub issues for a repo the App is installed on
agy-orchestrator jira set --site https://you.atlassian.net --email YOU --project KEY
                                             # or Jira, tested first
agy-orchestrator agy-rules --write           # the rules agy needs, in its settings
agy-orchestrator doctor                      # check everything, with how to fix what fails
agy-orchestrator start --shared-user         # on a Mac: runs under launchd and opens the page
agy-orchestrator serve --shared-user         # or in this terminal: finds tickets, runs the agent and drives the work

# or one step at a time, by hand:
agy-worker run --shared-user --task examples/tasks/agy-sdlc-doc-update.json
agy-worker publish --task examples/tasks/agy-sdlc-doc-update.json
agy-worker resolve --repo agy-sdlc --pr 51    # plans a fix round
```

The agent's checks run code it wrote, so nothing runs them as a user that
can read the owner's GitHub login unless `--shared-user` accepts that risk,
on a single-user machine. With the worker as a user of its own,
`agent-runner`, it is a program of its own too: `agy-orchestrator serve
--worker-socket` on one side, `agy-worker serve --connect` on the other.
[Machine setup](okf/tooling/machine-setup.md) covers what the machine needs:
agy's permissions, CodeRabbit, the GitHub App and the login.
[Running it](okf/tooling/operations.md) is the day-to-day runbook: first-time
setup, `serve` and `start`, what waits on you, where the files live, and what
to do when something is wrong.

## Knowledge

The framework's knowledge, for people and agents alike, lives in the
[`okf/`](okf/index.md) bundle, in the Open Knowledge Format v0.2.
[`AGENTS.md`](AGENTS.md) is the entry point for coding agents. Start with
[what this is](okf/orientation/what-this-is.md) and
[security](okf/standards/security.md). Where the build stands is in
[`ROADMAP.md`](ROADMAP.md).

```text
cmd/agy-orchestrator/  init, repo, app, jira, teams, model, schedule, edit, agy-rules, notify, login, logout, whoami, doctor, start, stop, page, pause, resume, serve, tick, list, usage, show, approve, retry, adopt, drop, cancel, version
cmd/agy-worker/        run, publish, resolve, serve, version
internal/              the packages, one concept each in okf/modules/
scripts/               install.sh, attached to every release
examples/tasks/        hand-written tasks
okf/                   the knowledge bundle
```
