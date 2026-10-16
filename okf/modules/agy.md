---
type: Platform-Package
title: agy
description: Running Antigravity's CLI headless and deciding whether a run can be trusted, covering the envelope, the report schemas and denied tools.
tags: [agy, antigravity, agent, trust]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/agy
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T04:36:00Z }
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

1. the exit code isn't `0`;
2. the envelope's `status` isn't `SUCCESS`;
3. there's no `conversation_id`, without which a fix round would start a
   conversation that never saw the brief's rules;
4. there's no structured output;
5. the report's `outcome` isn't `done` or `blocked`;
6. there's no `usage` block, without which the task's token budget couldn't
   be kept. It gives `input_tokens`, `output_tokens`, `thinking_tokens`,
   `cache_read_tokens` and `total_tokens`. The total is input plus output,
   and thinking is counted in output: the runs on record add up so. Cache
   reads can be many times the total and aren't in it.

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
