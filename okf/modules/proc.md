---
type: Platform-Package
title: proc
description: Process groups and scrubbed environments for every program the framework starts.
tags: [processes, environment, isolation]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/proc
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T15:08:00Z }
---

# proc

`internal/proc` is how the framework starts programs it doesn't trust to clean
up after themselves: `agy`, the CodeRabbit CLI, git, and the repo's setup and
checks.

- `Group(cmd, waitDelay)` puts the command in its own process group. When the
  command's context ends, the whole group is killed, not just the leader.
  `waitDelay` bounds how long `Wait` lingers on pipes a child kept open. The
  command must come from `exec.CommandContext`: the kill runs through its
  `Cancel`, and exec refuses to start a plain command that has one.
- `KillGroup(cmd)` kills anything still running in the group after the
  command exits, such as a preview server a check started.
- `CleanEnv(extra...)` passes through only `PATH`, `HOME`, `USER`, `LOGNAME`,
  `SHELL`, `TMPDIR`, `TERM`, `LANG`, `LC_ALL` and `LC_CTYPE`, plus whatever the
  caller adds. *Why:* everything else, including `SSH_AUTH_SOCK` and any
  token, would be within reach of code the agent wrote.

The tests pin each of these with real processes: a grandchild killed with
its group at a timeout, one a shell left behind killed by `KillGroup`, a
pipe held open that doesn't hang `Wait`, and the variables that pass.

**Limit:** a process can leave its group by starting a new session, and then
it survives `KillGroup`. The worker guards what ships against that by
comparing the patch before and after the review. The process itself is
stopped only by running `run` as a user with nothing to take
([Security](/standards/security.md)).
