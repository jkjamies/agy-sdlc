---
type: Platform-Package
title: proc
description: Process groups and scrubbed environments for every program the framework starts.
tags: [processes, environment, isolation]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/proc
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T00:00:00Z }
---

# proc

`internal/proc` is how the framework starts programs it doesn't trust to clean
up after themselves: `agy`, the CodeRabbit CLI, git, and the repo's setup and
checks.

- `Group(cmd, waitDelay)` puts the command in its own process group. When the
  command's context ends, the whole group is killed, not just the leader.
  `waitDelay` bounds how long `Wait` lingers on pipes a child kept open.
- `KillGroup(cmd)` kills anything still running in the group after the
  command exits, such as a preview server a check started.
- `CleanEnv(extra...)` passes through only `PATH`, `HOME`, `USER`, `LOGNAME`,
  `SHELL`, `TMPDIR`, `TERM`, `LANG`, `LC_ALL` and `LC_CTYPE`, plus whatever the
  caller adds. *Why:* everything else, including `SSH_AUTH_SOCK` and any
  token, would be within reach of code the agent wrote.

**Limit:** a process can leave its group by starting a new session, and then
it survives `KillGroup`. The worker guards what ships against that by
comparing the patch before and after the review. The process itself is
stopped only by running `run` as a user with nothing to take
([Security](/standards/security.md)).
