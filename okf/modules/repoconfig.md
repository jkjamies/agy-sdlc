---
type: Platform-Package
title: repoconfig
description: What the framework knows about each target repo, in ~/.agy-sdlc/repos by default, covering setup, checks, reviewers, instruction files, protected paths and how they match.
tags: [config, repos, protected-paths, checks]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/repoconfig
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T01:00:00Z }
---

# repoconfig

Everything the framework knows about a target repo lives in its repo
config, `<name>.json` in the configs folder, so the repo itself never
changes. The folder is `~/.agy-sdlc/repos` unless `--config` names
another, and `init` makes it; this repository's `config/repos/` holds the
example, `kodalitywasm.json`. The name must
match `^[a-z0-9][a-z0-9-]{0,63}$` and the file's own `name`. An unknown key is
refused, so a misspelled budget field can't fall back to the default
unnoticed. `Parse` reads a config's JSON as `Load` reads its file, for a
change checked before it is written.

`agy-orchestrator repo add OWNER/REPO` writes a first config from what
GitHub says of the repository, and `repo set` and `edit repo NAME` change
one, as the page's setup does ([Running it](/tooling/operations.md)).

| Field | Meaning |
|---|---|
| `clone_url` | where to clone from; it also names the GitHub owner and repo. It holds no password, nor a user over http, which can be a token: git reaches the repo with the SSH agent, and the URL appears in messages |
| `base_branch` | the default branch |
| `env` | added to the environment of setup, the checks and the agent, such as telemetry switches |
| `setup` | commands run once after checkout, as argv lists |
| `checks` | named commands run in order after every round, each with a `timeout`; the first failure stops the rest |
| `checks[].agent_may_run` | marks the fast checks the agent may run itself. These must match the agent's command allowlist exactly, and must work inside `agy --sandbox` |
| `instruction_files` | the repo's agent instructions, pointed at in the brief when present |
| `protected_paths` | paths the agent must never change |
| `blocking_severities` | the CodeRabbit severities that fail a review |
| `coderabbit_off` | turns the CodeRabbit CLI review off. A change that passes its checks then goes up unreviewed, as a draft for the owner, and the agent never asks CodeRabbit for a review ([run](/workflows/run.md)). On unless set: then a clean review readies a change for review, and one that fails to run or to finish leaves a draft for the owner. `agy-orchestrator repo coderabbit NAME on\|off`, `--coderabbit=BOOL` on `repo set` and `repo add`, and the setup page's switch change it, all writing it one way, which leaves the field out when the review is on ([CLI](/modules/cli.md)) |
| `reviewers` | who is asked to review the agent's pull requests once they go ready: logins, a managed user's such as `octocat_acme` among them, or `org/team` for a team of the repository's own organization, since GitHub finds a team there by its slug alone. The owner is left out, since the pull requests are in their name and GitHub won't ask a pull request's author to review it. With nobody listed, nobody is asked, and the owner hears through a notification ([publish](/workflows/publish.md)). A thread a reviewer listed by login starts, a teammate's, counts once the owner or CodeRabbit backs it ([resolve](/workflows/resolve.md)) |
| `ignore_checks` | checks of the agent's pull requests, by name, in any case, that a draft doesn't wait for: one that is flaky or slow, or that isn't the change's to pass. Each is a line of at most 200 characters. `repo set NAME --ignore-check NAME`, once per check, sets them in place of those there, and `--no-ignore-checks` clears them ([resolve](/workflows/resolve.md)) |
| `model` | the repo's own agy model, which its tickets' runs use unless the owner picked one for the ticket or a rule chose one by its triage ([orchestrate](/workflows/orchestrate.md)). A model's name, starting with a letter or a digit, so agy can't read it as a flag |
| `sandbox_checks` | runs setup and the checks inside macOS's Seatbelt sandbox, where they can't read the owner's secrets themselves ([seatbelt](/modules/seatbelt.md)). Off unless set, since a build that needs what it denies fails under it. Where there is no Seatbelt, a run of the repo fails rather than run them bare |
| `budget` | the [task budget](/modules/task.md) the orchestrator gives each task for this repo: `max_fix_rounds`, `max_tokens`, `max_reviews`, `agent_timeout` and `max_duration`, each taking the task's default when left out. It is checked like a task's, and holds no model, which is `model`'s |
| `spend` | what one ticket may use over all its runs, its first change, retries and every fix round of its pull request: `max_tokens`, 10,000,000 by default and 10,000 to 200,000,000, and `max_reviews`, 15 by default and 1 to 60. About five runs at the default budget, and at least one run's `budget`, which it couldn't otherwise stop in time ([orchestrate](/workflows/orchestrate.md)) |

## Protected paths

The effective set is the configured paths, plus the instruction files, plus
`.coderabbit.yaml` and `.coderabbit.yml` in every repo.
- **Instruction files:** the agent is told to follow them, and in a fix round
  it reads them from its own pull request, so editing one would let it give
  its later rounds instructions.
- **CodeRabbit's config:** the CLI reads it from the working tree, so an agent
  that could edit it could tune the review of its own change.

| Pattern | Matches |
|---|---|
| `dir/` | everything under `dir` |
| `**/name` | `name` in any directory |
| anything else | that exact path |

Matching ignores case. macOS file systems usually do, so `.CodeRabbit.yaml`
is `.coderabbit.yaml` to anything that opens it there, even when the change
was made on a case-sensitive machine.

## The pilot's config

`config/repos/kodalitywasm.json`:
- **Setup:** `npm ci`.
- **Checks:** `check`, `build`, `okf`, `a11y` and `focus`, of which only
  `okf` may run inside agy. The Vite-based `check` and `build` need to write
  `node_modules/.vite`, which agy's sandbox forbids.
- **Protected:** `.github/`, `.agents/`, CodeRabbit's config, every
  `CODEOWNERS`, and Claude's settings and hooks.
- **Budget:** the defaults, written out: 2 fix rounds, 2,000,000 tokens, 3
  reviews, 20 minutes an agent turn and 2 hours a run.
- **Blocking:** CodeRabbit's critical and major findings.
