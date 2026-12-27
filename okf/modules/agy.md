---
type: Package
title: agy
description: Running Antigravity's CLI headless and deciding whether a run can be trusted, covering the envelope, the report schemas and denied tools.
tags: [agy, antigravity, agent, trust]
resource: internal/platform/agy
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-16T04:36:00Z }
verified:
  - { by: human:jkjamies, at: 2026-11-11T17:00:00Z }
  - { by: agent:antigravity, at: 2026-11-17T04:49:00Z }
---

# agy

`internal/platform/agy` runs one headless turn of Antigravity's CLI (`Run`, `RunWithSteps`
and `RunTurn`):

```sh
agy -p <prompt> --output-format stream-json --json-schema <schema> --print-timeout 0s
    [--model <model>] [--settings <json>] [--sandbox] [--conversation <id>]
```

The package is decomposed across seven cohesive files: `agy.go` (runner,
envelopes, `Problem`, startup retry), `stream.go` (`Parse`, `streamState`,
bounded `lineBuffer`, step usage accumulator), `breadcrumbs.go` (step
breadcrumb formatting, target relativization, progress emission, scrubbing),
`denials.go` (`Denials`, `deniedStepTracker`, `finishTracker`,
`parseDeniedActions`), `model.go` (`Resolve`, `Models`), `schema.go`
(`ReportSchema`, `ResolveSchema`, `ReviewSchema`), and `settings.go` (`ReadOnlySettings*`,
`ReadOnlySlotSettings`, `NoToolsSettings`, `HydratorSettings*`, `VerifySettings*`, `TreeCommandRules`,
`SlotSettings*`).

The model, the sandbox, the inline `--settings` JSON (`Runner.Settings`) and
the conversation are passed only when they are
set, and no other flag is. `--print-timeout 0s` disables `agy`'s static
per-turn cutoff so `Runner` enforces liveness itself: `Timeout` is a sliding
inactivity limit reset whenever `agy` writes an NDJSON event line on stdout
or a chunk on stderr, disarmed once the terminal `result` event arrives so
post-result teardown is never mistaken for a stall, while `MaxDuration`
(`RunTurn` clamps it to a shorter remaining budget when positive) is a hard
wall-clock ceiling on the whole process. When either expires, `Runner` kills
the process group (`proc.Group`) and records `Run.Stalled` or `Run.TimedOut`.
After a normal exit, the group is left alone so `agy` is not cut off if it is
replacing its own binary in the background. A non-zero exit is the run's own
exit code, for `Problem` to judge, and only an `agy` that won't start is an
error. Before a turn begins producing work, `RunTurnOpts` retries transient
pre-turn startup failures (where the context is active, `Stalled == 0`,
`TimedOut == 0`, `len(Denied) == 0`, no `step_update` or `text_delta` arrived, `NumTurns == 0`,
reported token usage is zero, and `Envelope.Error` or `Stderr` indicates a
transient startup or upstream service/transport failure rather than a permanent
CLI, schema, model, or auth error—evaluating `permanentStartupErrors` before
`transientStartupErrors` so overlapping messages never retry, and only when
`ExitCode != 0 || Envelope.Status == "ERROR"`) up to 3 times with backoff `5s`, `15s`, `45s`
via `Runner.Sleep` (clamped against any remaining `MaxDuration` ceiling),
resets per-attempt retained `Stdout`/`Stderr`, and writes scrubbed retry
breadcrumbs when an optional step writer is supplied.

As NDJSON events (`init`, `step_update`, `result`) arrive, `Runner` unwraps
either top-level fields or nested `step_update` payloads (`step_index`,
`state`, `step_type`, `tool_name`, `duration_seconds`, `tool_info.name`,
`tool_info.parameters` such as `Path`/`FilePath`/`Query`/`Pattern`/`toolSummary`,
and intra-turn `usage`), streams compact, workspace-relative, scrubbed progress
breadcrumbs to an optional `io.Writer` (flushed per step, deduplicating repeated
steps while preserving `ACTIVE`, `DONE`, and `ERROR` transitions), and reports
live `TurnProgress` (stage step index/state/tool/target/breadcrumb,
turn-accumulated `Usage` with `TurnDelta: true` on `step_update` events versus
cumulative conversation `Usage` with `TurnDelta: false` on terminal `result`,
and separate single-step `LastStepUsage`) through `TurnOpts.OnProgress` / `RunTurnOpts`
callbacks. Because `agy` emits `step_update.usage` per individual LLM step while
terminal `result.usage` is cumulative across the conversation, `streamState`
(and `Parse`'s fallback on failed/stalled turns without `result`) accumulates
per-step usage into a turn-level sum deduplicated by `step_index` (replacing an
earlier update for the same step rather than double-counting), preserves the
latest single step's usage in `TurnProgress.LastStepUsage`, and marks
`Run.UsageIsTurnDelta = true` whenever fallback populates `Envelope.Usage` from
accumulated `step_update`s rather than a terminal `result`. Breadcrumbs include elapsed time, `conversation_id`, `step_index`,
`step_type` / `tool_name` with concise workspace-relative target metadata
(never raw file contents, tool outputs or prompt text), and the terminal status,
`finished_reason`, token usage and stderr permission denials. Any label (checked
before rune truncation) or breadcrumb line that matches
[secretscan](/modules/secretscan.md) is replaced whole with `[credential withheld]`
before it is written. Retained `Run.Stdout` drops high-volume `text_delta`
fragments outside `result` and caps non-result lines at `1 MiB`
(`maxRetainedStdout`) while retaining terminal `result` payloads up to `16 MiB`
(`maxStreamLineBytes`). Both stdout and stderr are framed line-by-line with a
`16 MiB` per-line ceiling (`maxStreamLineBytes`): any line exceeding the ceiling
drops its buffered bytes and discards until `\n` without retaining oversized
data in RAM (and is never flushed at EOF), resuming cleanly on subsequent lines
while still resetting the stdout sliding inactivity timer once `\n` completes the
discarded line (and never on unterminated fragments).
Retained `Run.Stderr` is capped at `1 MiB` (`maxRetainedStderr`), while
`streamState` frames every stderr chunk incrementally to retain up to `64`
(`maxStreamDenials`) deduplicated, single-line, `240`-rune-bounded,
[secretscan](/modules/secretscan.md)-scrubbed permission denials in `Run.Denied`
and tracks any `"no output produced"` stderr line (`noOutputStderr`) even when
emitted past the `1 MiB` stderr cap. Live `streamState` also tracks `sawFinish` (whether the final `finish` tool or step event ended without `error`, `canceled`, `cancelled`, or `denied`, surviving the `1 MiB` stdout cap so `Parse` trusts `streamState`'s live state over truncated retained stdout), `actionDenied` from
terminal `result` `denied_actions` so `DeniedDetails` extraction survives
`1 MiB` stdout retention even when stderr is empty, and
`lastStepContextTokens` (`max(InputTokens, 0) + max(CacheReadTokens, 0)` on
non-`"result"`, non-`text_delta` `step_update` events when positive) into
`Run.ContextTokens` so the latest single-step active context window survives
the 1 MiB retention cap and is never overwritten by the terminal `"result"`
envelope's cumulative usage. `Parse` accepts both `stream-json` NDJSON
streams (falling back to an earlier `init` or `step_update` `conversation_id`
when `agy` exits before `result`, preserving `streamState`'s pre-extracted
`Run.Denied` (even when empty after discarding oversized stderr lines),
`Run.DeniedDetails`, `sawFinish`, `noOutputStderr`, and positive
`Run.ContextTokens`, and otherwise extracting them from retained `Stderr` and
non-`"result"` `step_update` events—leaving `ContextTokens` `0` when no
`step_update` usage was emitted rather than falling back to cumulative
`Envelope.Usage`) and single-object JSON envelopes, merges scrubbed
`Envelope.DeniedActions` (`denied_actions`) entries into `Run.Denied` (with
fallback `DeniedDetails`), and clears stale `Envelope.StructuredOutput` and
`Run.Report` whenever a denial or `"no output produced"` signal appears
alongside an empty trimmed `Envelope.Response` and `!sawFinish`.
`Usage.BudgetTokens()` returns effective budget-counted tokens (`InputTokens +
OutputTokens + CacheReadTokens / 10` when a breakdown is present, otherwise
clamped `TotalTokens`). When `TurnOpts.MaxTokens > 0`, `streamState` cancels
the turn live as soon as accumulated `stepUsage.total.BudgetTokens()` reaches
`MaxTokens` before a `result` event arrives, setting `Run.TokenBudgetExceeded`
and `Run.TokenLimit`, reporting `agy exceeded <limit> token budget` from
`Run.Problem()`, keeping `stepUsage` fallback with `UsageIsTurnDelta = true`,
and skipping startup retries in `shouldRetryStartup`.

`Run`'s promises have tests of their own. The test binary stands in for
`agy`, records the arguments, environment and directory it was started
with, and answers as each test tells it, including multi-event streams,
stalled process groups, mid-turn `MaxTokens` cancellations, and chattering turns
that hit `MaxDuration`.

## Which model a run uses

A turn's JSON names no model, so `Resolve` asks:

```sh
agy -p /model --output-format json [--model <model>]
```

agy answers its own `/model` command in print mode without starting a turn,
so it spends no quota, and says what the name resolves to: `id`, `label` and
`effort` under `command.data`, as `gemini-3.8-flash` resolves to
`gemini-3.8-flash-high`, "Gemini 3.8 Flash (High)", `high`. Without
`--model` it names agy's own default. It runs in the scrubbed environment,
within 30 seconds, and an answer that isn't `SUCCESS`, or names no model,
is an error.

`Runner.Models(ctx, dir)` lists the models agy can run, with `agy models`,
each one's ID and label, for `model list` and the page's models list. It
starts no turn and spends no quota, but agy asks its service, so it needs
the network and agy's sign-in. A line that names no model, such as the one
saying it is fetching them, is skipped, and a list of none is an error.

## When a run can be trusted

`Run.Problem()` returns why it can't, or nothing, in this order:

1. `Stalled > 0` (`agy stalled for <d> without output`);
2. `TimedOut > 0` (`agy exceeded <d> max duration`);
3. the exit code isn't `0` (appending `": " + detail` from `Envelope.ErrorDetail()`,
   which extracts string or `{"message": ...}` error payloads, collapses
   whitespace to one line, replaces credential matches via
   [secretscan](/modules/secretscan.md) with `[credential withheld]`, and
   bounds to 160 runes);
4. the envelope's `status` isn't `SUCCESS` (likewise appending `": " + detail`
   when present);
5. there's no `conversation_id`, without which a fix round would start a
   conversation that never saw the brief's rules;
6. there's no structured output (`!Envelope.HasStructuredOutput()`, trimming whitespace and rejecting `null` or cleared stale output);
7. the report's `outcome` isn't `done` or `blocked`;
8. there's no `usage` block, without which the task's token budget couldn't
   be kept. It gives `input_tokens`, `output_tokens`, `thinking_tokens`,
   `cache_read_tokens` and `total_tokens`. The total is input plus output,
   and thinking is counted in output: the runs on record add up so. Cache
   reads can be many times the total and aren't in it.

*Why so many checks:* headless `agy` soft-denies a tool it lacks permission
for. The run exits `0`, stderr says the tool was auto-denied, and a denied
command can end the turn with no output at all—or, on a resumed conversation,
replay the previous turn's `structured_output` alongside `"status": "SUCCESS"`,
an empty `"response"`, `"denied_actions"`, and no `finish` step. `Denials` reads raw stderr lines containing `"denied"` (extracting `X` when
`required the "X" permission` matches, or trimming the line verbatim), while
`streamState`'s incremental stderr framing (surviving the `1 MiB`
`maxRetainedStderr` cap) deduplicates, caps at `64`, bounds to `240` runes, and
scrubs entries via [secretscan](/modules/secretscan.md) into `Run.Denied` so
the worker can name the cause, and `Parse` preserves pre-extracted stream
denials rather than overwriting them from capped `Run.Stderr` while merging
scrubbed string or object entries from `Envelope.DeniedActions` (`denied_actions`).
When `len(Run.Denied) > 0`, `streamState` (surviving the 1 MiB `maxRetainedStdout`
cap) and `Parse`'s fallback also populate `Run.DeniedDetails` with up to 4
deduplicated, single-line, 240-rune-bounded
tool/command details (`run_command` `CommandLine`/`command_line`/`Command`/`command`,
MCP `ServerName`/`ToolName`, or file/query target metadata) from failed or
uncompleted `step_update` tool steps (preferring steps matching `Run.Denied`,
then other uncompleted tool steps, and falling back to the last completed step
matching `Run.Denied`, or `denied_actions` payload details when no `step_update`
matched), scanning each raw detail with
[secretscan](/modules/secretscan.md) (`secretscan.Found`) before truncation and
replacing matches with `[credential withheld]`. `Run.Denied` itself remains
clean permission names for backward compatibility. When a denial (`len(Run.Denied) > 0`
or non-null `Envelope.DeniedActions`) or `"no output produced"` stderr line is
paired with empty trimmed `Envelope.Response` and a missing or failed final `finish` step,
`Parse` clears `Envelope.StructuredOutput` and `Run.Report` so `Run.Problem()`
rejects the aborted turn instead of trusting stale prior-turn output.

Even a trusted report isn't evidence: a resumed conversation can return its
previous turn's report unchanged if the turn completes normally without producing
a new one. The worker records the report and reads the working tree for itself.

## Session-scoped `--settings` isolation

`agy` evaluates tool permissions strictly as `Deny > Ask > Allow` for each
invocation, where inline `--settings <json>` overrides global
`~/.gemini/antigravity-cli/settings.json`'s `permissions.deny` for that session
alone (so `ReadOnlySettings*` and `SlotSettings*` explicitly retain `mcp(*)` in
`deny`, while `HydratorSettings` omits `mcp(*)` to allow exact
`mcp(<server>/<tool>)` entries):
- **`ReadOnlySettings()`** and **`ReadOnlySettingsWithDirs(stateRoot, workRoot, readOnlyDirs...)`**
  return inline `--settings` JSON denying `write_file(*)`, `command(*)` and
  `mcp(*)`, used by [planner](/modules/planner.md) so read-only routing, triage
  and planning passes cannot write files, run commands or invoke MCP servers
  even when `settings.json` allows writes in the work root and `agent_may_run`
  commands, while `ReadOnlySettingsWithDirs` shares `readOnlyDirRules` with
  `SlotSettingsForMode` to open staged read-only context directories (such as
  `/tmp/agy-ctx-*`) safely.
- **`NoToolsSettings()`** returns inline `--settings` JSON with
  `"toolPermission": "request-review"`, an explicit empty `"allow": []` array
  (clearing any global `permissions.allow`), and `"deny"` covering `*`,
  `bash(*)`, `command(*)`, `read_file(*)`, `write_file(*)`, `mcp(*)`,
  `execute_url(*)`, `read_url(*)`, and `download_url(*)`, used by tool-free
  headless turns such as bare-mirror `RouteStage` and `flow.DefaultPRAuthor`.
- **`HydratorSettings(allowedMCPTools)`** and
  **`HydratorSettingsWithScope(allowedMCPTools, HydratorReadScope)`** return
  inline `--settings` JSON for orchestrator-side headless MCP context hydration
  passes: both set `"toolPermission": "request-review"` (preventing a global
  `"always-proceed"` policy from auto-approving unlisted MCP tools), reject
  empty sets, wildcards (`*`, `server/*`), and malformed `server/tool`
  specifiers via `ctxbundle.ParseMCPTool`, allow exact `mcp(<server>/<tool>)`
  entries (supporting both standalone `server/tool` and plugin
  `<plugin>_<server>/<tool>` names), and omit `mcp(*)` from `deny` (since inline
  `mcp(*)` in `deny` overrides exact `mcp(<server>/<tool>)` allows; global
  `settings.json`, `ReadOnlySettings*`, and `SlotSettings*` keep
  `"deny": ["mcp(*)"]`). `HydratorSettings` denies `write_file(*)`, `command(*)`,
  `read_file(*)`, `read_url(*)`, `execute_url(*)`, and `download_url(*)` for
  empty-dir runs; `HydratorSettingsWithScope` opens `read_file` strictly to the
  active read-only planning `Checkout` and validated `ReadOnlyDirs` (e.g.
  `/tmp/agy-ctx-*`, resolving symlinks and macOS `/tmp` `<->` `/private/tmp`
  aliases) while denying `write_file(*)`, `command(*)`, `read_url(*)`,
  `execute_url(*)`, `download_url(*)`, secret-shaped globs (`.env*`, `**/.env*`,
  `*.pem`, `**/*.pem`, `*.key`, `**/*.key`), `<work>`, `<own>`, and `<state>`
  wholesale whenever no checkout sits inside `<state>` (including when
  `Checkout` contains `<state>`, where `read_file(<state>)` transitively covers
  `<state>/plans` under `Deny > Allow`), or non-checkout subdirectories and siblings under `<state>`
  (denying `copies`, `locks`, `schemas`, `logs`, `table`, `queue`, `context`,
  walking every directory level from `<state>` to `Checkout` to deny siblings,
  and explicitly denying `<state>/plans/<plan-dir>/git` even before it exists)
  when `Checkout` sits beneath `<state>` (rejecting checkouts overlapping
  `<work>`/`<own>` or equal to `<state>`/`<state>/plans`).
- **`VerifySettings(allowedMCPTools)`**, **`VerifySettingsWithDirs(...)`**, and
  **`VerifySettingsWithOptions(allowedMCPTools, VerifyOptions)`** return inline
  `--settings` JSON for blind UI verifier and reproducer turns
  ([verifier](/modules/verifier.md)): they set `"toolPermission": "request-review"`,
  allow only exact `mcp(<server>/<tool>)` entries, omit `mcp(*)` from `deny`,
  and deny `write_file(*)`, `command(*)`, `read_url(*)`, and `download_url(*)`
  (plus `read_file(*)` when `ReadOnlyDirs` is empty, or scoped `read_file` with
  secret/state/work denies when `ReadOnlyDirs` is provided). When `AllowedExecuteURLs`
  is empty (Maestro), `execute_url(*)` stays in `deny`; for web Playwright
  sessions, validated exact `host[:port]` entries derived from
  `uiverify.EffectiveAllowedOrigins` are emitted as `execute_url(<host>)` allows
  with `execute_url(*)` omitted from `deny` so `playwright/browser_navigate` can
  reach the allowed origin(s) while `request-review` auto-denies all other hosts.
- **`SlotSettings(workRoot, stateRoot, taskID, slot, maxSlots, readOnlyDirs...)`**
  and **`SlotSettingsForMode(sandbox, ...)`**
  return inline `--settings` JSON for worker slot `1..maxSlots`
  ([worker](/modules/worker.md)): they validate `taskID` (`task.ValidID` when
  non-empty) and allow `write_file(<workRoot>/slot-<slot>/<lower(taskID)>)`
  (or `write_file(<workRoot>/slot-<slot>)` when `taskID` is empty, omitting
  trailing slashes so `agy`'s `exebox` Seatbelt sandbox mounts the active
  checkout read-write even when `<workRoot>` sits inside a dot-directory such as
  `~/.agy-sdlc/work`),
  `TreeCommandRules()` when `sandbox` is `true` (omitted under `--sandbox=false`
  when `exebox` Seatbelt is inactive; six anchored `command(regex:...)` rules permitting
  standalone repo-relative read-only navigation/search—`ls` (optional combined/repeated
  `-[1alFR]+` flag groups, optional repo-relative paths including `.`),
  `find <dir> [-maxdepth N] [-mindepth N] [-type f|d] [-name <exact>]` (allowing `.`), and
  `grep` (one or more flag groups matching `-[rnliEFwc]+`, `-[rnliEFwc]+[ABC] ?[0-9]+`, or standalone `-[ABC] ?[0-9]+` numeric context-line flags, optional `--`, `'pattern'`,
  and repo-relative paths including `.`; accepting
  unquoted safe tokens, single-quoted `'...'` patterns excluding `'`, and safe
  double-quoted `"..."` patterns excluding `"`, `$`, `` ` ``, `\`, and `!`,
  limited to printable ASCII—forbidding non-ASCII, control characters and
  newlines—and forbidding leading `-` on quoted patterns unless `--` precedes
  the pattern so shell quote stripping cannot smuggle `grep` options)—and tree edits
  `mkdir [-p]`, `mv [-f] <src>... <dst>` (requiring `>= 2` path operands), and
  `rm -f|-rf|-fr` (all three forbidding `.`)—requiring `-f` on `rm` and at
  least one path operand on `grep` so headless `run_command` never hangs on an
  interactive prompt or stdin, and excluding `-L`, `-H`, and `grep -R` symlink
  dereferencing—with no leading `-`/`/`/`~`, no `..` or case-insensitive `.git`
  path segment, and no globs, quotes outside `grep` patterns, or shell metacharacters, so worker runs
  can list directories, locate files, grep symbols/imports, reorganize
  directories, rename or move files, and delete obsolete files without editing
  `settings.json`),
  plus `read_file(<dir>)` for any clean absolute worker-staged read-only
  directory passed in `readOnlyDirs` (resolving symlinks and macOS `/tmp`
  `<->` `/private/tmp` aliases regardless of which spelling was passed,
  refusing paths overlapping `<stateRoot>`, `<workRoot>`, or
  any slot, and adding `write_file(<dir>)` to `deny`), plus (when `sandbox` is
  `true`) deduplicated `regexp.QuoteMeta`-escaped
  `command(regex:^ls( -[1alFR]+)*( <quoted>(/(<relPathExpr>)?)?)+$)` allow rules
  for each validated shell-safe directory (`[A-Za-z0-9_./:@+-]`, no `.git`
  segment; omitted when `sandbox` is `false` and never added to
  `ReadOnlySettingsWithDirs` or `HydratorSettingsWithScope`), and denies `mcp(*)`,
  `write_file(<workRoot>/slot-<j>)` and
  `read_file(<workRoot>/slot-<j>)` for every sibling slot `j != slot`
  (`1..maxSlots`), plus `read_file(<stateRoot>/plans)` and
  `write_file(<stateRoot>)`. *Why:* `settings.json` keeps host paths outside
  `<workRoot>` closed by default and holds a single top-level
  `write_file(<workRoot>/)` rule so changing concurrency never requires rewriting
  `settings.json`, while each worker slot's `--settings` restricts the agent's
  own tool calls and Seatbelt mounts to its active task checkout so a
  prompt-injected agent cannot read host secrets, a sibling slot's checkout, or
  an in-flight planning checkout. Setup and check commands that the worker runs
  are not covered by these settings.

## The report schemas

`ReportSchema` asks for `outcome` (`done` or `blocked`), `summary`,
`files_changed`, `checks_run` and, optionally, `open_questions`,
`reachability_notes` (concise route, role, feature-flag, or selector hints
discovered while implementing that help the blind UI verifier reach affected
screens without changing verification assertions), and `findings`
(one `{ id, verdict, note }` per local CodeRabbit CLI finding from `F1`…, with
`verdict` one of `fixed`, `invalid` and `needs_person`).
`ResolveSchema` adds `threads`, one `{ id, verdict, note }` per review
thread (`T1`…), failing check (`C1`…), or top-level owner pull-request comment
(`P1`…), with `verdict` one of `fixed`, `invalid` and `needs_person` (sharing the
same `findings` and `reachability_notes` definitions when local CLI review or UI
verification runs on a resolve task).
The worker writes them to slot-private paths
`<state>/schemas/slot-<slot>-<schema>.json` (so concurrent `new` and `resolve`
slots never overwrite each other's schema) and passes the path to
`--json-schema`. Every schema node declares its `"type"` (including `"type":
"string"` on `"enum"` properties, which Gemini's `functionDeclaration`
validator requires), and tests check both that invariant and that the two
schemas stay in agreement.
