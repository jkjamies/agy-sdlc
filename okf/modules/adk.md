---
type: Package
title: adk
description: Running Go ADK v2 coding turns over Gemini Developer API and Vertex AI with os.Root-confined tools, exact-argv check execution, structured submit_report completion, and in-memory session lifecycle.
tags: [adk, agent, gemini, vertex, tools]
resource: internal/agent/adk
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-12-03T05:20:00Z }
---

# adk

`internal/agent/adk` sits in the peer `internal/agent/` layer alongside
[agy](/modules/agy.md) and [models](/modules/models.md), implementing
[agentrt](/modules/agentrt.md)'s `Agent`, `ModelLister`, `PromptScopeProvider`,
and `io.Closer` interfaces on `Runner` over Google's Go ADK v2
(`google.golang.org/adk/v2`) and [models](/modules/models.md) for Gemini
Developer API and Vertex AI. It links only the standard library,
`google.golang.org/adk/v2`, `google.golang.org/genai`, `internal/agent/models`,
and non-GitHub `internal/platform/` packages (never GitHub, publisher, worker,
or orchestrator packages) ([Architecture tests](/tooling/architecture-tests.md)).

## Factory, configuration, and defaults

- **`DefaultModel`** is `models.DefaultModel` (`gemini-3.1-pro-preview`), used when
  neither `Task.Budget.Model`, `Config.Model`, nor `adk.Config.DefaultModel`
  names a model (`spec.ModelWithDefault(...)`), avoiding AGY-only model IDs on
  Gemini API and Vertex AI.
- **`DefaultMaxSteps = 150`** caps LLM calls per turn via ADK v2's native
  `agent.RunConfig{MaxLLMCalls: maxSteps}` (`Config.MaxSteps` overrides it when
  positive).
- **`NewFactory(cfg)`** validates `cfg.Models` (`models.ProviderGemini` or
  `models.ProviderVertex`), constructs an `agentrt.Factory` that creates a
  slot-scoped `*Runner` from each `agentrt.AgentSpec` (resolving the model name
  and `agent_may_run` checks, forwarding `ReadOnlyDirs`, `CheckSandbox`,
  `Config.Env`, `Task.Kind`, and `Task.Budget.AgentTimeout()`).
- **`Runner.Resolve(ctx, dir)`** validates the configured model name and returns
  `agentrt.Model{ID, Label}` without spending an LLM turn; **`Runner.Models(ctx, dir)`**
  delegates to `models.List(ctx, cfg)`.
- **`Runner.PromptScope(cfg)`** returns ADK-native `agentrt.PromptScope` rules
  (replacing AGY's shell `TreeCommandRules`, `call_mcp_tool` warnings, and raw
  JSON output footer with typed `os.Root` tool rules, `run_check` rules, and
  `submit_report` submission instructions) so [turn](/modules/turn.md) stays
  free of runtime conditionals.

## Pure-Go `os.Root`-confined tools

Every filesystem operation uses Go's kernel-enforced `os.Root` without starting
a shell, behaving identically on macOS and Linux:

- **Read-only toolset (`ReadOnlyTools(opts)`):** exported for reuse by read-only
  agents and planners:
  - `read_file`: line-ranged regular-file reads (`start_line`, `end_line`,
    bounded byte/line caps) inside the checkout `os.Root`, plus explicit
    read-only `os.Root` mounts for worker-staged `ReadOnlyDirs`
    (`/tmp/sdlc-{diff,logs,ctx}-*`, handling macOS `/tmp` `<->` `/private/tmp`
    aliases). Rejects `.git` (case-insensitive) segments, `..`, escaping
    symlinks, and non-regular files/FIFOs (`O_NONBLOCK` open + `IsRegular`).
  - `list_dir`: bounded directory listing inside checkout `os.Root`, skipping
    `.git`.
  - `grep_search`: pure-Go bounded literal or RE2 search across regular files
    inside checkout `os.Root`, skipping `.git`, binary files, and oversized
    files.
- **Coding toolset (`CodingTools(opts, submit)`):** includes `ReadOnlyTools`,
  plus checkout-confined write tools (`edit_file` exact search-and-replace,
  `write_file` create/overwrite with parent-dir creation inside root, `move_file`
  rename within root, `delete_file` remove within root—all refusing `.git`,
  root itself, and symlink escapes), optional exact-argv `run_check`, and
  `submit_report`.
- **Exact-argv `run_check`:** registered only when `agent_may_run` checks are
  configured. Matches the requested `argv` list strictly element-for-element
  against the allowlisted checks (never invoking a shell or accepting
  chaining/pipes/env prefixes), executes via `exec.CommandContext` with
  `proc.Group`, `proc.CleanEnv` (plus repo `Env` pass-through), optional
  `CheckSandbox` wrapping, and `proc.KillGroup` cleanup, capturing bounded
  output scrubbed through [secretscan](/modules/secretscan.md).
- **Structured `submit_report`:** validates the submitted report against
  `agentrt.ReportSchema` (`new` tasks) or `agentrt.ResolveSchema` (`resolve`
  tasks). Validation failures return a structured error to the LLM so it can
  repair and resubmit; a valid submission records the report and sets
  `session.EventActions{SkipSummarization: true}` so ADK ends the turn
  immediately without an extra summarization call.

## Turn execution, usage, and session lifecycle

- **Per-LLM-call timeout and turn ceiling:** wraps the `model.LLM` with a
  per-call timeout (`Config.CallTimeout` / `AgentTimeout`) alongside
  `TurnOpts.MaxDuration` wall-clock enforcement.
- **Turn-delta usage and breadcrumbs:** maps
  `genai.GenerateContentResponseUsageMetadata` directly into `agentrt.Usage`
  and `ContextTokens` (setting `Run.UsageIsTurnDelta = true` and
  `TurnProgress.TurnDelta = true` so [turn](/modules/turn.md)'s `UsageTracker`
  accumulates deltas cleanly across resumed conversations) and streams
  workspace-relative, [secretscan](/modules/secretscan.md)-scrubbed breadcrumbs
  to `TurnOpts.Steps` and `TurnOpts.OnProgress`.
- **Continuation handoff and permanent-error fast-fail:** when a turn hits
  transient `408`/`429`/`5xx` upstream errors, DNS/network timeouts, or
  exhausts `MaxLLMCalls` before calling `submit_report`, `RunTurn` sets
  `Run.Incomplete = true` (with a scrubbed `IncompleteReason`), keeping the
  active `ConversationID` and accumulated usage so [turn](/modules/turn.md) can
  resume cleanly in the same conversation. When a turn hits a permanent HTTP
  4xx `genai.APIError` (excluding `408` and `429`, e.g. `400`, `401`, `403`,
  `404`), `RunTurn` sets `Envelope.Status = "ERROR"` and
  `Run.NonRetryable = true` so [turn](/modules/turn.md) fails fast without
  spending continuation retries; unrecognized non-API errors return
  `Envelope.Status = "ERROR"` with `Run.NonRetryable = false`.
- **Session eviction:** backs multi-round conversations with
  `session.InMemoryService()` keyed by `conversationID`, explicitly deleting
  evicted sessions when a conversation resets (`conversationID == ""`) and
  clearing all remaining sessions in `Runner.Close()` so long-running
  `adk-worker serve` processes never leak session memory.

## Read-only planner runner and doctor checks

- **Turn-0 repository instruction preloading:** both coding `Runner`
  (`InstructionFiles` seeded from `spec.Config.InstructionFiles`, defaulting to
  `repoconfig.DefaultInstructionFiles` when `nil` and disabled when non-nil
  empty `[]string{}`) and `PlanRunner` (`req.InstructionFiles`) preload present
  checkout instruction files (such as `AGENTS.md` pointing at an OKF bundle)
  into the static `InstructionProvider` at Turn 0 (skipping ADK `{key}` template
  interpolation) via `repoconfig.ResolveInstructionFiles` and
  `os.Root` + `O_NONBLOCK` regular-file reads (skipping binary files, empty
  files, FIFOs, `.git`, and escaping symlinks), bounding each file to `32 KiB`
  (UTF-8 rune-aligned truncation with a `read_file` hint) and total preloaded
  text to `64 KiB` (listing overflow paths), withholding full file bodies via
  [secretscan](/modules/secretscan.md) when a credential rule matches, wrapping
  each file in a fresh randomized `<<<REPO-INSTRUCTION-...>>>` fence, and
  stating precedence so system instructions, tool/command scope, protected-path
  guards, and untrusted-data fencing override repo instructions.
- **`PlanRunner` (`NewPlanRunner(cfg)`):** implements
  [planner](/modules/planner.md)'s `TurnRunner` and
  `agentrt.PlanGuidanceProvider` (`PlanGuidance` / `RunPlanTurn`) over the
  exported `ReadOnlyTools` (`read_file` including staged `ContextDir`,
  `list_dir`, `grep_search`; zero write, shell, or MCP tools), a static
  `InstructionProvider` (with Turn-0 preloading for `req.InstructionFiles` so
  untrusted ticket braces never enter ADK instruction templates),
  schema-validated completion tools (`submit_route`,
  `submit_triage`, `submit_plan`, `submit_triage_plan`) setting
  `session.EventActions{SkipSummarization: true}`, `MaxLLMCalls`, and per-turn
  in-memory session eviction.
- **`DoctorChecks(cfg, orchPath)`:** validates `runtime.adk` via
  `models.Config.Validate()` and `models.Config.CheckAuth()` (`gemini` key
  file/env or `vertex` `project`/`location` + `credentials_file`/ADC) without
  leaking secrets, returning `[]agentrt.CheckResult` for
  [doctor](/modules/doctor.md).

## Standalone ADK MCP hydration (`internal/agent/adk/mcp`)

`internal/agent/adk/mcp` is a dedicated subpackage imported only by
`cmd/orchestrator` so `cmd/adk-worker` never links MCP client code
([Architecture tests](/tooling/architecture-tests.md)). It is the sole package
allowlisted to import `github.com/modelcontextprotocol/go-sdk/mcp` alongside
`google.golang.org/adk/v2/tool/mcptoolset`:
- **Registry (`adk-mcp.json`):** `LoadRegistry(path)` reads the standalone
  server registry (default `<own>/adk-mcp.json`, overridable by
  `runtime.adk.mcp_config_file`) enforcing regular-file, current-user ownership,
  and `perm & layout.PrivatePermMask == 0` (`0400`/`0600`) on both the registry
  and every referenced `env_files`/`header_files` secret file, rejecting unknown
  JSON fields, inline secrets (`secretscan.Found`), URL userinfo, and plain
  `http://` outside loopback (`127.0.0.1`, `::1`, `localhost`). `SecretFiles`
  returns the registry path and every referenced `env_files`/`header_files`
  path so `cmd/orchestrator` denies them to sandboxed checks. `DoctorChecks`
  statically validates the registry and secret-file permissions without opening
  live MCP connections.
- **Scoped transports:** `stdio` servers run under `exec.CommandContext` with
  `proc.Group` process-group termination and `proc.CleanEnv` merged with
  configured `env`/`env_files` (`TerminateDuration: 5s`); Streamable HTTP
  servers use `StreamableClientTransport` (`DisableStandaloneSSE: true`) with
  an origin-scoped HTTP client that attaches `headers`/`header_files` only to
  the configured origin, refuses cross-origin redirects and HTTPS-to-HTTP
  downgrades, and bounds HTTP response bodies to `16 MiB` before decoding.
- **Discovery (`Discoverer`):** implements `hydrator.MCPDiscoverer`, returning
  an empty catalog with a warning when `adk-mcp.json` is absent, failing closed
  on malformed JSON or weak permissions, querying enabled servers with bounded
  timeouts (`cs.Tools`), scrubbing tool descriptions, classifying
  `ReadOnlyHint` conservatively via `ctxbundle.ClassifyReadOnlyHint` (ignoring
  untrusted server annotations), and recording unreachable servers as
  `disconnected` / `cached: false` while cataloging healthy servers.
- **Hydration runner (`Runner`):** implements `hydrator.MCPRunner` and
  `agentrt.MCPGuidanceProvider`, exposing only allowlisted `<server>/<tool>`
  entries as prefixed `<server>_<tool>` functions via `mcptoolset.New` +
  `tool.FilterToolset(rawSet, tool.AllowedToolsPredicate(...))` (retaining and
  closing every underlying `io.Closer` toolset on return), registering a
  validated `submit_hydration` completion tool (`SkipSummarization: true`),
  enforcing static `InstructionProvider`, `MaxLLMCalls`, per-call and turn
  timeouts, scrubbed step breadcrumbs, turn-delta usage reporting, and
  in-memory session eviction.
