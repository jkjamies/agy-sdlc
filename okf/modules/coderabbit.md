---
type: Platform-Package
title: coderabbit
description: Running the CodeRabbit CLI in agent mode and reading its NDJSON stream, covering when a review counts as complete and which findings block.
tags: [coderabbit, review, ndjson]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/coderabbit
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T00:00:00Z }
---

# coderabbit

`internal/coderabbit` runs one review of the working tree against the base
commit, including untracked files:

```sh
coderabbit review --agent --base-commit <sha> --include-untracked
```

The worker passes it the checkout's trusted git directory through the
environment, and `CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true` so the CLI can't
update mid-run. The timeout is 40 minutes.

## The stream

Agent mode prints one JSON event per line. `review_context` and `heartbeat`
are ignored. A `finding` carries `severity`, `fileName`, `startLine`,
`endLine`, `title`, `comment` and `codegenInstructions`. `complete` carries
`status`, `outcome`, `findings` and, in some versions, `unreviewedFileCount`.
`error` carries `errorType` and `metadata`. A rate limit, for example, comes
as `errorType: rate_limit` with a `waitTime`. Unknown event types are
ignored, so newer CLI versions don't break the parser.

## When a review counts

`Incomplete()` fails closed, so a review counts only when none of these hold:

- the stream couldn't be read, or any line or finding didn't parse;
- an `error` event arrived;
- there was no `complete` event, or the exit code wasn't `0`;
- the status isn't `review_completed`, or the outcome is `failed`;
- any file went unreviewed;
- the number of findings that arrived differs from the count `complete`
  reports.

*Why:* anything the parser had to drop could have been a blocking finding.
An incomplete review isn't fed back to the agent as something to fix: it says
nothing about the change.

## Which findings block

`Blocking` returns findings whose severity the repo config lists, compared
case-insensitively after trimming. Findings with a severity CodeRabbit
doesn't document block too, so a renamed level can't slip through. The
documented severities are `critical`, `major`, `minor`, `trivial`, `info` and
`none`.
