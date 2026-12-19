# agy-sdlc

A repo-agnostic framework that connects ticket sources (GitHub Issues and
Jira), scheduled prompts, and adopted pull requests to GitHub repositories.
- **When it runs:** for a ticket assigned to its owner and labeled `AGY`, for a
  scheduled prompt (`once`, `1h`, `3h`, `6h`, `12h`, `daily` or `weekly`) in
  `orchestrator.json`, or when the owner adopts an open pull request on GitHub
  (`adopt`).
- **What it does:** hydrates ticket context (native comments/links/attachments
  plus opt-in read-only MCP tools), routes and plans the work in a read-only
  checkout (with interactive grill-me open questions and `/replan` discussion
  before coding), runs [Antigravity](https://antigravity.google) (`agy`) inside
  bounded parallel worker slots (`slot-1`..`slot-8`), and verifies changes with
  the target repo's own checks plus risk-tiered local CodeRabbit CLI review
  (0 passes on low-risk PR tasks and PR fix rounds; at most 1 fresh pass + 1
  post-review fix turn on medium/high-risk, untriaged, or branch-only tasks).
  Changes with `coderabbit_off`, a failed review, bypassed blocking CLI
  findings, or edits to review-held paths open as held `needs-human` drafts for
  the owner.
- **What it delivers:** a pull request in the owner's name, opened through a
  GitHub App (or an opt-in fine-grained personal access token in
  `auth_mode: "token"`) and marked as the agent's work—or, for a branch-only
  schedule (`pr: false`), a verified commit pushed directly to
  `agy/sched-<id>`. Pull requests follow a **two-step promotion**: Draft waits
  for CI checks and Gate A base sync with zero CodeRabbit PR usage, Step 1
  marks it Ready for Review, Ready requests `@coderabbitai review` (and
  risk-gated once-per-PR `@coderabbitai verify` when enabled), and Step 2
  requests human reviewers and notifies the owner. Review threads, failing CI
  checks, unedited top-level owner comments, and base-branch conflicts/syncs
  drive fix rounds (with verified 2-parent base merges and checkpoint
  continuations) up to a cap before handing off to `needs-human`. Each run has
  check-fix, token, and wall-clock budgets, and each ticket caps cumulative
  tokens and reviews across all its runs. The owner hears of each milestone
  through macOS notifications and optional Microsoft Teams channel threads.

Target repos stay unchanged. Everything the framework knows about a repo comes
from the GitHub App installation (or fine-grained PAT in `token` mode) and
optional per-repo settings in `~/.agy-sdlc/orchestrator.json` on the Mac that
runs it.

| Part | Job | Read |
| --- | --- | --- |
| Orchestrator | Polls GitHub Issues and Jira, evaluates wake-aware scheduled prompts, runs async `ModelPool` routing/hydration/triage/grill-me planning, adopts/drops/pauses/cancels work, hands tasks to worker slots, publishes, links tickets, notifies via macOS/Teams, and drives review rounds | [orchestrate](okf/workflows/orchestrate.md) |
| Worker | Clones through hardened bare repo copies into isolated slots, applies resume checkpoints or 3-way merges, lets `agy` edit, runs repo checks and risk-tiered local CLI review, and packages a verified patch | [run](okf/workflows/run.md) |
| Publisher | Independently re-verifies patches, 2-parent merges, two-tier protected/review-held paths, symlinks, and credentials; opens draft pull requests, pushes `no_pr` branch commits, or pushes fixes and answers threads, CI checks, and owner comments | [publish](okf/workflows/publish.md) |
| Resolver | Drives two-step Draft→Ready→Reviewer Handoff promotion (spending zero CodeRabbit PR usage on drafts), and turns review threads, failing CI checks, unedited top-level owner comments, and base-branch conflicts/syncs into fix rounds or `needs-human` handoffs | [resolve](okf/workflows/resolve.md) |

## Quick start

```sh
gh release download --repo jkjamies/agy-sdlc --pattern install.sh
sh install.sh                                # installs both binaries into ~/.local/bin, checked against SHA256SUMS
# or from this checkout: go build -o ~/.local/bin/ ./cmd/...

agy-orchestrator init --client-id ID --owner LOGIN   # once: folders, App config (or --token for fine-grained PAT) and orchestrator config
agy-orchestrator login                       # once: log in to GitHub (device flow, or --token for PAT mode)
agy-orchestrator repo issues REPO on         # take GitHub issues for a repo the App/PAT can access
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
agy's permissions, CodeRabbit, the GitHub App/PAT and login, and directories.
[Running it](okf/tooling/operations.md) is the day-to-day runbook: first-time
setup, `serve` and `start`, what waits on you, where the files live, and what
to do when something is wrong.

## Knowledge

The framework's knowledge, for people and agents alike, lives in the
[`okf/`](okf/index.md) bundle, in the Open Knowledge Format v0.2.
[`AGENTS.md`](AGENTS.md) is the entry point for coding agents. Start with
[what this is](okf/orientation/what-this-is.md),
[how work flows](okf/orientation/how-work-flows.md), and
[security](okf/standards/security.md). Where the build stands is in
[`ROADMAP.md`](ROADMAP.md).

```text
cmd/agy-orchestrator/  init, repo, app, jira, teams, schedule, edit, agy-rules, hydrator, notify, doctor, start, stop, page, pause, resume, tick, serve, list, show, usage, adopt, drop, cancel, retry, approve, model, login, logout, whoami, version
cmd/agy-worker/        run, publish, resolve, serve, version
internal/              8 layer-isolated package trees (documented in okf/modules/ and okf/tooling/)
tools/covercheck/      per-OS ratcheting coverage floor gate (coverage.json)
scripts/               install.sh (release installer) and scripts/okf/ (standalone OKF v0.2 validator)
examples/tasks/        hand-written tasks
okf/                   the knowledge bundle
```

## Security

The threat model and trust boundaries are documented in
[okf/standards/security.md](okf/standards/security.md). To report a security
vulnerability privately, see [SECURITY.md](SECURITY.md).

## License

MIT — see [LICENSE](LICENSE).
