---
type: Platform-Package
title: agy
description: Running Antigravity's CLI headless and deciding whether a run can be trusted, covering the envelope, the report schemas and denied tools.
tags: [agy, antigravity, agent, trust]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/agy
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T02:12:00Z }
---

# agy

`internal/agy` runs one headless turn of Antigravity's CLI:

```sh
agy -p <prompt> --output-format json --json-schema <schema> --print-timeout <t>
    [--model <model>] [--sandbox] [--conversation <id>]
```

The model, the sandbox and the conversation are passed only when they are
set, and no other flag is. The prompt is one argument, never seen by a
shell. The environment is scrubbed to a short allowlist plus the runner's
own additions, and the process runs in the checkout, in its own group. That
group is killed only on timeout: after a normal exit, `agy` may still be
replacing its own binary in the background, and that must not be cut off.
A non-zero exit is the run's own exit code, for `Problem` to judge, and only
an `agy` that won't start is an error.

`Run`'s promises have tests of their own. The test binary stands in for
`agy`, records the arguments, environment and directory it was started
with, and answers as each test tells it.

## When a run can be trusted

`Run.Problem()` returns why it can't, or nothing, in this order:

1. the exit code isn't `0`;
2. the envelope's `status` isn't `SUCCESS`;
3. there's no `conversation_id`, without which a fix round would start a
   conversation that never saw the brief's rules;
4. there's no structured output;
5. the report's `outcome` isn't `done` or `blocked`;
6. there's no `usage` block, without which the task's token budget couldn't
   be kept. Its `total_tokens` is input plus output; cache reads, reported
   apart, can be many times that and aren't in it.

*Why so many checks:* headless `agy` soft-denies a tool it lacks permission
for. The run exits `0`, stderr says the tool was auto-denied, and a denied
command can end the turn with no output at all. `Denials` reads those stderr
lines (`required the "X" permission`) so the worker can name the cause.

Even a trusted report isn't evidence: a resumed conversation has returned its
previous turn's report unchanged. The worker records the report and reads the
working tree for itself.

## The report schemas

`ReportSchema` asks for `outcome` (`done` or `blocked`), `summary`,
`files_changed`, `checks_run` and, optionally, `open_questions`.
`ResolveSchema` adds `threads`, one `{ id, verdict, note }` per review
thread, with `verdict` one of `fixed`, `invalid` and `needs_person`.
The worker writes them to `<state>/schemas/` and passes the path to
`--json-schema`. A test keeps the two schemas in agreement.
