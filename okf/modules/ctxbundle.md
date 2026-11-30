---
type: Package
title: ctxbundle
description: Serializable Layer 1 context-hydrator contract shared across orchestrator, planner, and worker, covering configuration toggles, size limits, HAR credential scrubbing, attachment allowlisting, URL extraction, inline bounding, and prompt formatting.
tags: [context, hydrator, contract]
resource: internal/platform/ctxbundle
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-30T21:00:00Z }
---

# ctxbundle

`internal/platform/ctxbundle` holds the stdlib-only contract shared across
[orchestrator](/workflows/orchestrate.md), [planner](/modules/planner.md), and
[worker](/modules/worker.md) for deterministic Layer 1 native ticket context
hydration ([Architecture tests](/tooling/architecture-tests.md)).

## Configuration and limits

- **`Config`, `NativeConfig`, and `LimitsConfig`:** configure `hydrator` in
  `orchestrator.json`. `NativeConfig` keeps Layer 1 native hydration on by
  default (`!Off` and omitted `*bool` toggles default to `true` for
  `jira_comments`, `jira_links`, `jira_attachments`, `github_comments`,
  `github_links`, and `github_images`). `LimitsConfig` overrides per-file
  (`max_file_mb`, up to 500), per-record (`max_total_mb`, up to 2,000), and
  per-record file count (`max_files`, up to 200) via `EffectiveLimits`.
- **Enterprise defaults:** `50 MiB` per attachment (`DefaultMaxFileBytes`),
  `200 MiB` per record (`DefaultMaxTotalBytes`), `25` files per record
  (`DefaultMaxFiles`), `48 KiB` inline prompt body cap
  (`DefaultMaxInlineBytes`), `8 MiB` staged text cap
  (`DefaultMaxStagedTextBytes`), and `64 MiB` `secretscan` streaming cap
  (`DefaultMaxScanBytes`). Queue-carried bundles stay within
  `MaxInlineJSONBytes` (`64 KiB`).

## Contract and safety helpers

- **`Bundle`, `Item`, `Attachment`, and `Link`:** represent hydrated text items
  (`comment`, `parent`, `link`, `remotelink`, optional overflow `staged_file`),
  staged or skipped attachments (validated by `ValidRecordID` and lowercase
  `ValidAttachmentName`), and non-native `UnresolvedLinks` for manual review.
  `Bundle.Validate` rejects path-traversal names, non-hex SHA-256 digests, and
  duplicate attachment filenames.
- **`SanitizeHAR`:** parses JSON HTTP Archive logs and redacts sensitive headers,
  query parameters, cookies, authorization tokens, and sensitive request/response
  body fields before `secretscan` runs in [hydrator](/modules/hydrator.md).
- **`ClassifyAttachment`:** allows `agy`-readable text/structured files (`.log`,
  `.har`, `.json`, `.txt`, `.md`, etc.), images (`png`, `jpeg`, `webp`, `gif`),
  PDFs (`application/pdf`), audio (`mp3`, `wav`, `m4a`), and video (`mp4`, `mov`,
  `webm`), while classifying archives/executables (`.zip`, `.dmg`, `.exe`, etc.)
  as skipped metadata.
- **`InlineBounded` and `FormatPrompt`:** trim inline text items deterministically
  without dropping attachment manifests, and render a compact markdown summary
  naming any staged read-only file paths under the active context directory.
