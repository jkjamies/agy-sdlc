---
type: Package
title: hydrator
description: Orchestrator-driven unified post-route context hydrator and canonical cache store, combining Layer 1 deterministic native hydration (attachments, HAR scrubbing, cross-source GitHub refs, 0400 staging) with Layer 2 opt-in read-only MCP discovery and headless hydration.
tags: [context, hydrator]
resource: internal/hydrator/hydrator
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-30T21:00:00Z }
---

# hydrator

`internal/hydrator/hydrator` sits in the peer `internal/hydrator/` layer,
importing only the standard library and non-GitHub `internal/platform/`
packages ([agy](/modules/agy.md), [ctxbundle](/modules/ctxbundle.md),
[gitx](/modules/gitx.md), [layout](/modules/layout.md), [lock](/modules/lock.md),
[proc](/modules/proc.md), [secretscan](/modules/secretscan.md),
[task](/modules/task.md)), decomposed across cohesive files (`hydrator.go`,
`store.go`, `download.go`, `native_github.go`, `native_jira.go`,
`mcp_discover.go`, `mcp_config.go`, `mcp_classify.go`, `mcp_hydrate.go`,
`mcp_prompt.go`, `mcp_runner.go`, `mcp_apply.go`, plus embedded
`prompts/mcp_hydrate.md`).
The orchestrator configures `Hydrator` (including `Store`, `Config`,
`AgentMarker`, and optional `MCP` / `MCPCatalog`) and invokes
`Hydrator.HydrateAll` (or Layer 1 `Hydrate` / Layer 2
`HydrateMCPWithOptions`) with normalized `AllInput` / `Input` (`Ticket`,
adapter-fed `JiraSource` / `GitHubSource` / `GitHubRefSource`, `ExtraTexts`,
and optional shared-checkout MCP options) and never grants
it GitHub App credentials or direct imports to other subsystem modules
([Architecture tests](/tooling/architecture-tests.md)). Native hydration is
always active for every ticket's source (`jira` or `github`) without per-feature
boolean toggles, and runs post-route so unroutable tickets never download
attachments or fetch external refs. The worker never receives Jira or GitHub
tokens or calls external APIs; it consumes only the scrubbed, cached bundle and
SHA-256-verified read-only files.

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

## Native hydration

`Hydrator.HydrateAll` (`AllInput`) is the unified post-route black-box
entrypoint: it materializes `DiscussionRounds` (or legacy `LegacyDiscussion`)
directly as unified `Kind: "discussion"` items (reading full immutable fenced
text from `Store.ReadDiscussionRound` when staged, extracting links from that
full text, and recording captured `CommentIDs` so `addRemarkItems` skips those
live remarks before extracting URLs to block post-hoc edit URL smuggling) and
any verified `TriageContext` as a `Kind: "triage"` item (`Store.StageTriageNotes`
/ `Store.ReadTriageNotes` up to `64 KiB` raw inside a randomized `TRIAGE-NOTES`
fence without touching `bundle.json`, scrubbed and never extracting URLs into
`UnresolvedLinks`), runs
Layer 1 `Hydrator.Hydrate` (checking `ctx.Err()` before `Store.Save`), and then
runs Layer 2 `Hydrator.HydrateMCPWithOptions` on the resulting bundle inside the
optional shared read-only checkout (fast-skipping Layer 2 with zero tokens when
no MCP tools are enabled or `Bundle.MCPFingerprint` is unchanged; `Kind:
"triage"` items are excluded from `mcpHydrationFingerprint` and the MCP native
summary so triage handoff notes never invalidate the triage-stage MCP cache).

`Hydrator.Hydrate` unconditionally hydrates `jira` (`JiraData` /
`DownloadAttachment`), `github` (`GitHubData` / `DownloadImage` /
`DownloadFile`), and cross-source `GitHubRefs` (`GitHubRefSource`, resolving
explicitly cited GitHub PRs with bounded `/pulls/{N}/files` diffstat/patches,
commits, and `blob/<sha>/path#L...` permalinks with optional checkout-local
`os.OpenRoot` regular-file lookup matching `CloneURL`/`BaseSHA` ahead of
`gitx.Copies.Blob` and the GitHub API across any repo readable by the owner's
GitHub client, capped at 5 PRs, 5 commits, and 8 blobs per ticket) passed via
`Input` alongside any extra feedback or discussion text, bounded by
`ctxbundle.Config.EffectiveLimits()`:
- maps Jira ADF `MediaRefs` to downloaded attachment filenames so screenshots
  align with ticket steps, and fetches bounded recent comments on parent and
  linked Jira issues (`maxJiraLinkedComments = 5`);
- downloads GitHub issue images (`DownloadImage`) and uploaded non-image files
  (`FileURLs` at `github.com/user-attachments/files/...` via `DownloadFile`,
  passing through `.har` sanitization and `secretscan`);
- deduplicates previously downloaded attachments by source key and preserves
  unique filenames across truncated hashes;
- runs `ctxbundle.SanitizeHAR` on `.har` logs and streams text files up to
  `MaxScanBytes` (`64 MiB`) through [secretscan](/modules/secretscan.md),
  clipping head and tail to `8 MiB` inside a randomized fence (`0400`/`0600`)
  and withholding files that leak credentials or exceed the scan budget;
- verifies image/PDF/audio/video magic bytes before accepting media attachments;
- stages every non-empty text item into a randomly fenced `.md` overflow
  attachment (`overflow:<id>`, excluded from `Limits.MaxFiles` so user
  attachments keep their full quota) so manifest-only follow-up prompts
  (`ResolveBrief`, `FixResetBrief`) preserve zero-loss access via
  `read_file` while keeping the queue item within `ctxbundle.MaxInlineJSONBytes`
  (`64 KiB`); and
- records remaining unrecognized HTTPS URLs in `UnresolvedLinks` (filtering out
  `ctxbundle.IsPlaceholderURL` candidates from both `hydrateGitHubRefs` and
  `mergeLinks` so template or ellipsis placeholder URLs never trigger ref
  lookups or pollute `UnresolvedLinks`).

## MCP tool discovery and catalog cache

`MCPDiscoverer` (`Discover` and `Sync`) discovers opt-in MCP servers and tool
schemas strictly orchestrator-side without launching the worker or exposing
credentials:
- **Standalone servers:** reads `~/.gemini/config/mcp_config.json` as the
  structured source of truth for names, transports, disabled flags, and
  `enabledTools`/`disabledTools` filters (strictly discarding `command`, `args`,
  `url`, `serverUrl`, `headers`, and `env`), and runs `agy mcp list` under
  `proc.CleanEnv` inside an isolated empty temporary working directory
  (reading only recognized `NAME`, `TYPE`, and `STATUS` columns) to enrich
  live server status (`enabled`/`connected`/`disabled`/`disconnected`) and
  failing closed before replacing any cached catalog when live discovery fails.
- **Plugin-bundled servers:** runs `agy plugin list` in the isolated temporary
  working directory (`- <plugin> (<state>, ...)`, table, or JSON output) to
  identify enabled vs disabled plugins (skipping disabled plugins), reads each
  enabled plugin's `~/.gemini/config/plugins/<plugin>/mcp_config.json`,
  namespaces servers as `<plugin>_<server>`, initializes non-disabled entries
  to `"enabled"` (keeping standalone entries `"unknown"` until confirmed by
  `agy mcp list` and locally disabled `disabled: true` / `enabled: false`
  entries `"disabled"` and omitted) so cached schemas still load when
  `agy mcp list` omits plugin servers while allowing explicit `agy mcp list`
  rows (such as `"disabled"` or `"disconnected"`) to override non-disabled
  plugin entries, and omits colliding standalone/plugin entries with a warning.
- **Bounded schema intersection & cache:** intersects active servers whose
  status is confirmed (`enabled` or `connected`) with cached schemas under
  `~/.gemini/antigravity-cli/mcp/` (preferred) and `~/.gemini/antigravity/mcp/`
  in bounded `256`-entry batches (`4096`-entry and `32 MiB` read budgets with
  cancellation checks), honors `enabledTools` (including explicit `[]`) and
  `disabledTools`, parses standard MCP `annotations.readOnlyHint` (and
  `destructiveHint`) when present alongside conservative read-looking prefixes
  (`get_`, `list_`, `search_`, `lookup_`, `read_`, `describe_`, `answer_`,
  `query_`, `fetch_`, `find_`, `inspect_`, `show_`, `view_`, still guarded by
  mutating-token and mutating-description checks) in `ClassifyReadOnlyHint`,
  scrubs descriptions via `secretscan`, `ctxbundle.URLUserinfo`, and
  `ctxbundle.StripURLQuery` (`160`-rune clip), counts unique stale cache
  directories (`StaleCacheDirs`), and serializes `Sync` under
  `<own>/hydrator-mcp.lock` (`lock.AcquireWait`) to write
  `<own>/hydrator-mcp.json` atomically (`0600`) via `SaveMCPCatalog` /
  `LoadMCPCatalog`.

## MCP context hydration

`Hydrator.HydrateMCP` and `Hydrator.HydrateMCPWithOptions` run optional Layer 2b
read-only MCP hydration through `MCPRunner` (`AgyMCPRunner`) strictly
orchestrator-side (never inside [worker](/modules/worker.md)), with modular
`MCPHydrateOptions` (`Scope` / `MCPScope` such as `MCPScopePlan`, shared
read-only `Checkout`, `ContextDir`, and `RepoFiles`) so
post-route planning shares the single read-only checkout while future
`Resolve`/`TBI` scopes can attach without rewrites. When Layer 2 MCP actually
runs (enabled tools present and `Bundle.MCPFingerprint` changed), `opts.ContextDir`
is empty, and `full.HasNonOverflowAttachments()` holds, `HydrateMCPWithOptions`
stages a temporary SHA-256-verified `0400` read-only `/tmp/agy-ctx-*` directory
via `Store.Stage` for that MCP pass and removes it immediately on return
(failing closed into a sanitized warning with empty `ContextDir` if staging
fails, and never staging when MCP is disabled or fingerprint-skipped):
- **Zero-cost fast skip and SHA-256 fingerprint gating:** skips launching `agy`
  completely when `MCP` is nil, `ctxbundle.Config.MCP.EnabledTools()` is empty,
  or `Bundle.MCPFingerprint` already matches the SHA-256 fingerprint over ticket
  title/body, routed `targetRepos` and effective `candidateRepos`, bounded
  discussion text (`buildDiscussionContextSummary`, reading full unfenced text
  from `Kind: "discussion"` items separately from `maxMCPNativeItems`), non-MCP
  non-discussion native `Items`
  (reading unfenced bodies for truncated spilled items), non-overflow
  `Attachments` metadata/hashes (excluding MCP-sourced items and `overflow:`
  attachments so saving MCP results never self-invalidates), `UnresolvedLinks`,
  configured `limits.MaxTokens`, and enabled `server/tool` specs on unchanged
  `Approval -> Triaged` replans. `MCPFingerprint` is persisted whenever a pass
  finishes without an attachment staging failure—including `"capped"` passes so
  retries at the same `max_tokens` fast-skip instead of re-burning the token
  cap, while raising `hydrator.limits.max_tokens` invalidates the fingerprint
  and retries cleanly.
  Every globally enabled read-only MCP tool handles both verbatim
  `UNRESOLVED-LINKS` and scoped ticket/codebase queries without per-server mode
  configuration.
- **Native-context, prior-MCP index, repo metadata, and cached tool descriptions:**
  `HydrateMCPWithOptions` builds a bounded, `secretscan`- and
  `URLUserinfo`-scrubbed `NATIVE-CONTEXT` summary from Layer 1 items,
  attachments (including bounded text-attachment clues stripped of outer
  `ATTACHMENT` fences), and a compact 1-line-per-item `Prior MCP items (already
  hydrated; do not re-fetch):` index (`[tool] title (ref)`) so follow-up passes
  do not repeat completed MCP lookups; passes trusted target/candidate
  repository names (`Ticket.Repo`, `Ticket.Repos`, `Ticket.CandidateRepos`),
  optional tracked `REPO-FILES` (kept inline when within `1,500` entries and
  `16 KiB`, or spilled losslessly into a randomly fenced `0400`
  `repo-tracked-files.txt` inside the unified `/tmp/agy-ctx-*` read-only
  context directory with a complete inline directory overview and `read_file`
  pointer via `AgyMCPRunner.prepareTurn`), and short scrubbed descriptions from
  `Hydrator.MCPCatalog` (`hydrator-mcp.json`) inside a separate randomized
  `TOOL-DESCRIPTIONS` untrusted-data fence so the model can skip all tool calls
  and return `items: []` immediately when no enabled tool applies.
- **Headless execution, shared-checkout scoping, and live token cap:**
  `AgyMCPRunner` writes a strict JSON schema (`0600`) into an isolated temporary
  directory, constructs randomized `TOOL-DESCRIPTIONS`, `TICKET`,
  `NATIVE-CONTEXT`, optional bounded `DISCUSSION`, optional `REPO-FILES`, and
  `UNRESOLVED-LINKS` fences,
  instructs distilled technical facts (contracts, schemas, error signatures,
  owning services, constraints, IDs) and intra-server `1 search/discovery call
  + 1-2 targeted detail fetches` while explicitly forbidding `search_web`,
  second-hop crawling of untrusted URLs inside MCP responses, and off-scope
  built-in tools alongside customer PII/credential redaction guidance,
  unconditionally builds `agy.HydratorSettingsWithScope` (passing `Checkout`,
  `ReadOnlyDirs`, `StateRoot`, `WorkRoot`, and `OwnRoot`, granting `read_file`
  strictly on the active checkout and staged `/tmp/agy-ctx-*` directories when
  present while denying `write_file(*)`, `command(*)`, URL tools, secret globs,
  and non-checkout `<state>`/`<work>`/`<own>` paths) for `--settings` and
  passes `--sandbox` when enabled, and invokes `agy.Runner` under
  `proc.CleanEnv` with `task.DefaultHydratorModel` (`gemini-helium-high`
  unless overridden by `agent_model.hydrator`), `2m` inactivity timeout, `5m`
  max duration, and a live mid-turn token ceiling (`hydrator.limits.max_tokens`,
  default `500,000`) enforced via `OnProgress` child-context cancellation
  (failing soft with `MCPTelemetry.Outcome = "capped"` and a sanitized
  `Bundle.Warnings` entry); when `PlansDir` (`<state>/plans`) is set, it also
  emits lightweight live `<lower(record-id)>.progress.json`
  (`Stage: task.StageHydrating`, `OnProgress` step breadcrumbs) alongside
  `<lower(record-id)>-hydrate.steps.log`, removing `.progress.json` on exit.
- **Scrubbing, spilling, and preservation:** accepts only items with an active
  enabled `server/tool` attribution; enforces verbatim `UNRESOLVED-LINKS` URL
  matching for any non-empty `url` while allowing non-URL `Kind: "mcp"` items
  keyed by optional `Ref` (or title); scrubs titles, references, bodies, and
  warnings via [secretscan](/modules/secretscan.md) and `ctxbundle.URLUserinfo`,
  marks hydrated links `Hydrated: true`, appends `Kind: "mcp"` (or
  `"remotelink"` for target URLs) items with `Source: "mcp:<server>/<tool>"`—
  refreshing an existing MCP item (and clearing its stale overflow attachment)
  when a later pass returns updated content for the same identity while
  deduplicating unchanged results—spills every non-empty item body into a
  randomly fenced `.md` file under `<own>/context/<lower(record-id)>/attachments/`,
  persists `Bundle.MCPFingerprint` (including on `"capped"` passes when no
  staging failure occurred), saves `bundle.json`
  atomically, and
  preserves valid URL-keyed and non-URL (`ref`/title) MCP items, attachments,
  and `MCPFingerprint` across subsequent `Hydrate` passes (dropping items,
  clearing `MCPFingerprint`, and resetting `Hydrated: false` for URL-keyed
  links if an overflow file is missing on disk).
- **Soft failure:** outages, timeouts, token caps, unsigned-in OAuth/plugin
  errors, or denied off-scope tool calls record sanitized, credential-free
  `Bundle.Warnings` and per-link `Warning` strings without blocking triage or
  planning, leaving unhydrated links eligible for retry on subsequent edits or
  `/replan` rounds.
