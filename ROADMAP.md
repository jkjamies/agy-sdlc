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
| 3d-3 | The live test in the owner's name on a pilot repository: CodeRabbit reviewed on the agent's request, the draft went ready, and a fix round landed and was told apart from the owner's review | a live test |
| 3d, fixes | From the live test: a refused CLI review waited out, each run's checkout cleared, and notifications that open the pull request | `185b509` |
| 3e | How fix rounds answer review threads: a verdict on each thread, answered on it; whose comments count; and a visible tag on the agent's comments | `73db429` |
| One program | On a single-user Mac, `agy-orchestrator serve --shared-user` runs the tasks itself, through the worker's loop, now `internal/worker` | `d59bb1c` |
| Repo copies | A bare, shallow copy of each repo kept between runs, which each run fetches through and never trusts | `4e710e3` |
| Seatbelt | A repo config's `sandbox_checks` runs its setup and checks under Seatbelt, denied the owner's secrets: a bar, not a wall. Off by default | `c016484` |
| Setup's engine | `init` and `doctor`: the folders, the first configs, agy's permissions, and every check with how to fix it | `7036063` |
| Setup's page and `start` | `start` runs `serve` under launchd with a page on this machine alone: what waits on the owner, what is working, the pull requests and each record's history, with approve, retry, pause and resume | `c063648` |
| Setup on the page | GitHub sign-in, Jira tested before it is saved, the repos and which are tickets, a test notification and every doctor check, on the page | `a8005e5` |
| Scoped Jira tokens | A Jira API token with scopes, through Atlassian's gateway, and a "picked up" comment on the ticket. Neither is tested against real Jira yet | `05a9335` |
| Runbook | "Running it", the day-to-day runbook, with what a managed Mac changes | `1bd6815` |
| No sign-offs | The agent never adds a verification, approval or sign-off in anyone's name | `985da12` |
| The page's look | Dark first and accessible, with no scripts, as the owner approved in a mockup | `d69c60f` |
| Jira across repos | A Jira project of several repos, each ticket routed by a `repo:` label or a component, never by a guess | `65adb9e` |
| The CLI tool | Releases of this repository, installed with `gh` and checked against `SHA256SUMS`, with `version` on both binaries and the repo configs in `~/.agy-sdlc/repos` | `0a53eef` |
| Clean breaks | One shape for each config and record, with nothing kept for data from before a change | `16718d9` |
| Setup fixes | A kept Jira token shows as saved, and a setup action that fails says why on setup itself | `f841e13` |
| Managed users' logins | `init --owner`, the App config's `owner` and a repo config's `reviewers` take an enterprise's managed users' logins, such as `octocat_acme` | `af44a3e` |
| The page's buttons | Every action on the page was refused, since under `no-referrer` a browser posts with `Origin: null`; the page now sends a referrer to its own origin alone | `b0ee6ac` |
| Setup from the CLI or the page | `repo add`, `repo set`, `repo issues`, `app set`, `jira set`, `edit`, `agy-rules --write` and `notify`, each matched on the page, every write checked as the orchestrator loads it | `79a613b` |
| The page's buttons, again | The page's HTML set `no-referrer` in a `<meta>`, which a browser takes in the header's place; it is gone, and the tests read the policy a browser applies | `e3efba2` |
| Sources on and off | GitHub's issues under each repo and Jira's tickets in Jira's panel, on and off apart; a source turned off takes no new tickets and serves those it took | `c63a022` |
| Quality gates | CI's `lint`, `test`, `race` and `build` jobs, all required on `main`; the page's forms in Chrome; a coverage gate whose floors, per system, only rise; layering and lint rules; and tests where coverage was thin | `ef60ab6` |
| Google's Go Style Guide | The guide as the module's style, 33 of its rules as lint tests that name its sections, and the code changed to pass them | `dacad79` |
| Each run's model and tokens | The model agy resolved each run's name to, through its `/model`, in the result, on the record's page and in the pull request's body, and the tokens by kind, for each round in the result and each run on the page | `3552565` |
| No dead stop for a missing review | A repo config's `coderabbit_off`, set by `repo coderabbit` or the page's switch; with the review on, one that fails to run or to finish leaves the change, which passed its checks, `unreviewed`, a draft held for the owner. `doctor` checks the CLI is signed in where a repo uses it | `7f0fba9` |
| A fix round whose branch moved | When someone pushed to the agent's pull request, or updated or deleted its branch, while a fix round ran, `Push` says the branch moved, and the pull request is read again, so the round is planned again on its head as it is now, where it was retried as an outage, 10 times, and lost | `de66e63` |
| Follow-ups to a missing review | An unreviewed draft's ticket is linked at once, an unreviewed result that names no patch is refused before anything is held, and `repo set` and `repo add` take `--coderabbit` | `9a2c252` |
| Each ticket's model | The owner's pick for a ticket, then rules by triage's kind and risk, then the repo's model, then a default, chosen as each task is queued and set on the page or with the CLI from what `agy models` lists, with why on each run | `c0ca103` |
| What a run left | A record's last run on the page and with `show`: how it ended and why, the agent's summary, its checks with the end of a failing one's log, the review's findings and the patch as a diff, all as text, cut to a size, with whatever looks like a credential withheld | `e848f5b` |
| A draft waits for its checks | The head's check runs and commit statuses are read, and a draft waits for those still running, for an hour, but those the repo config ignores and CodeRabbit's own; without the App's permission to read them, it is decided as before | `28f89d9` |
| CI failures start fix rounds | A failing check of the head, of those that count, is answered as a thread is, fixed or judged not this change's doing, once for that head, with its name, summary and first annotations fenced as untrusted | `95cd56f` |
| Behind or in conflict | A pull request in conflict with its base goes to the owner; one behind it, where a ruleset requires branches to be current, is brought up to date by GitHub, a merge, once for each head | `fffa98a` |
| The CLI reaches a running orchestrator | `retry`, `approve` and `model pick` go to a running orchestrator as a request in its own state, which it takes up between passes, as it does the page's buttons, and answers for the CLI to print, where they needed it stopped | `cee37d7` |
| Cancelling a task | On a record's page and with `cancel`: a queued task leaves the queue, and a running one stops within seconds, agent and checks with it, reported cancelled; the record then waits for the owner, not counted as a failure, and a fix round's pull request goes to them | `f7d5fb9` |
| A usage summary | On the page's Usage and with `usage`: runs, rounds, tokens, reviews and the agent's, checks' and reviews' time, the last 7 and 30 days by model and by repo, and all time from a total each record keeps, which only grows | `7d9913f` |
| Pruning | Once a day, a finished record's files go `prune_days`, 14, after it finishes, once nothing is left to send, the record kept with its history and usage; the worker clears crashed runs' checkouts as it starts | `cc8261b` |
| A Stop button | On the page's setup, beside Restart: under launchd it does what `stop` does, the job's file going first so it doesn't start at login, and elsewhere it ends `serve` as Ctrl-C does, so the terminal is needed only to start | `5066e4a` |
| Saying when nothing takes the tasks | `start` and `serve` without `--shared-user` warn that nothing there runs them; once tasks have waited 5 minutes with none running, a claim a crashed worker left counting as none, the page says so, with what to do, and the owner gets a notification | `3e4045c` |
| Handing the agent a ticket | In the runbook: what a ticket needs to be picked up, with the status rule spelled out, as any status but done, and a ticket naming two repos told to split into a ticket per repo | `ab60711` |
| Gemini 4 Argon as the built-in model | `gemini-4-argon-high` when no pick, rule, repo config or default names a model, and every concept credited to `human:jkjamies` | `6af1541` |
| Teams webhook threads and CodeRabbit config | Root Adaptive Card thread per ticket on Microsoft Teams with replies on state changes (`teams set\|test\|on\|off` and Setup switches), and repo-root `.coderabbit.yaml` with iterative CLI review loop | `674a791` |
| Adopting and dropping pull requests | `adopt OWNER/REPO#N\|URL\|ID` and `drop ID` on the CLI and the Work page, taking over an open pull request on GitHub, disconnecting an active pull request into `dropped`, and reconnecting a dropped pull request | `2d33720` |
| Scheduled prompts | `once`, `daily` and `weekly` scheduled prompts in `orchestrator.json` with wake-aware anti-stacking guards, pull-request (`pr: true`) and branch-only (`pr: false` on `agy/sched-<id>`) modes, `schedule list\|set\|on\|off\|run\|remove`, and the Setup page's **Scheduled prompts** panel | `797f637` |
| Neutral dark/light UI theme and scroll preservation | High-contrast neutral dark and light palettes, accessible contrast and screen-reader announcements, neutral geometric SVG mark, and SHA-256-hashed scroll-preservation script (`page.ts` / `page.js`) | `b82dc70` |
| Headless `agy` triage and planning (Step 1 of 3) | Read-only repo checkout via `gitx.Copies` for `Triage` and `Plan` in `triage.Agy`, dedicated `agent_model.plan` (`ChoosePlan`, `model set --plan`, `model list`, Setup page), and separate fresh `agy` sessions | `761e32a` |
| Headless `agy` grill-me before planning (Step 2 of 3) | `GrillPlan` in `triage.Agy` surfacing open questions with recommended default assumptions alongside the draft plan, posting both via `publish.QuestionsPlanNote`, rendering **Open questions** on the record page, and holding execution in `approval` until answered or `/approve`d | `19196f8` |
| Headless `agy` interactive ticket discussion loop (Step 3 of 3) | Owner replies to open questions or `/replan` comments after `AskedAt` recorded in `Record.Discussion` and fed into a fresh `agy` `GrillPlan` pass with a fenced `DISCUSSION` block until open questions are resolved or `/approve` is given | `28b7d55` |
| Embedded agent prompts, automated repository discovery, repo settings, and multi-repo Jira routing | Extracting the prompt instructions and templates in `internal/triage` and `internal/run` into embedded `.md` files (`//go:embed`), inferring each repository's clone URL, base branch, setup and checks from the App's installations and root toolchain files and syncing its shell into `orchestrator.json`, carrying the resolved `repoconfig.Config` on each queued `task.Task`, editing per-repo settings on the Setup page and via `repo set`, and routing `jira.projects` across repositories via `ChooseRepos` and `Router.Route` | `aaefcac` |
| Jira project discovery and Setup switches, standalone `scripts/okf`, CI workflows, and `.agents/skills/` | Activity-based Jira project discovery (`ListProjects`) and verification (`Project`) with per-project Setup switches, OKF v0.2 conformance in the standalone `scripts/okf` module with diff-aware CI (`Makefile`, `.github/workflows/{pr,main,release}.yml`), PR milestone ticket notes, system CA trust for CodeRabbit CLI reviews, and `.agents/skills/` | `9e41aa3` |
| Closing PR milestone notes, streamed `agy` liveness and step breadcrumbs, Record split-grid and active spinners, and parallel worker slots | Closing pull request milestone comments (`notePRMerged`, `notePRClosed`) on Jira and GitHub Issue tickets (`37cfee8`), streamed `agy` NDJSON turns with sliding inactivity timeout, `max_duration` ceilings, scrubbed step breadcrumbs, `mcp(*)` denial and mid-turn continuation (`408450f`), Record split-grid overflow containment, active `.glyph.spinning` progress animation, clickable row titles and **View plan** navigation (`f2f687c`), and bounded isolated worker execution slots (`slot-1` .. `slot-8`, `max_concurrent`) with lockless read-only triage and planning (`49afcf9`) | `49afcf9` |
| GitHub personal access token auth mode, Setup repo views, smooth toggles, and toolchain re-inference | `auth_mode` (`"app"` or `"token"`), fine-grained PAT validation and `GET /user` owner verification, `init --token`, `login --token` and `app set --mode`, cached all-page repository discovery (`repo sync [--refresh]`) with lazy check inference in `token` mode, segmented **Set up** / **Starred** / **All** repo views with live search and smooth toggles, and forced toolchain re-inference (`repo infer NAME` and **Infer toolchain**) | `8db2cd3` |
| Checkpoint continuations, 2-parent base syncs, async `ModelPool`, live round and token telemetry, modular workflow diagram, `/archive`, and pre-PR `drop` | Per-turn token deltas and `Continue` from saved patch (`c2f4157`), decoupled check fixes, local credential/symlink repair turns, and converged multi-round CLI reviews (`ac27573`, `25bb7d9`, `70973df`, `8e8fb9d`), verified 2-parent PR and seed merges (`9aadc9a`, `21db3e5`), staged check logs (`7a30f06`), async `ModelPool` (`ba350bf`), live worker/CLI/PR telemetry and `/archive` (`80109a7`..`27fd2f2`), modular workflow diagram (`e749480`, `f0b427d`), and pre-PR `drop` removing trigger/repo labels (`5f1fa70`) | `5f1fa70` |
| Layer 2a: MCP & plugin tool discovery, `HydratorSettings`, CLI, Setup UI toggles, and built-in model defaults | Orchestrator-side discovery of active standalone (`agy mcp list` / `mcp_config.json`) and enabled plugin-bundled (`agy plugin list` / `plugins/<plugin>/mcp_config.json` as `<plugin>_<server>`) MCP servers intersected with bounded `~/.gemini/antigravity/mcp/<server>/<tool>.json` caches (`0600` `hydrator-mcp.json`), discarding server connection configs/commands/URLs/headers/secrets, conservative read-only vs `write / unverified` classification, strict exact-tool `agy.HydratorSettings`, `ctxbundle.Config` `hydrator.mcp` allowlists, `hydrator mcp sync\|status\|set`, `/<Key>/setup/hydrator/mcp`, and split built-in model defaults (`gemini-4-hydrogen-high` / `gemini-4-neon-high` + `agent_model.hydrator`) | `5ace813` |
| CodeRabbit CLI review churn reduction and 5-round defaults (`#62`) | Separating speculative `Question:` findings (`IsQuestion()`) from blocking fix loops into defused `Verification questions` PR sections, scoping `--deep --fresh` to Checkout Review #1 with incremental follow-ups, lowering `DefaultMaxReviews` and `DefaultMaxRounds` from `10` to `5`, and updating `.coderabbit.yaml`, `AGENTS.md`, and `okf/` docs | `a9d82ac` |
| Bounded local CodeRabbit CLI Verify and once-per-PR `@coderabbitai verify` (`#120`, `#126`) | Added pre-push local `coderabbit verify --agent` execution and tightened PR `@coderabbitai verify` to once per pull request (superseded locally by `#145`, preserving once-per-PR PR comments) | `3940a4b` |
| Repo-relative tree commands, review-held paths as held Draft PRs, and top-level owner PR comments | Auto-allowing standalone repo-relative `mkdir`/`mv`/`rm` in checkout-scoped worker `SlotSettings`, splitting review-held paths (`instruction_files`, `.agents/`, `**/CODEOWNERS`, `.coderabbit.yaml`/`.yml`) from hard-blocked `protected_paths` so worker edits publish to held `needs-human` Draft PRs verified by `publish.Push`, and letting unedited top-level owner PR comments lift `needs-human` and drive fix rounds | `cbd76a5` |
| Layer 1 deterministic native context hydrator (`#58`) | Orchestrator-side hydration of pre-pickup Jira/GitHub comments, linked issues/PRs, Jira remote links, and bounded read-only attachments (`.har` scrubbing, streaming `secretscan` up to `64 MiB`, magic-byte checks, overflow `.md` spilling, `<own>/context/<lower(record-id)>/` caching, `--worker-socket` `POST /v1/attachment/<claim>/<name>` streaming, and SHA-256-verified `0400` `/tmp/agy-ctx-*` staging) | `0e456cf` |
| Headless planner tracked file-tree index (`#61`, `#65`) | Injecting a bounded, credential-filtered, control-escaped, and randomly fenced tracked file tree (`git ls-files -z` via `gitx.Repo.TrackedFiles`) into headless `agy` planning prompts while keeping `command(*)` denied | `db50aa1` |
| Layer 2b: orchestrator-side opt-in read-only MCP context hydration (`#60`, `#66`, `#73`, `#83`) | Headless `agy` execution (`hydrator.AgyMCPRunner`, `HydrateMCP`) using configured `hydrator.mcp` exact `server/tool` allowlists, plugin-bundled MCP server discovery, query-backed hydration over native context, workflow diagram hydrator pod (`c4ce4bf`), and `secretscan` scrubbing | `aa463c0` |
| CI fan-out, Conventional Commit PR titles, and Setup/page/usage polish (`#70`, `#74`, `#79`–`#87`, `#94`) | Parallel `Makefile` and GitHub Actions CI fan-out (`79ef0dd`), clean Conventional Commit PR titles (`1f36a56`), view-split `page` templates/CSS/tests (`a903d60`), legacy shim cleanup (`4849885`–`59c4d38`), per-round checks/review history on `/left` and `show` (`2467800`), collapsible patch (`5549eb1`), and All-time `By model`/`By stage` usage breakdowns (`e7ca16f`) | `e7ca16f` |
| Per-repo `coderabbit_verify`, `--deep` toggle, wrapped prose, scope discipline, and 3-tab Setup repo drawer (`#96`, `#110`–`#115`) | Opt-in PR `@coderabbitai verify` toggle (`1407968`), 88-column wrapped code blocks and Jira ADF `codeBlock` (`3ce1334`), adversarial review scope discipline preferring `Comment` over `CodegenInstructions` (`0569505`), per-repo `--deep` toggle (`67fb9f6`), and 3-tab accessible Setup repo Settings drawer (`e1e509d`) | `e1e509d` |
| Split Pause, pre-PR Cancel (with local state cleanup), and post-PR Drop (`#116`, `#117`) | Separating global Pause/Resume orchestrator, per-record Pause (`pause ID` keeping labels/plan/checkpoint intact), pre-PR Cancel (`cancel ID` unlabeling, clearing local state via `ClearState`, closing), and post-PR Drop (`drop ID` disconnecting open PRs into `dropped` for `adopt`) | `b04e6a2` |
| Post-route shared-checkout MCP hydration, token caps, manifest-only follow-ups, and native enrichment (`#119`, `#121`, `#122`) | Moving Layer 2b MCP hydration post-route into `planner.Agy`'s single read-only checkout with `HydratorSettingsWithScope`, SHA-256 `MCPFingerprint` gating, live `500k` mid-turn token caps, `annotations.readOnlyHint` parsing, manifest-only follow-up prompts, deterministic GitHub PR/commit/`blob/<sha>` + Jira ADF `MediaRefs` enrichment, and outer-loop workflow diagram counter resets (`4bd5edf`) | `987f2ac` |
| Unified post-route black-box context hydrator (`#123`, `#124`, `#140`) | Collapsing Layer 1 native and Layer 2 MCP hydration into `Hydrator.HydrateAll` / `planner.Agy.Hydrate` post-route (keeping `Route` hydration-free), conditional `0400` MCP attachment staging, `os.OpenRoot` checkout-local blob shortcut, and filtering false-positive ordinal `#N` refs and code-span/placeholder URLs (`7c1de90`) | `6f79fe2` |
| PR-comment-only `coderabbit_verify` and hardened `agy` stream framing (`#136`, `#145`, `#146`) | Removing local `coderabbit verify --agent` execution, fix loop, budget, and UI while preserving per-repo PR-comment-only `coderabbit_verify` (`d7d5167`), plus directional hydrator state-root denial and bounded `16 MiB`/`1 MiB` `agy` stdout/stderr line framing (`30a2f1f`) | `30a2f1f` |
| Risk-tiered single-pass local CLI review, staged `base_sha` review diffs, and two-step Ready reviewer handoff (`#137`–`#139`, `#144`, `#147`–`#156`, `#167`) | Skipping local CLI review cleanly as `ready_for_pr` on low-risk `KindNew` PR tasks and `KindResolve` rounds while bounding medium/high-risk/untriaged/`no_pr` runs to 1 fresh CLI pass + 1 fix turn (`ec46566`), disabling draft auto-review and single-pass `/review-branch` (`06ab591`), staging `0400` rename/copy-aware `base_sha` diffs for review triage (`0b3ec58`), moving all CodeRabbit PR comments (`@coderabbitai review` and risk-gated `@coderabbitai verify`) from Draft to Ready with Step 1 `MarkReady` and Step 2 `HandOffReview` (`c7599bf`), expandable `#live-addressing` details and Go file-size standard (`b639b32`), review/handoff/marker hardening (`d9b5f7c`), and bounded transient CodeRabbit CLI connection-error backoff (`a6dd447`) | `a6dd447` |
| Cohesive package decomposition sweep (`#141`, `#142`, `#153`–`#155`, `#157`–`#160`, `#168`–`#172`) | Breaking down `hydrator`, `agy`, `publish`, `resolve`, `workspace`, `flow`, `page`, `orchestrator`, `cmd/agy-orchestrator`, `ctxbundle`, `tickets`, `planner`, `app`, and `task` into cohesive responsibility-focused sibling files, plus seed diagnostic path scrubbing and `Adopt` error surfacing (`9161fbb`) | `3b93ac1` |
| Full OKF knowledge bundle sweep, architectural diagrams, and roadmap reconciliation (`#173`) | Auditing every concept across `okf/`, `README.md`, `ROADMAP.md`, and `.agents/skills/` against `main`, fixing stale claims, and adding Mermaid architecture, state-machine, trust-boundary, and decision-tree diagrams | `bd690ee` |
| 1,000-line source ceiling in `lintcheck` and exceeding-file splits (`#174`) | Enforcing a 1,000-line hard upper bound on non-test Go source files in `internal/check/lintcheck` and splitting `internal/validator/validator/baseline.go` and `scripts/okf/main.go` into cohesive sibling files | `d0c916e` |
| LLM-driven UI verification — Phases 1–4 (`#185`–`#187`, `#189`, `#201`–`#204`, part of `#184`) | Upfront behavioral `uiverify.Plan` contract and `repoconfig.UIVerifyConfig` (`dd12982`), peer `internal/verifier/{driver,verifier}` Maestro MCP harness + blind verifier + `doctor` checks (`7eb5e62`), worker validator UI verification loop + telemetry + remote artifact shipping + defused PR summary (`e05f5e7`), and Dashboard **Verification** tab + confined `/verify-media/` API + Setup **UI Verifier** & **UI Verify** controls (`67aa316`) | `67aa316` |
| Pre-planning Maestro bug reproducer — Slices 1–4 (`#205`–`#208`, `#209`–`#212`, part of `#188` / `#184`) | Retiring `TriageAndPlan` into modular `Triage` and `Plan` stages (`4f12a93`), `Verifier.Reproduce` + deterministic Red→Green replay + `task.KindRepro` (`9115eb5`), `Triaged → Reproducing → Plan` orchestration + `BUG-REPRO` context + `not_reproduced` hold/comment/auto-retry (`1908819`), and Dashboard **Bug Reproduction (base branch)** UI + confined `/repro-media/` API + `reproduce_bugs` toggle + docked `verifier` pod (`f280eb9`) | `f280eb9` |
| Live Android/iOS Maestro hardening (`#215`, part of `#184`) | `KindRepro` mirror support, non-secret local SDK env propagation, Android AVD reuse/matching and `sys.boot_completed=1` wait, Android MP4 `moov` finalization + >180s `ffmpeg` segment chaining, once-per-session `WarmupDriver` + lazy video recording + isolated ephemeral turn work dirs (`AllowReadWorkDir`) with confined atomic artifact sync, live `.steps.log` progress, `StageTodo` `KindLLM` verifier sub-cards, and Setup Maestro capability switches | `281a5e7` |
| UI verifier provider/platform abstraction (`#216`, part of `#184`) | Extracted orthogonal `Platform`, `Provider`, `Recording`, `PromptHints`, `ErrUnsupported`, and `ErrReplayInfra` interfaces in `internal/verifier/driver` plus a consumer-owned `Session` interface and provider-driven prompts in `internal/verifier/verifier`, moved iOS/Android/Maestro behind built-in lookups with `SessionConfig.{ProviderImpl,PlatformImpl,URL}` overrides, and threaded `TargetConfig.URL` / `$AGY_TARGET_URL` | `f21a33f` |
| Playwright web verification — Slice 1 (`#217`, part of `#189`) | Multi-provider `uiverify` config, declarative Playwright flow & SSRF origin contracts, `repoconfig.UIVerifyConfig` web fields (`allowed_origins`, `viewport`, `$AGY_TARGET_PORT`), `ValidateFlowForProvider`, and `adk/v2` + `genai` bump | `c1ea747` |
| Playwright web verification — Slice 2 (`#218`, part of `#189`) | `BackgroundStartPlatform`, `webPlatform` (`platform_web.go`), background `TargetConfig.Start` server lifecycle + loopback HTTP readiness probe (`server.go`), `playwrightProvider` + embedded `playwright_replay.mjs`, scoped `execute_url` allow rules in `agy.VerifySettingsWithOptions`, and worker/verifier wiring | `0d8d1de` |
| Playwright web verification — Slice 3 (`#219`, part of `#189`) | Provider-dispatched Playwright `doctor` checks, multi-provider `verifier` / `repo verify` CLI flags with Setup parity, confined `.pw.json` / `logs/browser-diagnostics.json` media serving, and multi-provider Maestro + Playwright Setup UI | `d0070bb` |
| Playwright web verification — Slice 4 (`#220`, part of `#189`) | Native VP9 `.webm` video recording for Playwright web MCP (`--caps=devtools`, zero `ffmpeg`), `FilterVideoTools`, explicit `Session.harnessRecorded` ownership, confined streaming `.webm` sync + `video/webm` HTTP Range serving, and Setup UI video capability toggles | `ecffe58` |
| Tier 1 hardening — guards, repro fingerprinting, and UI verify gates (`#226`, PR 1 of 3) | Exact default `CODEOWNERS` held paths (`CODEOWNERS`, `docs/CODEOWNERS`, `.github/CODEOWNERS`) plus dependency-dir pruning on custom `**/` wildcard walks, `overflow:` exclusion and `CheckedAt` watermark on `reproAttachmentsUpdated`, `sameTree` UI verification gate fix and `KindResolve` `ReproFlow` propagation, and `5m` sliding inactivity timeout restoration in `Verifier.{Verify,Reproduce}` | `9eab658` |
| Tier 1 hardening — mid-turn, cache-weighted, and pre-worker token budgets (`#227`, PR 2 of 3) | 10% cache-read budget weighting via `Usage.BudgetTokens()`, live mid-turn `TurnOpts.MaxTokens` cancellation in `agy` / `turn` / `worker/run` with checkpoint patch preservation, `CounterReset` excluding `ThinkingTokens`/`CacheReadTokens`, per-stage `planner.Agy` token caps, pre-worker `recordStageRun` repo-budget clamping and `rec.Tokens` charging, `holdRepoOverSpent` gating before sync/async triage, planning, and `startRepro`, and `recordDiscardedModelRuns` telemetry retention on stale async discards | `06dabec` |
| Tier 1 hardening — bounded context, discussion/MCP preservation, and polling storm fixes (`#228`, PR 3 of 3) | `loadCachedContext` bounding via `InlineBounded(DefaultMaxInlineBytes)`, tail-keep `DISCUSSION` clipping in `planner` and `turn`, priority-aware `InlineBounded` eviction (native comments → other native → MCP last), lazy `resolve.HydrateCheckLogs` called only when planning failing-check fix rounds, cached Jira `/myself` account ID in `sourceLoader`, validated `project in (...)` JQL pushdown (labels kept in code), and GitHub `labels=<trigger>` query filtering | `1fd2ce0` |
| Tier 2.1 — KV cache & prompt diet (`#229`) | Raise `DefaultResetContextTokens` from `80,000` to `200,000`, switch Planner and Worker Round 1 `CONTEXT` to `ManifestOnly: true`, omit `Hydrated: true` links from `External links referenced:`, deduplicate owner Q&A replies already in `Discussion` (`ctxbundle.NewDiscussionMatcher` with bidirectional truncation matching + `hydrator.Input.Discussion`), and state the untrusted-fence notice once per prompt (including empty-brief `ResumeBrief`) | `bcaa6e8` |
| Tier 2.4 — PR review hygiene, decoupled PR review, and CodeRabbit severity floor (`#230`) | Per-repo `coderabbit_pr_off` (`--coderabbit-pr`) to skip Ready `@coderabbitai review` while keeping local CLI review enabled, per-repo `coderabbit_min_severity` (`--coderabbit-min-severity all|minor|major|critical`) plus non-critical `Question:` filtering on bot threads (preserving untagged bot threads, human threads, and owner-endorsed threads), and casual single-line owner remark filtering in `ownerConversationComment` | `e4dcbaa` |

## In review
- **Unified context workspace (lossless Q&A discussion):** replaces parallel `Discussion` / `<<<DISCUSSION-...>>>` prompt plumbing and its `4,000`-rune `cut()` cliff with immutable fenced disk-staged `store.DiscussionRound` records materialized as `Kind: "discussion"` `ctxbundle.Item`s (inline `4 KiB` preview + staged `read_file` pointer even under `ManifestOnly: true`, protected eviction-last), stable comment-ID deduplication before URL extraction (blocking post-hoc edit URL smuggling), monotonic `DiscussionRev` ABA guards, `ctx.Err()` check before `Store.Save`, and full-text dashboard resolution excluding discussion rounds from `NativeItems`.
- **Embedded TypeScript SPA & Loopback JSON/SSE UI Redesign:** 4-phase stack adding the loopback JSON + SSE API (`/<key>/api/*` and `/<key>/api/events`), embedded React/TypeScript/Tailwind SPA (`web/` -> `internal/orchestrator/page/dist/`), responsive App Shell with Work board / Archive / Usage, unified 5-tab Record workspace with dynamic N-stage SVG Workflow Diagram and stacked `#live-addressing` list, 8-section tabbed multi-account Setup workspace with full CLI↔Setup parity, SPA cutover to `/<key>/` retiring legacy Go HTML templates/CSS/`page.ts`/`page.js`, strict CSP (`script-src 'self'; style-src 'self'`, zero `unsafe-inline`/`dangerouslySetInnerHTML`), and ported headless Chrome E2E tests.
- **Multi-account Setup UI and categorized repo dropdown (Step 3 of 3):** multi-account **GitHub accounts** panel on `/setup` (App device login `/setup/login?account=<id>`, fine-grained PAT sign-in, per-account refresh, panel-level sync-all, edit with explicit `ReviewBotsMode`, logout, safe-default remove with opt-in force/delete-secrets checkboxes, add account, and `kind=account&name=<id>` JSON edit links), compact **Global PR defaults** form, categorized Account/Owner repo filter dropdown (`All accounts`, per-account entries, `Needs account`) persisted via `?repos=&account=&q=` and hidden `account_filter` fields, inline one-click quick-bind controls and Settings drawer **GitHub account** selector, subtle `OWNER/REPO` and `@owner` identity badges on Work/Archive/Record views, full CLI↔Setup parity tests, and headless Chrome browser tests.
- **Orchestrator-side HTTPS mirror fetch and offline worker clones (Step 2 of 3):** host-scoped HTTPS bare mirror fetch/deepen/reach (`http.<origin>/.extraheader`, `http.followRedirects=false`, `refs/agy/commits/<sha>` pinning, error scrubbing) in `gitx`, host-scoped `publish.Push` supporting custom `web` hosts, credential-free HTTPS `clone_url` for newly synced repos (leaving existing `git@...` overrides untouched and bumping `RepoCache` v2), `FullName`/custom-host `app.GitHubRepoFor`, orchestrator pre-fetch/SHA pinning before planning and worker dispatch (including `base_sync` and `Resume` `SeedBaseSHA`), two-user `POST /v1/mirror/<claim>` streaming shallow `git bundle`s with `X-Agy-Shallow`, offline token-free/SSH-free worker clones and merges, origin- and repo-scoped PR checkpoints and resolve round task IDs, and HTTPS-aware `doctor` reachability.
- **Multi-account GitHub auth and deterministic repo binding (Step 1 of 3):** global defaults in `github-app.json` + per-account configs under `accounts/<id>.json` (mixing GitHub Apps and fine-grained PATs with distinct owner/EMU handles), per-account login files and `token-repos-<id>.json` caches covered by `SecretPaths`/`ReadableSecret`, `account list|add|set|remove` and `--account` CLI flags, multi-account `repo sync` with collision flagging (`ambiguous: true`, `off: true`), deterministic pinned `Account` on `store.Record` and `flow` PR records, per-account intake/hydration/flow/doctor with graceful per-account degradation and fail-closed unbound guards.

## Next

In the owner's order, set on 2026-10-16 after a round of ideas. Each item
earns its place by how often its trouble comes and what it costs when it
does, and adds as little as it can. Two ideas were set aside, under Known
gaps. On 2026-10-17 the owner dropped two more. One is `start` running the
worker as a user of its own: one machine holding every sign-in is portable
enough, so the owner runs one user, and a second user still works, set up
by hand ([Machine setup](okf/tooling/machine-setup.md)). The other is the
nightly maintenance job, since the machines are closed and asleep at night.

- **Smaller options, when they're wanted:**
  - history and tags in the clone, for a repo whose checks need them, as
    `git merge-base` against `main` or a version taken from tags does. One
    commit stays the default: history shows the agent whatever it holds,
    old secrets among them, and a fix round's clone holds only its branch;
  - with `sandbox_checks`, denying the checks the repo copies in
    `copies/` as well, which would close the copies' remaining race for
    sandboxed checks.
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
- **A menu-bar icon, once something calls for an app.** The owner wants
  status at a glance, as JetBrains Toolbox and Ollama show theirs: idle,
  working or needs you, with a short list and a way to open the page. It
  takes a native app or a Go menu-bar library, outside the standard-library
  rule, so it waits until something else needs an app. Notifications cover
  "needs you" meanwhile.

## Waiting on the owner

- **Branch protection required status checks on `main`:** when merging the CI
  consolidation pull request, update `main`'s branch-protection ruleset in
  GitHub Settings from the old `lint`, `test`, `race` and `build` check names
  to `go (make ci)` and `okf (validate bundle)` in the same step so branch
  protection is neither deadlocked nor weakened.
- **Cloud backends:** the emulator images and the dependencies they bring.
- **The App reading checks and commit statuses,** for drafts to wait for
  their checks and CI failures to start fix rounds: Checks and Commit
  statuses, read-only, in the App's settings, and each installation's
  approval of them. `doctor` says which installations lack them.

## Known gaps

- On CodeRabbit's Free plan its GitHub reviews of private repositories are
  summaries without threads. The CLI review before each push is the one that
  can block a change.
- The agent can't appear on GitHub as itself. Its work is in the owner's
  name, with the App's badge and the agent's marks, until agents can have
  identities of their own.
- A run stopped before it reports, as when `serve` stops, counts nothing
  toward its ticket's spend cap: the next run clears its result first.
- A record waiting on a pull request that GitHub no longer shows, as when
  its repository is deleted or the owner loses access to it, fails on every
  pass, and nobody is told.
- Three-way merge conflicts on hard-protected paths themselves (such as
  `.github/workflows/*`, `.claude/` or `.gemini/`) are handed
  straight to the owner without running `agy`, since the agent may never edit
  hard-protected paths (while review-held paths such as `.coderabbit.yaml`,
  `**/CODEOWNERS`, `.agents/` and instruction files open or stay held as a
  `needs-human` draft for the owner); clean upstream updates to protected and
  review-held paths on the base branch pass through 2-parent base syncs
  verbatim.
