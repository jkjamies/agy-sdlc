---
type: Package
title: launchd
description: Keeping the orchestrator running on a Mac as the owner's launchd agent, covering the job's property list, what it passes and what it never does, and the launchctl commands start and stop run.
tags: [macos, launchd, setup, service]
resource: internal/orchestrator/launchd
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T20:45:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# launchd

`internal/orchestrator/launchd` writes a launchd agent of the owner's: the property list
in `~/Library/LaunchAgents/` that says what to run, and the `launchctl`
commands that load and unload it. It only writes and names; the caller,
`agy-orchestrator start` and `stop`, runs the commands
([orchestrate](/workflows/orchestrate.md)), so it is tested on any system.

## The job

`start` runs `serve --page` as `agy-sdlc.orchestrator`:
- **When:** at once, at each login, and again after a failure, but not after
  it stops cleanly. launchd starts it at most once a minute, so one that
  fails at once, on a broken config say, fails once a minute rather than in
  a loop, while one that fails after running longer starts again at once.
- **What:** this binary by its absolute path, with every folder and config
  by its absolute path too, since the job starts elsewhere, and the serve
  flags `start` was given. The page is on `127.0.0.1:8249` unless `--page`
  says otherwise.
- **Its environment:** the terminal's `PATH`, which launchd's own leaves
  Homebrew and the like out of, Gemini's project settings
  (`GOOGLE_CLOUD_PROJECT`, `GOOGLE_CLOUD_LOCATION`,
  `GOOGLE_GENAI_USE_VERTEXAI` and `GOOGLE_APPLICATION_CREDENTIALS`), TLS root
  certificate settings (`NODE_USE_SYSTEM_CA`, `NODE_EXTRA_CA_CERTS`,
  `SSL_CERT_FILE`, `SSL_CERT_DIR`, `REQUESTS_CA_BUNDLE` and `CURL_CA_BUNDLE`,
  with relative CA paths resolved against the invoking directory since the job
  starts in `~/.agy-sdlc`), and the proxy (`HTTPS_PROXY`, `HTTP_PROXY` and
  `NO_PROXY`, in either case).
  No key or token goes in
  the job's file: `start` says when a Gemini API key in the terminal isn't
  passed on, or a proxy whose address holds a user name or password, with a
  scheme or without. The SSH agent the job sees is launchd's own,
  which a Mac's terminals use too unless told otherwise.
- **Its files:** its log is `~/.agy-sdlc/logs/orchestrator.log`, in a folder
  of mode 700, and it works in `~/.agy-sdlc`. It keeps launchd's umask, as a
  terminal's would be, since the repos' checks run under it too and may
  expect it; what must be private is made so by its own mode. The property
  list is mode 600.
- **Refused:** a label with anything but letters, digits, dots and dashes; a
  relative path; and any argument or variable with a control character,
  which a property list can't hold or launchd would read otherwise.

`Program` reads the program back from a job's property list, for
`doctor`'s check of which binary the job runs.

## start and stop

- **`start`** checks the flags and the config first, as `serve` would, the
  interval and a socket's group included, since a job that fails at once
  would fail again each minute. Then it stops the job as it runs
  now, if it does, and waits up to 30 seconds for it to let go of the
  orchestrator's lock. A lock still held belongs to a `serve` started
  otherwise, which `start` won't fight. It writes the job, loads it with
  `launchctl bootstrap gui/<uid>`, waits up to 30 seconds for the page to
  answer, and opens it.
- **Restart,** on the page's setup, checks the configs are ones `serve`
  would start with, then ends `serve` with exit code 75, which launchd
  starts again: at once when it has run a minute, or a minute after it
  started. `serve` knows it runs under launchd by
  `XPC_SERVICE_NAME`, which launchd sets to the job's label; elsewhere the
  page offers no restart.
- **Stop,** on the page's setup, does what `stop` does from inside the
  job: it removes the job's file, so the job doesn't start at the next
  login, then ends `serve` with exit code 0, which launchd doesn't start
  again. The job stays loaded, stopped, until the owner logs out, and
  `start` unloads it before loading it again. A file that won't go keeps
  the orchestrator running, to say so. Outside launchd, Stop ends `serve`
  as Ctrl-C does.
- **`stop`** unloads the job with `launchctl bootout gui/<uid>/<label>`,
  removes its file, so it doesn't start at the next login, waits for the
  lock to be let go, and removes any page link left behind.
- Both are for macOS. Elsewhere, `serve --page` runs under whatever keeps
  services running there.

*Why the link reaches `osascript` on standard input:* it carries the page's
key, and an argument is in every user's `ps`. `open location`, in a script
read from standard input, opens it in the default browser, and nothing but
a link the page wrote is passed.

## Tested where it can be

The property list is parsed back as launchd reads it: the program's
arguments, the environment, and the keys that say when it runs. `start` and
`stop` run against a fake `launchctl` whose `bootstrap` brings the page up,
as the job would. That the job runs under real launchd is for the owner's
Mac.
