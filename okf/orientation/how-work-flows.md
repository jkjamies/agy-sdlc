---
type: Architecture
title: How work flows
description: How a ticket becomes a pull request and review becomes fix rounds, the files and records passed between the orchestrator and the worker, and the trust boundary each sits behind.
tags: [architecture, flow, trust-boundaries]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T05:33:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }]
---

# How work flows

Two halves share the work across an explicit trust boundary. The
**orchestrator** finds tickets and scheduled prompts, holds the owner's GitHub
login, Jira token, and Teams webhook, runs read-only planning and context
hydration, and performs every GitHub mutation in the owner's name. The
**worker** runs `agy`, the target repo's setup and checks, and risk-tiered
local CodeRabbit CLI review inside bounded parallel slots (`slot-1`..`slot-8`),
holding no GitHub, Jira, or MCP credentials. Tasks cross to the worker through
a queue and return as reports plus packaged artifacts; neither side trusts what
the other wrote ([orchestrate](/workflows/orchestrate.md)).

Where they run depends on the machine:
- **Two users:** two processes. `agy-worker serve --connect` runs as
  `agent-runner` (which cannot read the owner's GitHub login) over a Unix
  domain socket, and `agy-orchestrator serve --worker-socket` runs no agent
  code.
- **A single-user Mac:** one program. `agy-orchestrator serve --shared-user`
  (or `start --shared-user` under `launchd`) runs the worker's slot loop in its
  own process, wires headless `planner.Agy` for read-only planning and
  shared-checkout hydration, and optionally confines repo checks with macOS
  Seatbelt (`sandbox_checks`, [worker](/modules/worker.md)).

## End-to-end architecture and trust zones

```mermaid
flowchart TB
    subgraph Triggers["Untrusted Triggers & Inputs"]
        GH["GitHub Issues<br/>(assigned to owner + AGY)"]
        JIRA["Jira Cloud<br/>(scoped or unscoped token)"]
        SCHED["Scheduled Prompts<br/>(once / 1h / 3h / 6h / 12h / daily / weekly)"]
        PRIN["GitHub PR Events<br/>(threads, CI checks, owner comments, /sync)"]
        WH["Signed Webhooks<br/>(HMAC-SHA256 hint only)"]
    end

    subgraph OrchZone["Orchestrator Trust Zone (holds GitHub App/PAT login, Jira token, Teams webhook)"]
        TICK["Orchestrator.Tick<br/>(collect → intake → step → notes → prune)"]
        POOL["Async ModelPool (1..8)<br/>Route → Unified Hydrate (L1 Native + L2 MCP)<br/>→ Triage / GrillPlan / Discussion"]
        STORE[("Task Table & Context Cache<br/>~/.agy-sdlc/orchestrator/<br/>store + prs/ + context/")]
        PUB["Publisher & Resolver<br/>re-verify patch, 2-parent merge,<br/>Draft→Ready→Step 2 handoff"]
        PAGE["Loopback Web UI (page)<br/>32B ephemeral URL key, strict CSP"]
        NOTIF["Notifications<br/>macOS + Teams Adaptive Cards"]
    end

    subgraph Boundary["Trust Boundary"]
        Q[("Directory Queue or<br/>Group-ACL Unix Socket<br/>/v1/{claim,finish,attachment,cancelled}")]
    end

    subgraph WorkerZone["Worker Execution Zone (agent-runner: no GitHub/Jira/MCP creds; --shared-user: owner OS user)"]
        SLOTS["Parallel Worker Slots (slot-1..slot-8, default 3)<br/>locked per slot, checkout in <work>/slot-<N>/<task>"]
        AGY["Headless agy (--sandbox)<br/>SlotSettings + TreeCommandRules<br/>mcp(*) denied, sibling slots denied"]
        VAL["Validator & Repo Checks<br/>HEAD + 2-tier path + symlink + secretscan<br/>optional Seatbelt + 0/1-pass CLI review"]
        COPIES[("Hardened Bare Repo Copies<br/>~/.agy-sdlc/state/copies/<br/>remote ls-remote verified")]
        TMP["Staged Read-Only Inputs (0400)<br/>/tmp/agy-{ctx,diff,logs}-*"]
    end

    GH & JIRA & SCHED & PRIN --> TICK
    WH -. "wake pass" .-> TICK
    TICK <--> STORE
    TICK <--> POOL
    PAGE <--> STORE
    TICK -->|"task + bounded context"| Q
    Q -->|"claim + stream attachments"| SLOTS
    COPIES --> SLOTS
    TMP --> AGY
    SLOTS --> AGY --> VAL
    VAL -->|"report + result.json + change.patch"| Q
    Q -->|"collect report"| TICK
    TICK --> PUB
    PUB -->|"push / PR / replies (defused + scanned)"| PRIN
    TICK --> NOTIF
```

## Orchestrator record state machine

Every ticket, scheduled prompt, or adopted pull request owns one record in the
task table ([store](/modules/store.md)). Transitions are durable and append to
the record's audit history:

```mermaid
stateDiagram-v2
    [*] --> found: Ticket picked up / Schedule due
    [*] --> published: adopt OWNER/REPO#N

    found --> triaged: Triage workable (via ModelPool)
    found --> declined: Triage unworkable
    found --> queued: Scheduled prompt or no planner
    found --> waiting: Unrouted / ambiguous repo / infra error

    triaged --> planned: Plan ready (or TriageAndPlan)
    triaged --> waiting: Plan failed / max replans

    planned --> approval: Needs owner approval (immediate ask)
    planned --> queued: Auto-approved kind/risk or no approval

    approval --> triaged: Owner Q&A reply or /replan (Discussion)
    approval --> found: Ticket title/body edited
    approval --> queued: Owner /approve (ticket, CLI, or page)

    queued --> verified: Worker ready_for_pr or unreviewed
    queued --> queued: Transient failure (RetryBackoff, up to max_attempts)
    queued --> waiting: needs_human / cancelled / paused / exhausted retries

    verified --> published: PR opened (Draft or held Draft)
    verified --> merged: Branch-only schedule (no_pr) pushed
    verified --> waiting: Publish failed after cap

    published --> fixing: Resolve planned fix round or base sync
    published --> waiting: Handoff (needs-human) / spend or round cap / unreadable PR
    published --> dropped: Owner drop (PR disconnected)
    published --> merged: PR merged on GitHub
    published --> closed: PR closed on GitHub

    fixing --> published: Fix pushed & replies posted (or transient retry)
    fixing --> waiting: Fix needs_human / cancelled / cap

    waiting --> found: Retry --reset / unrouted ticket edited
    waiting --> planned: Retry (KeepPlan) / Continue (saved patch)
    waiting --> published: Owner review or unedited PR comment lifts needs-human
    waiting --> closed: Pre-PR cancel (unlabel + ClearState)

    dropped --> published: Owner adopt (reconnect)
    declined --> found: Owner retry

    merged --> [*]
    closed --> [*]
```

## A pull request's life (two-step promotion and fix rounds)

```mermaid
flowchart LR
    subgraph Draft["Phase 1: Draft PR (zero CodeRabbit PR comments)"]
        OPEN["Open Draft PR<br/>banner + agent-authored + bot commit author"]
        HELD{"Held Draft?<br/>unreviewed OR bypassed<br/>blocking CLI OR review-held path"}
        HOLD["Label needs-human<br/>assign owner + handoff comment<br/>stays Draft until owner acts"]
        DCI["Wait for counted CI checks (1h grace)<br/>+ Gate A base sync if behind<br/>(failing CI starts fix round)"]
        OPEN --> HELD
        HELD -->|yes| HOLD
        HELD -->|no| DCI
    end

    subgraph Step1["Step 1: MarkReady"]
        MR["Checkpoint ReadyAt<br/>GraphQL markPullRequestReadyForReview<br/>(no reviewers pinged yet)"]
    end

    subgraph Ready["Phase 2: Ready for Review"]
        CR["Ask @coderabbitai review (unless coderabbit_off or clean merge)<br/>Ask @coderabbitai verify once/PR if coderabbit_verify + medium/high risk"]
        RWAIT["Wait for Ready CI checks (1h grace)<br/>+ CodeRabbit review (30m grace + 2m settle)"]
        CR --> RWAIT
    end

    subgraph Step2["Step 2: HandOffReview"]
        HO["Request configured reviewers<br/>Post ReadyNote (ReadyMarker)<br/>Notify owner (macOS + Teams)"]
    end

    subgraph Loop["Phase 3: Post-Handoff Fix Rounds & Base Syncs"]
        FIX["Review threads (owner / CodeRabbit / backed teammate)<br/>Failing CI checks (with Actions log tail)<br/>Unedited top-level owner comments<br/>Conflicts (10m settle / 30m cap) & Gate B/C or /sync"]
        HAND["Handoff (needs-human)<br/>at max_rounds (5), spend cap, needs_person,<br/>3 failed attempts, truncated threads/comments"]
        END["Merged or Closed<br/>(or dropped via drop)"]
    end

    DCI --> MR --> CR
    RWAIT -->|"clean & settled"| HO --> FIX
    RWAIT -->|"findings / CI failure"| FIX
    FIX -->|"new head"| CR
    FIX --> HAND
    HAND -->|"owner review or unedited comment"| FIX
    FIX --> END
```

1. **Draft phase (zero CodeRabbit PR usage).** Publishing opens the pull request
   as a draft—or ready without pinging human reviewers where the repository
   cannot open drafts ([publish](/workflows/publish.md)). It acts in the owner's
   name through the App or a fine-grained PAT (`auth_mode: "token"`,
   [app](/modules/app.md)), marked by a banner, the `agent-authored` label, and
   (in `app` mode) the bot as commit author.
   - **Held drafts** (when the change is `unreviewed`, has bypassed blocking CLI
     findings, or edits a review-held path) are labeled `needs-human`, assigned
     to the owner immediately, and stay Draft until the owner intervenes.
   - **Normal drafts** spend zero CodeRabbit PR comments: they wait for counted
     CI checks (up to `checkGrace = 1h`, turning failures into fix rounds) and
     run Gate A base sync if behind a branch requiring currency.
2. **Step 1 (`MarkReady`) and Ready phase.** Once Draft checks and Gate A sync
   settle, Step 1 checkpoints `ReadyAt` and marks the pull request Ready for
   Review without requesting human reviewers or notifying the owner. On Ready,
   the resolver posts `@coderabbitai review` for each unreviewed non-clean-merge
   head (unless `coderabbit_off`) and—once per pull request when
   `coderabbit_verify` is enabled and triage risk is `medium` or `high`—posts
   `@coderabbitai verify`.
3. **Step 2 (`HandOffReview`).** Once Ready CI checks and CodeRabbit review
   (or `reviewGrace = 30m` + `reviewSettle = 2m` timeout, or a verified clean
   3-way merge of an already-reviewed Ready head) settle with nothing left to
   fix, Step 2 requests the repository's configured `reviewers`, posts
   `ReadyNote` (`ReadyMarker`), queues a ticket ready-for-review note, and
   notifies the owner on macOS and Teams.
4. **Fix rounds.** Unresolved threads from the owner or CodeRabbit (or a
   teammate's backed by the owner or CodeRabbit), failing counted CI checks
   (with bounded Actions job-log tails), unedited top-level owner conversation
   comments (`P1`…), and base-branch conflicts or sync requests (`/sync`,
   Gate B, Gate C) become a `KindResolve` task through the queue. Worker resolve
   runs skip local CodeRabbit CLI review cleanly (`review_skipped_reason:
   "resolve"`), run the repo's checks, give each item a verdict (`fixed`,
   `invalid`, or `needs_person`), and publish a push (or verified 2-parent merge
   with `Agy-Sync:` / `Agy-Round:` trailers) plus per-thread replies and a
   consolidated `RoundReply` ([resolve](/workflows/resolve.md)).
5. **Handoff.** The pull request goes to the owner (`needs-human`, assigned,
   comment explaining why, macOS + Teams notification) when:
   - `max_rounds` (`5` by default) is reached since the owner's last review, or
     the ticket hits its spend cap;
   - a round or item needs the owner's decision (`needs_person` or `needs_human`);
   - a fix round fails 3 times on one head;
   - the pull request has more threads or comments than the resolver reads
     (truncated fail-closed guard);
   - or the orchestrator fails 10 times in a row to publish or act on it, or
     cannot read it for a day ([orchestrate](/workflows/orchestrate.md)).

   The owner's next GitHub review **or** an unedited top-level owner PR
   conversation comment lifts `needs-human`, resets round/failure counters, and
   starts rounds again.
6. **The end (or disconnect).** Once merged or closed on GitHub (or pushed for a
   branch-only `no_pr` schedule), the record ends and the ticket never starts
   again. An owner can also `cancel` a pre-PR ticket (unlabeling `AGY` /
   `repo:<name>`, clearing local state, and closing the record) or `drop` an
   open PR into `dropped` to pause automation and reconnect later with `adopt`.

## Worker verification and risk-tiered review pipeline

Inside each isolated worker slot, `Validator.VerifyRound` enforces a strict,
deterministic order after every `agy` turn ([run](/workflows/run.md)):

```mermaid
flowchart TD
    START["Checkout into <work>/slot-<N>/<task><br/>(via verified bare Copy; optional seed patch / 3-way merge)"]
    ESC["Check committed escaping symlinks<br/>+ stage PlanTargets drift + 0400 context dir"]
    TURN["Headless agy turn (SlotSettings + TreeCommandRules)<br/>soft-denial 1× recovery + context-reset check"]
    PRE["Pre-check guards<br/>HEAD unmoved · no hard-protected edits · no conflict markers"]
    CHK["Target repo Checks (optional Seatbelt)<br/>+ post-merge Setup refresh if tree changed"]
    POST["Post-check guards<br/>HEAD · hard-protected + review-held os.Root check ·<br/>conflicts · added symlinks · secretscan"]
    FIXLOOP{"Failed checks,<br/>symlinks, or secrets?"}
    CLEAN{"Clean 3-way<br/>merge unchanged?"}
    OFF{"coderabbit_off?"}
    NOPR{"no_pr AND<br/>review-held edit?"}
    ALW{"Edited .coderabbit.yaml<br/>(AlwaysHeld)?"}
    SKIP{"KindResolve OR<br/>(KindNew + low risk)?"}
    CLI["1 Fresh Local CodeRabbit CLI Pass (--deep --fresh)<br/>3× transient connection backoff (15s/45s/90s) + rate-limit waits<br/>pre/post tree digest tampering guard"]
    FIND{"Blocking findings<br/>(excl. Question:)?"}
    RFIX["At most 1 post-review fix turn<br/>(staged 0400 review-NNN.diff + bright-line scope rule)<br/>re-run checks & guards"]
    READY["Outcome: ready_for_pr<br/>(with optional BypassedFindings / HeldFiles)"]
    UNREV["Outcome: unreviewed<br/>(opens as held Draft PR)"]
    HUMAN["Outcome: needs_human<br/>(no patch if secrets leaked)"]

    START --> ESC --> TURN --> PRE --> CHK --> POST --> FIXLOOP
    FIXLOOP -->|"yes & checkFixes < max_check_fixes (5)"| TURN
    FIXLOOP -->|"exhausted"| HUMAN
    FIXLOOP -->|"pass"| CLEAN
    CLEAN -->|yes| READY
    CLEAN -->|no| NOPR
    NOPR -->|yes| HUMAN
    NOPR -->|no| OFF
    OFF -->|yes| UNREV
    OFF -->|no| ALW
    ALW -->|yes| UNREV
    ALW -->|no| SKIP
    SKIP -->|"yes (resolve / low_risk)"| READY
    SKIP -->|no| CLI --> FIND
    FIND -->|"clean / questions only"| READY
    FIND -->|"yes (1st time)"| RFIX --> PRE
    FIND -->|"unanswered / reverted"| HUMAN
```

## The files and records

| File / Directory | Written by | Read by | Holds |
|---|---|---|---|
| queued task | orchestrator (or `resolve` / hand-written) | worker | [task](/modules/task.md): repo, resolved `repo_config`, base branch, risk, ticket text, plan, `plan_targets`, approved defaults, bounded `context`, budget, issued time, and for a fix round the PR, threads, checks, owner comments, and `base_sha` |
| queue report (`done/`) | worker | orchestrator | task metadata, outcome, reason, and bounded `DoneTelemetry`; moves only the record waiting for that task |
| `result.json` | worker | orchestrator, publish, resolve | outcome, reason, `review_skipped_reason`, every round's checks and review stats, fixed/declined/bypassed findings, `protected_files`, tokens, and per-item verdicts |
| `change.patch` | worker | publish | binary diff of the verified change against its parent commit (withheld on credential findings) |
| `progress.json` & `attempts/` | worker | page, `show` | live stage, step breadcrumbs, addressing items, round/token counters, and archived prior pass outputs (up to 10) |
| task table (`table/`) | orchestrator | orchestrator, page, usage | one [record](/modules/store.md) per ticket, schedule, or adopted PR: state, history, PR, plan/questions/discussion, spend, usage, and pending notes |
| publish record (`published/`) | publish | publish | run identity (`issued`), what was pushed/opened/replied, held paths, and partial failures so retries redo only incomplete steps |
| `prs/<repo>-<N>.json` | flow / resolve | flow / resolve | `SeenDraft`, `ReadyAt`, `ReadyHandedOff`, `Risk`, `VerifyAskedAt`, `Unreviewed`, `Adopted`/`Branch`, conflict/sync tracking (`CleanMergeHead`, `DraftSynced`, `ApprovedSyncAt`), `OwnerCommentID`, `AnsweredCommentIDs`, `RoundSeq`, and deduplicated PR review telemetry |
| `<task>.attempts.json` | resolve | resolve | consecutive fix-round failure count on one head commit |
| `context/<lower(id)>/` | hydrator | planner, orchestrator, worker socket | canonical hydrated `bundle.json`, downloaded attachments, and fenced `.md` overflow files |
| `hydrator-mcp.json` | orchestrator (`hydrator mcp sync`) | orchestrator, page | `0600` catalog of active allowlisted/read-only MCP tools with connection details stripped |
| `requests/` & `page.url` | CLI / `serve` | `serve` / `page` | live CLI action requests (`approve`, `retry`, `pause`, `cancel`, `drop`, `adopt`, `model pick`) and the mode-`600` loopback page URL with ephemeral 32-byte key |

Where they live:
- **Work root (`~/.agy-sdlc/work/`):** isolated slot checkouts at
  `~/.agy-sdlc/work/slot-<slot>/<lower(task)>`, the only checkout directory
  `agy` may write in that slot (`SlotSettings` denies sibling slots).
- **State root (`~/.agy-sdlc/state/`):** out of `agy`'s reach via `SlotSettings`
  (`write_file(<state>)` and `read_file(<state>/plans)` denied; note that when
  `sandbox_checks` is off, repo check processes run without Seatbelt and in
  `--shared-user` mode share the owner's OS file access, which is why the
  publisher keeps its own state and re-verifies outputs)
  ([run](/workflows/run.md)): per-task `<task>/{git,out,out.stage,attempts,last-result.json}`,
  hardened bare repo copies in `copies/`, read-only planning checkouts and logs
  in `plans/`, per-slot JSON schemas in `schemas/slot-<slot>-*.json`, and
  worker locks in `locks/`.
- **Staged read-only temp dirs (`/tmp/agy-{ctx,diff,logs}-*`):** task-scoped
  `0700` directories with `0400` SHA-256-verified context attachments, rename/copy-aware
  review diffs, and scrubbed check logs, removed on task exit.
- **Queue (`~/.agy-sdlc/queue/`):** `pending/`, `claimed/`, `done/`, `cancel/`,
  and `rejected/` (plus `paused` marker). When the worker runs as its own user,
  the queue stays private to the orchestrator and the worker reaches it through
  a group-restricted Unix socket (`POST /v1/{requeue,claim,finish,cancelled,attachment}`,
  [queue](/modules/queue.md)).
- **Orchestrator state (`~/.agy-sdlc/orchestrator/`):** `table/`, `published/`,
  `tasks/`, `prs/`, `context/`, `requests/`, `locks/`, `hydrator-mcp.json`, and
  `page.url`.

## Trust boundaries

| Process | Runs agent-written code | Holds | Trusts |
|---|---|---|---|
| **Worker** (`agy-worker serve`, `run` by hand, or `--shared-user` inside `agy-orchestrator serve`) | yes: `agy`, target repo setup and checks (optionally under macOS Seatbelt) | its own sign-ins to `agy` and CodeRabbit, plus SSH agent for clones/fetches alone ([Machine setup](/tooling/machine-setup.md)). Holds **no** GitHub, Jira, or MCP credentials in two-user `agent-runner` mode (`mcp(*)` denied; refuses to start as a user that can read the owner's GitHub login without `--shared-user`). In `--shared-user` mode on a single-user Mac, agent-written checks run as the owner and can read the owner's GitHub login unless narrowed by Seatbelt `sandbox_checks` | nothing `agy` reports and nothing inside `copies/`; reads the working tree directly and verifies remote commits via `ls-remote` |
| **Orchestrator** (`agy-orchestrator serve`, or `publish` / `resolve` by hand) | only with `serve --shared-user` (worker slots); read-only `planner.Agy` and opt-in Layer 2 `hydrator` run with `write_file(*)` and `command(*)` denied and post-run `checkReadOnly` | the owner's GitHub login (`app` mode 8-hour renewing token or `token` mode fine-grained PAT), Jira API token, Teams webhook URL, and local MCP discovery metadata | nothing in webhooks, tickets, worker reports, or worker outputs: publishing independently re-verifies parent commits, 2-parent merges, symlinks, protected/held paths, and credentials, and resolve trusts only owner/CodeRabbit/backed threads and unedited owner comments |

*Why the split:* the worker executes code the agent wrote, with network access,
and a process a check spawns can outlive it. Running as the same OS user as the
owner's GitHub login exposes that login unless separated by a second user
(`agent-runner`) over the Unix socket—or narrowed on a single-user Mac with
`--shared-user` + `sandbox_checks` ([Security](/standards/security.md)).

## By hand

Each worker stage also runs as a standalone command over the same contracts:

```sh
agy-worker run --shared-user --task FILE       # or without --shared-user as agent-runner
agy-worker publish --task FILE                 # needs the owner's GitHub login
agy-worker resolve --repo NAME --pr N [--sync] # plans a round into <state>/tasks/
```

Exit codes: `0` when done (`ready_for_pr`, published, planned, or nothing to
do), `2` when a person is needed (`needs_human` or handoff), `3` when
`agy-worker run` ends `unreviewed` (checks passed without CodeRabbit coverage),
and `1` on error.
