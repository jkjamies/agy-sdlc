---
type: Package
title: hydrator
description: Orchestrator-driven deterministic native context hydrator and canonical cache store, downloading bounded Jira and GitHub attachments through normalized inputs, scrubbing HAR captures and secrets, spilling oversized items, and staging read-only bundles.
tags: [context, hydrator]
resource: internal/hydrator/hydrator
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-30T21:00:00Z }
---

# hydrator

`internal/hydrator/hydrator` sits in the peer `internal/hydrator/` layer,
importing only the standard library, non-GitHub `internal/platform/`
([agentrt](/modules/agentrt.md), [ctxbundle](/modules/ctxbundle.md),
[lock](/modules/lock.md), [proc](/modules/proc.md),
[secretscan](/modules/secretscan.md)), and [agy](/modules/agy.md)
(`internal/agent/agy`) for optional Layer 2b headless MCP hydration.
The orchestrator invokes `Hydrator.Hydrate` with normalized `Input` (`Ticket`,
adapter-fed `JiraSource` / `GitHubSource`, and `AgentMarker`) and never grants
it GitHub App credentials or direct imports to other subsystem modules
([Architecture tests](/tooling/architecture-tests.md)). Native hydration is
always active for every ticket's source (`jira` or `github`) without per-feature
boolean toggles. The worker never receives Jira or GitHub tokens or calls
external APIs; it consumes only the scrubbed, cached bundle and SHA-256-verified
read-only files.

## Canonical store

`Store` persists one canonical cache directory per record under
`<own>/context/<lower(record-id)>/` (`bundle.json` and `attachments/`), opened and
written atomically with `os.OpenRoot` regular-file verification:
- **`Load` and `Save`:** load or persist validated `ctxbundle.Bundle` state.
- **`FetchAttachment`:** copies a cached attachment with bounded `io.LimitReader`
  for local `--shared-user` worker staging and serves [queue](/modules/queue.md)
  `POST /v1/attachment/<claim>/<name>` downloads.
- **`Stage`:** creates a temporary `/tmp/sdlc-ctx-*` directory (`0700`), copies
  each non-skipped attachment, verifies its SHA-256 digest (failing closed on
  mismatch), and sets file mode `0400` for read-only [planner](/modules/planner.md)
  inspection.
- **Pruning:** [flow](/modules/flow.md) cleans `<own>/context/<lower(record-id)>/`
  in both `Dirs.Prune` and `Dirs.ClearReset`.

## Native hydration

`Hydrator.Hydrate` unconditionally hydrates `jira` (`JiraData` /
`DownloadAttachment`) and `github` (`GitHubData` / `DownloadImage`) tickets
passed via `Input` alongside any extra feedback text (such as `approval` Q&A or
`/replan` replies), bounded by `ctxbundle.Config.EffectiveLimits()`:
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
  `disabledTools`, scrubs descriptions via `secretscan`, `ctxbundle.URLUserinfo`,
  and `ctxbundle.StripURLQuery` (`160`-rune clip), counts unique stale cache
  directories (`StaleCacheDirs`), classifies conservative read-looking prefixes
  (`get_`, `list_`, `search_`, `lookup_`, `read_`, `describe_`, `answer_`) vs
  `write / unverified` via `ClassifyReadOnlyHint`, and serializes `Sync` under
  `<own>/hydrator-mcp.lock` (`lock.AcquireWait`) to write
  `<own>/hydrator-mcp.json` atomically (`0600`) via `SaveMCPCatalog` /
  `LoadMCPCatalog`.

## MCP context hydration

`Hydrator.HydrateMCP` runs optional Layer 2b read-only MCP hydration through
`MCPRunner` (`AgyMCPRunner`) strictly orchestrator-side (never inside
[worker](/modules/worker.md)), supporting per-server `links` (`ctxbundle.MCPModeLinks`,
default) and `ticket` (`ctxbundle.MCPModeTicket`) scopes:
- **Zero-cost fast skip and mode filtering:** skips launching `agy` completely
  when `MCP` is nil, `ctxbundle.Config.MCP.EnabledTools()` is empty, or
  `Bundle.UnresolvedLinks` has no `Hydrated == false` entries and no enabled
  server uses `ticket` mode. When `UnresolvedLinks` is empty and `ticket`-mode
  servers are enabled, `HydrateMCP` and `AgyMCPRunner` restrict
  `agy.HydratorSettings` and the prompt allowlist exclusively to the active
  `ticket`-mode tools.
- **Native-context, repo metadata, and cached tool descriptions:** `HydrateMCP`
  builds a bounded, `secretscan`- and `URLUserinfo`-scrubbed `NATIVE-CONTEXT`
  summary from Layer 1 items (comments, linked issues/PRs, remote links) and
  attachments (including bounded text-attachment clues stripped of outer
  `ATTACHMENT` fences), passes trusted target/candidate repository names
  (`Ticket.Repo`, `Ticket.Repos`, `Ticket.CandidateRepos`), and attaches short
  scrubbed descriptions from `Hydrator.MCPCatalog` (`hydrator-mcp.json`) inside
  a separate randomized `TOOL-DESCRIPTIONS` untrusted-data fence (keeping the
  trusted tool allowlist limited to validated `server/tool` names and modes) so
  the model can skip all tool calls and return `items: []` immediately when no
  enabled tool applies.
- **Headless execution:** `AgyMCPRunner` writes a strict JSON schema (`0600`)
  into an isolated empty temporary directory, constructs randomized
  `TOOL-DESCRIPTIONS`, `TICKET`, `NATIVE-CONTEXT`, and `UNRESOLVED-LINKS`
  fences, explicitly forbids
  `search_web` and off-scope built-in tools alongside customer PII/credential
  redaction guidance, passes `agy.HydratorSettings(activeTools)` (`--settings`)
  and `--sandbox` when enabled, and invokes `agy.Runner` under `proc.CleanEnv`
  with `task.DefaultHydratorModel` (`gemini-4-hydrogen-high` unless overridden
  by `agent_model.hydrator`), `2m` inactivity timeout, and `5m` max duration;
  when `PlansDir` (`<state>/plans`) is set, it also emits lightweight live
  `<lower(record-id)>.progress.json` (`Stage: task.StageHydrating`,
  `OnProgress` step breadcrumbs) alongside `<lower(record-id)>-hydrate.steps.log`,
  removing `.progress.json` on exit.
- **Scrubbing, spilling, and preservation:** accepts only items with an active
  enabled `server/tool` attribution; enforces verbatim `UNRESOLVED-LINKS` URL
  matching for every `links`-mode tool and for any non-empty `url` returned by
  a `ticket`-mode tool, while allowing `ticket`-mode tools to return non-URL
  `Kind: "mcp"` items keyed by optional `Ref` (or title); scrubs titles,
  references, bodies, and warnings via [secretscan](/modules/secretscan.md) and
  `ctxbundle.URLUserinfo`, marks hydrated links `Hydrated: true`, appends
  `Kind: "mcp"` (or `"remotelink"` for target URLs) items with
  `Source: "mcp:<server>/<tool>"`—refreshing an existing MCP item (and clearing
  its stale overflow attachment) when a later pass returns updated content for
  the same identity while deduplicating unchanged results—spills oversized
  bodies into randomly fenced `.md` files under
  `<own>/context/<lower(record-id)>/attachments/`, saves `bundle.json`
  atomically, and preserves valid URL-keyed and non-URL (`ref`/title) MCP items
  and attachments across subsequent `Hydrate` passes (dropping items and
  resetting `Hydrated: false` for URL-keyed links if an overflow file is
  missing on disk).
- **Soft failure:** outages, timeouts, unsigned-in OAuth/plugin errors, or
  denied off-scope tool calls record sanitized, credential-free `Bundle.Warnings`
  and per-link `Warning` strings without blocking triage or planning, leaving
  unhydrated links eligible for retry on subsequent edits or `/replan` rounds.
