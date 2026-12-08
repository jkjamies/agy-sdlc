---
type: Package
title: ctxbundle
description: Serializable native context-hydrator contract shared across orchestrator, planner, and worker, covering attachment size limits, HAR credential scrubbing, attachment allowlisting, URL extraction, inline bounding, and prompt formatting.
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
[worker](/modules/worker.md) for deterministic native ticket context hydration
([Architecture tests](/tooling/architecture-tests.md)). Native hydration is always
enabled for Jira and GitHub tickets without boolean feature toggles.

## Configuration and limits

- **`Config`, `LimitsConfig`, and `MCPConfig`:** configure `hydrator` in
  `orchestrator.json` (decoded strictly under `DisallowUnknownFields`, rejecting
  unknown keys). `LimitsConfig` overrides per-file (`max_file_mb`, up to
  `MaxConfigFileMB` = 500), per-record (`max_total_mb`, up to
  `MaxConfigTotalMB` = 2,000), per-record file count (`max_files`, up to
  `MaxConfigFiles` = 200), and live MCP turn token ceiling (`max_tokens`, up to
  `MaxConfigTokens` = 10,000,000) via `EffectiveLimits`. `MCPConfig` stores
  global opt-in per-server exact `server/tool` allowlists (`servers[].name` and
  `servers[].tools`, all off by default and omitted when empty), validated by
  `ValidMCPServer`, `ValidMCPTool`, `ParseMCPTool`, and `BuildMCPConfig`
  (rejecting wildcards `*`, duplicate servers/tools, path traversal `..`, and
  malformed identifiers).
- **`MCPCatalog`, `MCPServer`, and `MCPTool`:** shared pure-data catalog types
  describing discovered standalone (`MCPSourceStandalone`) and `<plugin>_<server>`
  plugin (`MCPSourcePlugin`) MCP servers, their status constants
  (`MCPStatusEnabled`, `MCPStatusDisabled`, `MCPStatusConnected`,
  `MCPStatusDisconnected`, `MCPStatusUnknown`), and their cached tool schemas
  (`ReadOnlyHint` from MCP annotations or conservative name classification,
  `StaleCacheDirs` count, and sanitized `Warnings`, omitting commands, URLs,
  headers, and env values).
- **Enterprise defaults:** `50 MiB` per attachment (`DefaultMaxFileBytes`),
  `200 MiB` per record (`DefaultMaxTotalBytes`), `25` files per record
  (`DefaultMaxFiles`), `500,000` tokens per MCP hydration turn
  (`DefaultMaxTokens`), `48 KiB` inline prompt body cap
  (`DefaultMaxInlineBytes`), `8 MiB` staged text cap
  (`DefaultMaxStagedTextBytes`), and `64 MiB` `secretscan` streaming cap
  (`DefaultMaxScanBytes`). Queue-carried bundles stay within
  `MaxInlineJSONBytes` (`64 KiB`).

## Contract and safety helpers

- **`Bundle`, `Item`, `Attachment`, and `Link`:** represent hydrated text items
  (`comment`, `parent`, `link`, `remotelink`, `mcp`, optional non-URL lookup
  `ref`, optional overflow `staged_file`, and `truncated`), staged or skipped
  attachments (validated by `ValidRecordID` and lowercase `ValidAttachmentName`,
  with `Bundle.HasNonOverflowAttachments` distinguishing ticket attachments from
  internal `overflow:` `.md` spill files), persisted `MCPFingerprint` (SHA-256
  gating redundant MCP passes), and non-native `UnresolvedLinks` for manual
  review. `Bundle.Validate` rejects path-traversal names, non-hex SHA-256
  digests, and duplicate attachment filenames.
- **`SanitizeHAR`:** parses JSON HTTP Archive logs and redacts sensitive headers,
  query parameters, cookies, authorization tokens, and sensitive request/response
  body fields before `secretscan` runs in [hydrator](/modules/hydrator.md).
- **`ClassifyAttachment`:** allows `agy`-readable text/structured files (`.log`,
  `.har`, `.json`, `.txt`, `.md`, etc.), images (`png`, `jpeg`, `webp`, `gif`),
  PDFs (`application/pdf`), audio (`mp3`, `wav`, `m4a`), and video (`mp4`, `mov`,
  `webm`), while classifying archives/executables (`.zip`, `.dmg`, `.exe`, etc.)
  as skipped metadata.
- **`InlineBounded`, `FormatPrompt`, and `FormatPromptOpts`:** `InlineBounded`
  trims inline text items deterministically (pruning orphaned overflow files
  when items drop) without dropping user attachment manifests. `FormatPrompt`
  and `FormatPromptOpts(ctxDir, PromptOptions)` render a compact markdown
  summary omitting internal `overflow:` entries from the `Attachments:` list:
  default mode inlines up to `2 KiB` per item (linking `StagedFile` when
  truncated or oversized), while `PromptOptions{ManifestOnly: true}` (used on
  `Route`, PR `ResolveBrief`, and `FixResetBrief`) emits a 1-line index + staged
  `/tmp/agy-ctx-*/*.md` path per item so full text stays accessible via
  `read_file` at a fraction of the prompt token cost.
- **`StripMarkdownCode`, `IsPlaceholderURL`, and `ExtractURLs`:**
  `StripMarkdownCode` runs a lightweight linear scanner that removes fenced
  code blocks (3+ backticks or tildes, including quoted fences) and inline
  backtick code spans (replacing stripped regions with newlines or spaces so
  adjacent tokens do not merge, while leaving unmatched backticks literal and
  bounded per paragraph). `IsPlaceholderURL` rejects documentation ellipsis
  segments (`/…`, `/...`, trailing `...`) and `<...>` / `{...}` template
  placeholders while preserving concrete URLs such as compare ranges (`a...b`)
  and dot-prefixed filenames. `ExtractURLs` strips Markdown code first, skips
  placeholder URLs (including adjacent `<placeholder>` segments where the URL
  regex stops at `<`), strips trailing punctuation, and returns deduplicated
  `https://` URLs.
- **`StripURLQuery`:** strips query strings and fragments before URLs are
  persisted, cached, or logged so short-lived signed parameters such as
  `?jwt=...` are never retained.
