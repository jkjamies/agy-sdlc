---
type: Package
title: proc
description: Process groups and scrubbed environments for every program the framework starts.
tags: [processes, environment, isolation]
resource: internal/platform/proc
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-14T15:08:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# proc

`internal/platform/proc` is how the framework starts programs it doesn't trust to clean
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
  `SHELL`, `TMPDIR`, `TERM`, `LANG`, `LC_ALL`, `LC_CTYPE`, the local SDK
  toolchain directories `ANDROID_HOME`, `ANDROID_SDK_ROOT`, `JAVA_HOME`, and
  `DEVELOPER_DIR`, and the TLS root
  certificate variables `NODE_USE_SYSTEM_CA`, `NODE_EXTRA_CA_CERTS`,
  `SSL_CERT_FILE`, `SSL_CERT_DIR`, `REQUESTS_CA_BUNDLE` and `CURL_CA_BUNDLE`,
  plus whatever the caller adds, resolving any relative CA certificate file or
  `SSL_CERT_DIR` entry against the current working directory so child processes
  started in another directory keep the same root trust. *Why:* everything else,
  including `SSH_AUTH_SOCK`, `OPENSSL_CONF` (which can load engine code) and any
  token, would be within reach of code the agent wrote, while enterprise TLS
  inspection needs custom root certificate settings to pass through.

The tests pin each of these with real processes: a grandchild killed with
its group at a timeout, one a shell left behind killed by `KillGroup`, a
pipe held open that doesn't hang `Wait`, and the variables that pass.

**Limit:** a process can leave its group by starting a new session, and then
it survives `KillGroup`. The worker guards what ships against that by
comparing the patch before and after the review. The process itself is
stopped only by running `run` as a user with nothing to take
([Security](/standards/security.md)).
