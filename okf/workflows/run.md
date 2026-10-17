---
type: Workflow
title: run
description: The worker loop, from checkout to verified patch, with every check the change passes, the outcomes, the budget and the layout on disk.
tags: [worker, loop, agy, coderabbit, verification]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/run
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T23:06:00Z }
---

# run

```sh
agy-worker run --task FILE [--config ~/.agy-sdlc/repos] [--work ~/.agy-sdlc/work]
               [--state ~/.agy-sdlc/state] [--sandbox=true] [--app FILE] [--shared-user]
```

`run` makes one change and verifies it. `agy-worker serve` runs tasks from
the orchestrator's queue the same way, and so does
`agy-orchestrator serve --shared-user`, in its own process
([worker](/modules/worker.md)). The agent edits; everything else in this
concept is plain code in `internal/run`, which decides every outcome.

## Before anything runs

1. **The credential guard.** If this user can read a GitHub credential of
   the owner's, `run` refuses to start, unless `--shared-user` accepts that
   on a single-user machine. That is the owner's login, the one the App
   config at `--app` names or the default at
   `~/.agy-sdlc/secrets/github-user.json` ([CLI](/modules/cli.md)).
2. **Locks.** First the task's lock, then the machine-wide agent lock, both
   taken without waiting ([lock](/modules/lock.md)).
3. **A clean slate.** The task's checkout and state directory are removed and
   recreated.

## The loop

1. **Checkout.** A shallow clone of one branch: the task's `base_ref`, or for
   a resolve task its pull request's branch. The git directory lives at
   `<state>/<task>/git`, outside anything the agent can write
   ([gitx](/modules/gitx.md)). The clone is made through a copy of the
   repository kept between runs, in `<state>/copies/`, so only what changed
   since the last run is fetched. Nothing in the copy is trusted: the run's
   clone must hold the commit the remote names. A resolve task fails if the
   branch's head is no longer the commit its threads were read at. The
   clone gets 10 minutes: a connection that dies mid-clone, as one can
   while the Mac sleeps, would otherwise hold the worker, and every task
   queued behind it, for good.
   - **Always the newest base.** A new task's `base_ref` is a branch name,
     never a commit, so each run starts from the branch's tip as it stands
     when the run begins, however long the task waited, and a retry starts
     from the newest tip again.
   - **The agent never checks out or branches.** It has no git permission,
     and the brief tells it not to commit, push, branch or run any git
     command that changes anything. The publisher makes the
     `agy/` branch from exactly the commit the run started on, so what is
     pushed is what was verified ([publish](/workflows/publish.md)).
2. **Setup.** The repo config's setup commands, such as `npm ci`, each in a
   scrubbed environment. Then every protected path is fingerprinted on disk.
   With `sandbox_checks` in the repo config, setup and every check run in
   macOS's Seatbelt sandbox, where they can't read the owner's secrets
   themselves ([seatbelt](/modules/seatbelt.md)); where there is no Seatbelt, the run
   fails before anything runs.
3. **The brief.** A new task gets the ticket, fenced, and the orchestrator's
   plan when it has one, in a fence of its own and labelled as a suggestion
   the ticket and the repo's instructions outrank. A resolve task gets the
   pull request's text, the threads and the head's checks that failed, each
   fenced, with short IDs (`T1`, `T2`…, and `C1`, `C2`… for the checks) it
   must answer by. Both point the agent at the repo's instruction
   files, list the protected paths and the only commands it may run, and ask
   for a JSON report against a schema ([agy](/modules/agy.md)).
   - **No sign-off in anyone's name.** The brief forbids the agent to add or
     change a verification, approval or sign-off, such as a `verified:`
     entry or a `Signed-off-by:` line, and says to leave one the repository
     calls for to a person. *Why:* the work is in the owner's name, so the
     agent's sign-off reads as the owner's own check. Live on KodalityWasm
     #58, it added a `verified` entry in the owner's name to a doc it
     changed.
4. **Rounds,** at most `max_fix_rounds + 1` of them, in the same `agy`
   conversation. Each round runs the agent, then:

| Check | If it fails |
|---|---|
| exit code `0`, status `SUCCESS`, a conversation ID, structured output with a valid outcome, token usage | `failed`, naming any tool `agy` denied |
| HEAD hasn't moved | `needs_human`: the agent committed or switched branch |
| no protected path changed, by git or by fingerprint | `needs_human` |
| the agent didn't report the ticket blocked | `needs_human`, with its open questions |
| something changed | `failed` if a tool was denied. Else, for a new task, `needs_human`; a fix round that changed nothing has answered its threads, and is `ready_for_pr` without a patch |
| each repo check passes, in order | the end of its log goes back to the agent as the next round's prompt |
| still no protected path changed, now that the checks ran agent code | `needs_human` |
| no symlink in the change | `needs_human` |
| the change adds no credential | `needs_human`, and no patch is written |
| the repo config has the review on, as it does unless `coderabbit_off` is set | `unreviewed`, with the patch the checks passed: no review runs, and nothing goes to CodeRabbit |
| CodeRabbit's review ran and completed in full | `unreviewed`, with the patch the checks passed. A review that failed to start, as with no CLI or one signed out, that crashed or timed out, or that didn't finish is not the agent's fault, so it isn't fed back. One the CLI refused for its rate limit is waited out first, as below |
| no blocking finding | the findings go back to the agent as the next round's prompt |

   **A refused review is waited out.** When the account has used its
   reviews for now, the CLI refuses one, marks the refusal recoverable and
   says how long to wait. The worker waits that long plus 10 seconds, since
   its waits are rounded, and tries again, up to 3 times, as long as the
   wait keeps the run within `max_duration`. A refusal spends no review,
   so it isn't counted against `max_reviews`. *Why:* failing the run would
   make the retry repeat all the agent's work; live on KodalityWasm #55, an
   8-second wait cost a whole run. Every attempt goes in the review's log.
   A refusal that outlasts the waits leaves the change `unreviewed`.

   Before the review the worker packages the patch. After a clean review it
   packages it again and checks protected paths once more. If anything
   changed, the outcome is `needs_human`: a process a check left running
   altered the tree, and the review no longer covers it. Otherwise the outcome
   is `ready_for_pr`, with the exact patch the review saw. A review that
   failed is checked the same way: a tree that moved while it tried means
   the checks don't cover what would go up either.

   **An unreviewed change still goes up.** Its checks passed, and only the
   review is missing, so it becomes a pull request for the owner: a draft
   that stays one until they make it ready ([publish](/workflows/publish.md)).
   *Why:* a review that failed used to fail the run, and a retry repeated
   all the agent's work, up to three times, before the ticket stopped with
   a note; a Mac without the CLI, or a company that doesn't use CodeRabbit,
   could open no pull request at all. A stop that protects something still
   stops: a credential, a protected path, a symlink or a moved HEAD, and a
   review that ran and still blocks once the rounds or reviews run out.

5. **Out of budget.** The outcome is `needs_human`, with the patch for a
   person to inspect, when:
   - the last round still fails;
   - the agent has used `max_tokens` and a fix round would start. A round
     already running finishes, so the cap can be passed by one round's
     worth;
   - the run has taken `max_duration` and a fix round would start. Here too
     a round already running finishes: its agent turn, checks and review;
   - a round passes its checks once the task's `max_reviews` are spent.

Fix-round prompts quote the failure in a fresh fence, at most 24 KB of it.
For a resolve task they also ask for every thread's and check's verdict
again, and the latest answer for each wins.

**A resolve task's threads.** The brief quotes each thread's asks with each
asker's role (the owner, the review bot, a teammate, or another reviewer)
and how a thread someone else started was backed. The agent gives every
thread a verdict and a note:
- `fixed`: its change does what the thread asks; the note says what it
  changed;
- `invalid`: the thread is mistaken, and the agent is sure; the note says
  why, for the reviewer;
- `needs_person`: the thread asks for a choice that is the owner's, the
  agent isn't sure whether it is right, or it can't be done; the note is
  the question. A matter of taste is the owner's to decide: the agent does
  it when the owner asked, and asks when someone else did.

**A resolve task's failing checks.** The brief quotes each check's name and
what it said of itself, in a fence of its own, as the CI's text. The agent
gives each a verdict and a note in the same list: `fixed`, when its change
makes it pass; `invalid`, when the failure isn't this change's doing, such
as a flaky test, an outage or a failure the base branch has too; or
`needs_person`, when it can't tell or can't fix it here. The result keeps
them as `failed_checks` ([task](/modules/task.md)).

The verdicts are claims, so a thread or a check needs a person when the
agent:
- didn't answer it;
- gave a verdict it doesn't have;
- turned it down without saying why;
- says it fixed it in a run that changed nothing.

[publish](/workflows/publish.md) answers each thread and check by its
verdict.

## Outcomes

| Outcome | Exit | Meaning |
|---|---|---|
| `ready_for_pr` | `0` | every check passed and the review was clean |
| `unreviewed` | `3` | every check passed, but no CodeRabbit review covers the change: the repo config turns it off, or it failed to run or to finish. It goes up as a draft for the owner |
| `needs_human` | `2` | the agent couldn't get there within budget, touched something it mustn't, or said the work can't be done as written |
| `failed` | `1` | a tool or the worker failed, independent of the change |

## Budget

- `max_fix_rounds`: 2 by default, 0 to 5. An explicit 0 means no fix rounds.
- `max_tokens`: 2,000,000 by default, 10,000 to 20,000,000, over the whole
  run, from agy's usage block: input plus output, not cache reads. A run that
  reports no usage isn't trusted.
- `max_reviews`: 3 by default, 1 to 6. Each round whose checks pass spends
  one CodeRabbit CLI review, which counts against the account's hourly quota.
  Rounds that fail a check spend none, so with more fix rounds this can bind
  first.
- `agent_timeout`: 20 minutes by default, at most 2 hours, passed to
  `agy --print-timeout`.
- `max_duration`: 2 hours by default, 10 minutes to 12 hours, for the whole
  run from checkout on.
- The budget bounds one run. A run that fails is tried again from the
  start, with a fresh budget. The repo's spend cap bounds a ticket's runs
  together ([orchestrate](/workflows/orchestrate.md)).
- Every step has a limit of its own, since `max_duration` is checked only
  between rounds: the clone and each setup command 10 minutes, each check
  its own timeout, 10 minutes by default, the agent `agent_timeout`, and the
  review 40 minutes.
- The model is the task's, which the orchestrator chooses as it queues the
  task ([orchestrate](/workflows/orchestrate.md)), else the repo config's,
  else `gemini-3.8-flash-high`.

## On disk

```text
~/.agy-sdlc/work/<task>/                 the checkout; agy may write here; removed when the run ends
~/.agy-sdlc/state/<task>/git/            its git directory; removed when the run ends
~/.agy-sdlc/state/<task>/out/result.json the result
~/.agy-sdlc/state/<task>/out/change.patch the patch, when there is one
~/.agy-sdlc/state/<task>/out/logs/       prompts, agy output, setup, checks, reviews
~/.agy-sdlc/state/schemas/               the report schemas passed to agy
~/.agy-sdlc/state/locks/                 lock files
```

Task directories are lowercased. The work root and the state root must be
separate trees: `run` refuses any layout that puts one inside the other,
because `agy` may write anywhere in the work root ([run package](/modules/run.md)).

Once the result is written, the checkout and its git directory are removed,
since publishing reads only the outputs. A KodalityWasm checkout is about
230 MB once `npm ci` has run. `--keep-checkout` on `run` or `serve` leaves
them, for debugging, until the task's next run starts clean.
