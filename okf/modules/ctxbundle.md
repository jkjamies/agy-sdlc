---
type: Package
title: ctxbundle
description: Serializable native and MCP context-hydrator contract shared across orchestrator, planner, and worker, covering attachment/token limits, HAR scrubbing, URLUserinfo redaction, URL extraction, inline shedding, and prompt formatting.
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
[worker](/modules/worker.md) for unified native + opt-in MCP context hydration
([Architecture tests](/tooling/architecture-tests.md)), organized across five
files: `ctxbundle.go` (limits, `Config`, `Bundle`, `InlineBounded`,
`ClassifyAttachment`, `SafeAttachmentName`), `har.go` (`SanitizeHAR`), `mcp.go`
(`MCPConfig`, `MCPCatalog`, validators), `prompt.go` (`FormatPrompt*`), and
`urls.go` (`URLUserinfo`, `StripMarkdownCode`, `IsPlaceholderURL`,
`ExtractURLs`, `StripURLQuery`). Native hydration is always enabled for Jira
and GitHub tickets without boolean feature toggles.

## Configuration and limits

- **`Config`, `LimitsConfig`, and `MCPConfig`:** configure `hydrator` in
  `orchestrator.json` (decoded strictly under `DisallowUnknownFields` by the
  orchestrator; `Config.Validate` also requires `MaxTotalMB >= MaxFileMB` when
  both are positive). `LimitsConfig` overrides per-file (`max_file_mb`, up to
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
- **`SanitizeHAR`:** parses JSON HTTP Archive logs and redacts 4 sensitive node
  keys—`cookies` (emptied to `[]`), `headers` (10 sensitive header names such as
  `authorization`, `cookie`, `x-api-key`), `querystring` (14 sensitive parameter
  names), and `url` query parameters—before downstream `secretscan` scans
  request/response bodies in [hydrator](/modules/hydrator.md).
- **`ClassifyAttachment` and `SafeAttachmentName`:** `ClassifyAttachment` allows
  `agy`-readable text/structured files (`.log`, `.har`, `.json`, `.txt`, `.md`,
  etc.), images (`png`, `jpeg`, `webp`, `gif`), PDFs (`application/pdf`), audio
  (`mp3`, `wav`, `m4a`, `ogg`, `webm`), and video (`mp4`, `mov`, `webm`), while
  classifying archives/executables (`.zip`, `.dmg`, `.exe`, etc.) as skipped
  metadata. `SafeAttachmentName(shaHex, origName)` builds a deterministic
  `<12-hex-sha>-<sanitized-stem><clean-ext>` name bounded to 128 characters that
  always satisfies `ValidAttachmentName`.
- **`InlineBounded`, `FormatPrompt`, and `FormatPromptOpts`:** `InlineBounded`
  runs a deterministic 9-stage shedding cascade to fit within `maxBytes`
  (clamped to `MaxInlineJSONBytes` = `64 KiB`, default `48 KiB`): clipping item
  bodies to `512 B` → clearing staged item bodies and clipping the rest to
  `120 B` → clearing overflow summaries → priority-aware item eviction (oldest
  native comments first, then other native items oldest-first, then `Kind:
  "triage"` items, then MCP items oldest-first, and `Kind: "discussion"` last;
  pruning orphaned overflow attachments) → dropping
  `UnresolvedLinks` → dropping `Warnings` → dropping remaining overflow
  attachments → dropping `skipped` attachments → stripping optional fields on
  accepted attachments—never dropping accepted user attachment manifests. The
  orchestrator's `loadCachedContext` applies
  `InlineBounded(DefaultMaxInlineBytes)` on reload so stale oversized cache
  files never fail `Task.Validate`. `FormatPrompt` and `FormatPromptOpts(ctxDir, PromptOptions)`
  render a compact markdown summary omitting internal `overflow:` entries from
  the `Attachments:` list and scrubbing every field through `URLUserinfo`
  (replacing matches with `[credential withheld: url-userinfo]`): default mode
  (`ManifestOnly: false`) emits `Item.Body` verbatim (linking `StagedFile` when
  truncated or oversized), while `PromptOptions{ManifestOnly: true}` (used on
  planner `fencedMessage`, worker Round 1 `Brief`, PR `ResolveBrief`, and
  `FixResetBrief`) emits a 1-line index + staged `/tmp/agy-ctx-*/*.md` path per
  non-discussion/non-triage item (falling back to a `512 B` inline preview only when unstaged) so full
  text stays accessible via `read_file` at a fraction of prompt token cost.
  `Kind: "discussion"` items (`IsDiscussionItem`) always render first under
  `Owner Q&A and replan decisions:` with up to `DiscussionInlineBytes` (`4 KiB`)
  inline plus their staged `read_file` path when truncated, stay protected from
  body-zeroing in `InlineBounded`, and are evicted last. `Kind: "triage"` items
  (`IsTriageItem`) render next under `Triage codebase notes:` with up to
  `TriageInlineBytes` (`4 KiB`, tightening to `1 KiB` under pressure) inline
  plus their staged `read_file` path when truncated, even under `ManifestOnly:
  true`. `External links referenced:`
  omits links with `Hydrated: true`.
- **`URLUserinfo`, `StripMarkdownCode`, `IsPlaceholderURL`, and `ExtractURLs`:**
  `URLUserinfo` detects both whole-string and inline `scheme://user@host`
  credentials (including IPv6 bracketed hosts). `StripMarkdownCode` runs a
  lightweight linear scanner that removes fenced code blocks (3+ backticks or
  tildes, including quoted fences) and inline backtick code spans (replacing
  stripped regions with newlines or spaces so adjacent tokens do not merge,
  while leaving unmatched backticks literal and bounded per paragraph).
  `IsPlaceholderURL` rejects documentation ellipsis segments (`/…`, `/...`,
  trailing `...`) and `<...>` / `{...}` template placeholders (distinguishing
  `<placeholder>` from common HTML tags) while preserving concrete URLs such as
  compare ranges (`a...b`) and dot-prefixed filenames. `ExtractURLs` strips
  Markdown code first, skips placeholder URLs, strips trailing punctuation, and
  returns deduplicated `https://` URLs.
- **`StripURLQuery`:** strips query strings and fragments before URLs are
  persisted, cached, or logged so short-lived signed parameters such as
  `?jwt=...` are never retained.
