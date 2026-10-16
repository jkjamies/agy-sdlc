---
type: Platform-Package
title: run package
description: The loop behind agy-worker run, covering Execute, the layout of work and state roots, the injectable effects, and the brief and feedback prompts.
tags: [worker, loop, prompts, layout]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/run
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T04:36:00Z }
---

# run package

`internal/run` holds the loop that [run](/workflows/run.md) describes end to
end. This concept covers its API and the choices inside it.

## API

- `Execute(ctx, task, config, layout, deps) (task.Result, error)` runs one
  task and writes `result.json`, the patch and the logs. The error is non-nil
  only when `result.json` couldn't be written; every other problem is an
  outcome.
- `NewLayout(work, state)` creates both roots and resolves them to real
  absolute paths. It refuses any arrangement where one is inside the other,
  as `Overlap` judges it, and it fails closed on any error.
- `Within(path, dir)` and `Overlap(a, b)` go by what paths name, not how
  they are spelled. Each ancestor of the path, as written and with links
  resolved, is matched against the directory by identity, so no link,
  mount, firmlink or difference of case on a case-insensitive disk hides
  one inside the other, and `/` holds everything. A path that doesn't exist
  yet is judged by its nearest ancestor that does. The orchestrator uses
  them to keep what it trusts out of the work root
  ([Security](/standards/security.md)).
- `Layout.For(id)` gives a task's checkout, its own state directory, and the
  git and output directories in it, with lowercased names. Once a run's
  result is written, its checkout and git directory are removed, unless
  `Layout.KeepCheckout` says to leave them.
- `Deps` are the effects: the agent, which runs a turn and says which model
  it runs on, the reviewer, clone, exec, the clock, and the sleep that waits
  out a review the CLI refused for its rate limit.
  `DefaultDeps` wires the real ones, and tests replace them all. `Sandbox`,
  when the worker has one, wraps each setup command and check for a repo
  that sets `sandbox_checks` ([seatbelt](/modules/seatbelt.md)). The run
  wraps every one before anything runs, and fails if any can't be, or if
  there is no `Sandbox`.
- The real exec runs a setup command or a check in the checkout, with exactly
  the environment it is given, and logs its output and errors. It runs in
  its own group, which is stopped at the command's timeout and killed once
  the command exits, so nothing it started outlives it. Tests of its own
  hold it to that.

## Prompts

- **`brief`** (new tasks) and **`resolveBrief`** (fix rounds):
  - They state the rules of the run: edit the working tree only, never use
    git to change anything, keep away from the protected paths, run only the
    listed commands, and answer with the JSON the schema asks for.
  - They point at whichever instruction files exist in the checkout.
  - *Why the commands are listed:* headless agy ends its turn with no result
    when a command is refused.
- **A task's plan,** when it has one, follows the ticket in a fence of its
  own. It is labelled as a suggestion that the ticket and the repository's
  instructions outrank.
- **`fenced`** wraps untrusted text in `<<<LABEL-<random>` and
  `LABEL-<random>>>>`. The random part is 26 characters, 130 bits, from
  `crypto/rand`'s `Text` for each fence, and any copy of the marker is
  stripped from the text, so text can't close its own fence and append
  instructions.
- **`checkFeedback` and `reviewFeedback`** quote a failed check's last 8 KB of
  log, or the blocking findings, at most 24 KB, as a fenced report of problems.
  The prompt says not to run anything the report suggests.
- **`ThreadReminder`** follows every fix-round prompt of a resolve task, so
  the final answer covers every thread.

## Inside the loop

- **The model.** Before the first round the run asks the agent which model
  its rounds run on, through [agy](/modules/agy.md)'s `Resolve`, and the
  result names it. It asks in the task's own state directory, not the
  checkout, so nothing the repository holds is read for it. An answer that
  doesn't come stops nothing: the result names no model, and `model.log`
  says why. Each round's tokens are kept by kind too, as agy reported them,
  while its budget counts input and output.
- **Fingerprints.** A sha256 of every file under each protected path, taken
  straight off disk after setup and compared after every step. `**/name`
  patterns are left to the git-based check.
- **Patches.** `gitx.Patch` stages the tree into the worker's own index and
  diffs it in binary against the base. For a ready result, the patch packaged
  before the review is the one written, after an identical patch is packaged
  again once the review is done.
- **Writes.** `result.json` and `change.patch` are written through a
  temporary file and a rename. Logs are mode 600.
- **Thread outcomes.** For a resolve task, each thread's latest answer from
  the agent, keyed by its `T` ID. A thread never answered counts as not fixed,
  with a note saying so, and IDs the agent invents are ignored.
