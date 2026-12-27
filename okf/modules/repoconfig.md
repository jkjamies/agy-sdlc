---
type: Package
title: repoconfig
description: What the framework knows about each target repo, inferred from the GitHub App installation and optional per-repo settings in orchestrator.json, covering setup, checks, reviewers, instruction files, protected paths and how they match.
tags: [config, repos, protected-paths, checks]
resource: internal/platform/repoconfig
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:cursor, at: 2026-11-13T14:56:00Z }, { by: agent:antigravity, at: 2026-11-14T02:02:00Z }]
---

# repoconfig

Everything the framework knows about a target repo is inferred from the
GitHub App installation and optional per-repo settings in
`~/.agy-sdlc/orchestrator.json`, so the repo itself never changes. Each repo
config's name must match `^[a-z0-9][a-z0-9-]{0,63}$` (`ConfigName` derives it
from the repository's name). An unknown key is refused, so a misspelled budget
field can't fall back to the default unnoticed. `Parse` decodes and validates
raw JSON strictly (without calling `WithDefaults` first, so raw JSON omitting
`blocking_severities` fails `Parse`); `WithDefaults` fills in `instruction_files`
and `protected_paths` only when `nil` (so an explicit `[]` stays empty) and
`blocking_severities` when empty. Each queued
[task](/modules/task.md) carries the resolved `repo_config`, so the worker
needs no repo config directory on disk.

`app.Session.ResolveRepo` and `InspectRepo` discover a repository from the App's
installations (or a personal access token's repository listing) and infer its
`setup` and `checks` (`InferToolchain`) from its root toolchain files
(`package.json` and lockfile, `go.mod`, `gradlew`, `Package.swift`). On `login`,
`serve` startup and `repo sync [--refresh]`, the orchestrator syncs each
reachable repository into `orchestrator.json`'s `github` list (with `"off":
true` until enabled) while keeping existing settings, so reads and the Setup
page need no live GitHub calls: in `app` mode, `syncRepos` resolves `setup` and
`checks` eagerly (`ResolveInstalled`, up to 8 repositories in parallel) so
synced repositories immediately show their inferred checks and `agent_may_run`
rules; in `token` mode, where a token can reach thousands of repositories,
`syncRepos` writes only each repository's initial shell (`clone_url` and
`base_branch`), and `setup` and `checks` are inferred and saved when a
repository is starred, enabled for GitHub issues, configured (`repo set`,
`repo coderabbit`, `repo coderabbit-deep`, `repo coderabbit-verify` or Setup **Its settings**), or loaded for a task, schedule or
command (`loadRepo`). `doctor`, `agy-rules`, building each pass's ticket sources
and listing the repos for routing (`locateRepo`) read the entry alone, while
`agy-orchestrator repo infer NAME` and the Setup page's **Infer toolchain**
button re-inspect a repository's root files on GitHub and replace its `setup`
and `checks` in `orchestrator.json` whenever its toolchain changes (refusing if
`setup` or `checks` were edited concurrently while inspection ran). Per-repo entries in `github` hold
on/off switches (`off` for GitHub issues, `coderabbit_off` for CodeRabbit CLI
reviews, `coderabbit_deep_off` for omitting `--deep` on the local CLI review,
`coderabbit_verify` for PR-side CodeRabbit Verify, `sandbox_checks` for Seatbelt) and optional overrides (`repo set`,
`repo infer`, `repo issues`, `repo coderabbit`, `repo coderabbit-deep`, `repo coderabbit-verify`, `repo sync`, and the Setup page;
[Running it](/tooling/operations.md)).

| Field | Meaning |
|---|---|
| `clone_url` | where to clone from; it also names the GitHub owner and repo. `CredentialedURL` rejects `user:pass@` over any scheme (including `ssh://`) and any `user@` over `http://` or `https://`, since git reaches the repo with the SSH agent and URLs appear in messages |
| `base_branch` | the default branch (note: `custom_base` and `starred` live on `app.RepoOverride` in `orchestrator.json`—not on `repoconfig.Config`, where `Parse` rejects them—to distinguish explicit `repo set --base` overrides and starred repos from sync shells) |
| `env` | added to the environment of setup, the checks and the agent, such as telemetry switches |
| `setup` | commands run once after checkout, as argv lists |
| `checks` | optional named commands run in order after every round, each with a `timeout`; the first failure stops the rest. When no checks are inferred from root files and none are set, local checks are skipped; the CodeRabbit CLI review still runs unless `coderabbit_off` is set, and pull request checks run after publication |
| `checks[].agent_may_run` | marks the fast checks the agent may run itself. These must match the agent's command allowlist exactly, and must work inside `agy --sandbox` |
| `instruction_files` | the repo's agent instructions, pointed at in the brief when present and included in the review-held path set (`AllHeld`) unless overridden in `protected_paths` |
| `protected_paths` | hard-blocked paths the agent must never change (`.github/`, `.claude/`, `.gemini/`, `.cursor/`, and `.vscode/` by default) |
| `blocking_severities` | the review severities that fail a review |
| `review_provider` | selects the repository's automated code review backend: `"coderabbit"` (default when empty and `!coderabbit_off`: local CodeRabbit CLI + Ready PR `@coderabbitai review`), `"agy"` (separate read-only adversarial `agy` session + bounded 1-pass post-fix delta audit, with no CodeRabbit CLI or PR `@coderabbitai` calls), or `"off"` (no automated review; changes open as drafts). `EffectiveReviewProvider()` resolves the effective backend, and `Validate()` rejects invalid values or contradictory `review_provider: "coderabbit"` + `coderabbit_off: true`. Configured via `agy-orchestrator repo set NAME --review-provider coderabbit\|agy\|off` (mutually exclusive with `--coderabbit`) |
| `coderabbit_off` | legacy toggle that turns CodeRabbit review off (resolved to `review_provider: "off"` when `review_provider` is unset). A change that passes its checks then goes up unreviewed, as a draft for the owner, and the agent never posts `@coderabbitai review` or waits on CodeRabbit review ([run](/workflows/run.md), [resolve](/workflows/resolve.md)). On unless set: then a clean CLI review (or low-risk skip) lets the draft go ready once CI settles, and Ready posts `@coderabbitai review` on each unreviewed head before requesting human reviewers. Target repos configure CodeRabbit-side `auto_review` manually (typically with draft auto-reviews off): existing positive review evidence on the head (including from Ready `auto_review` or a repo that left draft auto-reviews on) is recognized by `agy-sdlc` so it skips a duplicate ask, while manual `@coderabbitai review` comments still review later unreviewed heads regardless of automatic-review settings. `agy-orchestrator repo coderabbit NAME on\|off`, `--coderabbit=BOOL` on `repo set`, and the setup page's **CodeRabbit review** switch change it, all writing it one way, which leaves the field out when the review is on ([CLI](/modules/cli.md)); turning review off preserves any saved `coderabbit_deep_off` preference |
| `coderabbit_deep_off` | omits `--deep` on the single local CLI review pass so it runs a standard diff-focused `--fresh --agent` review instead of CodeRabbit's full pull-request review policy ([validator](/modules/validator.md), [coderabbit](/modules/coderabbit.md)). Off unless set (`--deep` stays on by default). `agy-orchestrator repo coderabbit-deep NAME on\|off`, `--coderabbit-deep=BOOL` on `repo set`, and the setup page's **Deep review** switch inside **Its settings** change it—leaving the field out when on, refusing direct changes unless `EffectiveReviewProvider()` is `"coderabbit"` (evaluating `--review-provider`, `--coderabbit`, and `--coderabbit-deep` together against the resulting state in `repo set`), counting the repository as set up, and triggering lazy toolchain inference in `token` mode |
| `coderabbit_verify` | opt-in PR-comment-only per-repository toggle (off unless set) that posts `@coderabbitai verify` at most once per pull request on Ready for **`medium` or `high`** triage risk tickets (skipping `low`-risk and untriaged `adopt`ed PRs) when `coderabbitai[bot]` is in `review_bots`, independent of `coderabbit_off` and without blocking Step 2 reviewer handoff ([resolve](/workflows/resolve.md)). Worker runs never invoke `coderabbit verify` locally, and CodeRabbit-side Verify configuration (environment, user journeys, and keeping auto-verify manual/on-demand) is managed manually per project. `agy-orchestrator repo coderabbit-verify NAME on\|off`, `--coderabbit-verify=BOOL` on `repo set`, and the setup page's **CodeRabbit Verify** switch change it, all leaving the field out when off; enabling it counts the repository as set up and triggers lazy toolchain inference in `token` mode |
| `coderabbit_pr_off` | turns off Ready-for-Review `@coderabbitai review` comments and waiting while keeping local CodeRabbit CLI review enabled. Off unless set. `--coderabbit-pr=BOOL` on `repo set` changes it (leaving the field out when PR review is on) and counts the repository as set up |
| `coderabbit_min_severity` | optional severity floor for CodeRabbit pull request review threads (`"minor"`, `"major"`, or `"critical"`; empty means no floor so every actionable thread counts). Bot threads explicitly tagged below this floor and non-critical speculative `Question:` probes are skipped unless endorsed by the owner (`👍`, `❤️`, or a reply); untagged bot threads and human threads are never filtered. `--coderabbit-min-severity all\|minor\|major\|critical` on `repo set` changes it (`all` or empty clears the floor) and counts the repository as set up |
| `reviewers` | who `agy-sdlc` asks to review the agent's pull requests in Step 2 once Ready-phase CodeRabbit review and checks settle: logins, a managed user's such as `octocat_acme` among them, or `org/team` for a team of the repository's own organization, since GitHub finds a team there by its slug alone. The owner is left out, since the pull requests are in their name and GitHub won't ask a pull request's author to review it. With nobody listed, nobody is asked, and the owner hears through a notification ([publish](/workflows/publish.md)). (Note: Step 1 defers only `agy-sdlc`'s own configured `reviewers` request; if the repository's base branch defines `CODEOWNERS`, GitHub itself requests matching code owners upon Draft → Ready transition.) A thread a reviewer listed by login starts, a teammate's, counts once the owner or CodeRabbit backs it ([resolve](/workflows/resolve.md)) |
| `ignore_checks` | checks of the agent's pull requests, by name, in any case, that a draft doesn't wait for: one that is flaky or slow, or that isn't the change's to pass. Each is a line of at most 200 characters. `repo set NAME --ignore-check NAME`, once per check, sets them in place of those there, and `--no-ignore-checks` clears them ([resolve](/workflows/resolve.md)) |
| `model` | the repo's own agy model, which its tickets' runs use unless the owner picked one for the ticket or a rule chose one by its triage ([orchestrate](/workflows/orchestrate.md)). A model's name, starting with a letter or a digit, so agy can't read it as a flag |
| `sandbox_checks` | runs setup, checks, and UI verification/repro target commands (`build`, `install`, `start`, `ready_check`, `teardown`) inside macOS's Seatbelt sandbox, where they can't read the owner's secrets themselves ([seatbelt](/modules/seatbelt.md)). Off unless set, since a build that needs what it denies fails under it. Where there is no Seatbelt, a run of the repo fails rather than run them bare |
| `budget` | the [task budget](/modules/task.md) the orchestrator gives each task for this repo: `max_check_fixes` (5 by default, `DefaultCheckFixes`, and `MinCheckFixes`..`MaxCheckFixes`, 0 to 10; `MaxRounds()` returns `(CheckFixes() + 1) * 2` for the initial cycle plus the single post-review fix cycle), `minor_threshold` (3 by default, `DefaultMinorThreshold`, and `MinMinorThreshold`..`MaxMinorThreshold`, 0 to 10, where 0 disables minor-only local fix turns; blocking review rounds never piggyback unrelated minors), `max_tokens` (7,500,000 by default, `DefaultMaxTokens`, and `MinBudgetTokens`..`MaxBudgetTokens`, 10,000 to 75,000,000), `reset_context_tokens` (200,000 by default, `DefaultResetContextTokens`, via `ResetContext()`; 0 disables automatic between-round conversation resets, or `MinResetContextTokens`..`MaxResetContextTokens`, 25,000 to 1,000,000), `agent_timeout` (sliding per-turn inactivity timeout, `DefaultAgentTimeout` 20m, up to `MaxAgentTimeout` 2h) and `max_duration` (wall-clock ceiling for the run and each `agy` turn, 3 hours by default, `DefaultMaxDuration`, and `MinBudgetDuration`..`MaxBudgetDuration`, 10 minutes to 12 hours), each taking the task's default when left out. Local reviews are risk-tiered (`0` or `1` per run under `"coderabbit"`, and up to `2` under `"agy"` for Pass 1 plus the bounded post-fix delta audit) rather than configured via a per-run budget cap. It is checked like a task's, and holds no model, which is `model`'s |
| `spend` | what one ticket may use over its active runs since the owner's last review or reply on its pull request: `max_tokens`, 75,000,000 by default (`DefaultSpendTokens`, ten default runs) and `MinSpendTokens`..`MaxSpendTokens` (10,000 to 300,000,000, at least one run's `budget.max_tokens`), and `max_reviews`, 60 by default (`DefaultSpendReviews`) and `MinSpendReviews`..`MaxSpendReviews` (1 to 200) across retries and resumes ([orchestrate](/workflows/orchestrate.md)) |
| `pr_template` | optional repo-relative path or filename overriding automatic GitHub PR template selection from `BaseSHA` (for example `"bug_fix.md"`) |
| `pr_author` | optional fast-model PR authoring override: `""` uses `DefaultPRAuthorModel` (`gemini-helium-high`) when wired in the orchestrator, `"off"` disables LLM authoring, or any valid model ID |
| `ui_verify` | optional per-repo UI verification config ([uiverify](/modules/uiverify.md)): `provider` (`"maestro"` or `"playwright"`), `platform` (`"ios"`/`"android"` for Maestro, `"web"` for Playwright), `mode` (`"gate"` default or `"advisory"`), `app_id` (mobile) or `url` (web, supporting `:0` / `$AGY_TARGET_PORT` for per-session ephemeral loopback ports and rejecting credentials/metadata hosts), optional `allowed_origins` (up to 64 extra origins for SSRF confinement), `viewport` (`WxH`), `device`, argv-only `build`/`install`/`start`/`ready_check`/`teardown`, optional `ui_paths` globs (when set, `KindResolve` fix rounds touching only non-UI files skip UI verification), `reproduce_bugs`, `max_verify_fixes` (default `1`, `0..5`), `timeout` (default `15m`), `strict_deviations`, `allow_run_script` (default `false`), and `mcp_server`/`model` overrides. Configured via `agy-orchestrator repo verify` |

## Protected and review-held paths

Path guards are split between hard-blocked `protected_paths` (`AllProtected` /
`Protected(paths)`) and review-held paths (`AllHeld` / `Held(paths)`):
- **Hard `protected_paths` (`DefaultProtectedPaths`):** `.github/`, `.claude/`,
  `.gemini/`, `.cursor/`, and `.vscode/` by default, or whatever `protected_paths`
  sets explicitly. Modifying any matching path stops the worker immediately as
  `needs_human` and is refused by `publish.Push`. An explicit entry in
  `protected_paths` always takes precedence over `AllHeld`, so adding
  `AGENTS.md` or `**/CODEOWNERS` to `protected_paths` makes it hard-blocked.
- **Review-held paths (`DefaultHeldPaths` + `AlwaysHeld` + `instruction_files`):**
  `CODEOWNERS`, `docs/CODEOWNERS`, `.github/CODEOWNERS` (when `.github/` is not
  hard-protected), `.agents/`, `.coderabbit.yaml`, `.coderabbit.yml`, and the
  effective `instruction_files` (`DefaultInstructionFiles` when `instruction_files`
  is `nil`), excluding any path already covered by `AllProtected`. Worker runs
  may modify review-held paths when a ticket or owner comment calls for it,
  provided every on-disk modification is tracked in git (not hidden via
  `.gitignore`), and [publish](/modules/publish.md) opens or updates the pull
  request as a **held draft** (`needs-human`) naming the modified review-held
  files for the owner (refusing on branch-only `no_pr` tasks):
  - **Instruction files and `.agents/`:** the agent follows them, and in a fix
    round reads them from its own pull request, so edits stay held for the owner.
  - **`CODEOWNERS` (`CODEOWNERS`, `docs/CODEOWNERS`, `.github/CODEOWNERS`) and CodeRabbit's config (`.coderabbit.yaml`/`.yml`):**
    ownership rules and local CLI review config govern who reviews a change, so
    edits stay held as a draft for the owner; modifying `AlwaysHeld`
    (`.coderabbit.yaml` or `.coderabbit.yml`) also marks the run `unreviewed`
    because the CodeRabbit CLI reads its configuration from the working tree.

| Pattern | Matches |
|---|---|
| `dir/` | everything under `dir` |
| `**/name` or `**/sub/...` | `name` or `sub/...` (or everything under `sub/` when ending in `/`) in any directory |
| anything else | that exact path |

Matching ignores case. macOS file systems usually do, so `.CodeRabbit.yaml`
is `.coderabbit.yaml` to anything that opens it there, even when the change
was made on a case-sensitive machine.

## Toolchain inference and defaults

When `setup` and `checks` are not overridden in `orchestrator.json`,
`InferToolchain` supports explicit presets (`auto`, `node`, `go`, `gradle`,
`swift`, `none`) and derives setup/checks from the repository's root files:
- **Node** (`package.json` plus lockfile, prioritized `pnpm-lock.yaml` >
  `yarn.lock` > `bun.lock`/`bun.lockb` > `package-lock.json` > `npm install`):
  `pnpm install --frozen-lockfile`, `yarn install --frozen-lockfile`,
  `bun install --frozen-lockfile`, `npm ci`, or `npm install`, and checks only
  from a fixed script allowlist (`lint`, `typecheck`, `check`, `test`, `build`)
  so untrusted `package.json` keys never reach argv.
- **Go** (`go.mod`): `go vet ./...` and `go test ./...`.
- **Gradle** (`gradlew`): `./gradlew check` (with a `30m` timeout).
- **Swift** (`Package.swift`): `swift build` and `swift test`.
- **Defaults** (`WithDefaults`): `AGENTS.md`, `CLAUDE.md` and `GEMINI.md` as
  `instruction_files`; `.github/`, `.claude/`, `.gemini/`, `.cursor/` and
  `.vscode/` as `protected_paths` (while `CODEOWNERS`, `docs/CODEOWNERS`, `.github/CODEOWNERS`, `.agents/`,
  `.coderabbit.yaml`, `.coderabbit.yml` and `instruction_files` form `AllHeld`,
  with `patternCoveredByProtected` subsuming held dirs under protected prefixes);
  `critical` and `major` as `blocking_severities`; and built-in model defaults
  `DefaultModel` (`gemini-helium-high`), `DefaultRouteModel`
  (`gemini-helium-high`), `DefaultTriageModel` (`gemini-4-neon-high`),
  `DefaultPlanModel` (`gemini-4-neon-high`), and `DefaultHydratorModel`
  (`gemini-helium-high`).
