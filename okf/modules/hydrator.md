---
type: Package
title: hydrator
description: Orchestrator-side deterministic Layer 1 context hydrator and canonical cache store, downloading bounded Jira and GitHub attachments, scrubbing HAR captures and secrets, spilling oversized items, and staging read-only bundles.
tags: [context, hydrator, orchestrator]
resource: internal/orchestrator/hydrator
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-30T21:00:00Z }
---

# hydrator

`internal/orchestrator/hydrator` executes Layer 1 deterministic native ticket
context hydration on the orchestrator side ([Security](/standards/security.md)).
The worker never receives Jira or GitHub tokens or calls external APIs; it
consumes only the scrubbed, cached bundle and SHA-256-verified read-only files.

## Canonical store

`Store` persists one canonical cache directory per record under
`<own>/context/<lower(record-id)>/` (`bundle.json` and `attachments/`), opened and
written atomically with `os.OpenRoot` regular-file verification:
- **`Load` and `Save`:** load or persist validated `ctxbundle.Bundle` state.
- **`FetchAttachment`:** copies a cached attachment with bounded `io.LimitReader`
  for local `--shared-user` worker staging and serves [queue](/modules/queue.md)
  `POST /v1/attachment/<claim>/<name>` downloads.
- **`Stage`:** creates a temporary `/tmp/agy-ctx-*` directory (`0700`), copies
  each non-skipped attachment, verifies its SHA-256 digest (failing closed on
  mismatch), and sets file mode `0400` for read-only [planner](/modules/planner.md)
  inspection.
- **Pruning:** [flow](/modules/flow.md) cleans `<own>/context/<lower(record-id)>/`
  in both `Dirs.Prune` and `Dirs.ClearReset`.

## Layer 1 native hydration

`Hydrator.Hydrate` hydrates `jira` (`tickets.JiraHydrateData` / `DownloadAttachment`)
and `github` (`tickets.GitHubHydrateData` / `DownloadImage`) tickets alongside any
extra feedback text (such as `approval` Q&A or `/replan` replies):
- deduplicates previously downloaded attachments by source key and preserves
  unique filenames across truncated hashes;
- runs `ctxbundle.SanitizeHAR` on `.har` logs and streams text files up to
  `MaxScanBytes` (`64 MiB`) through [secretscan](/modules/secretscan.md),
  clipping head and tail to `8 MiB` inside a randomized fence (`0400`/`0600`)
  and withholding files that leak credentials or exceed the scan budget;
- verifies image/PDF/audio/video magic bytes before accepting media attachments;
- spills oversized inline text bodies into randomly fenced `.md` attachments so
  the queue item fits within `ctxbundle.MaxInlineJSONBytes` (`64 KiB`); and
- records remaining unrecognized HTTPS URLs in `UnresolvedLinks`.
