---
type: Package
title: models
description: The models the framework's ADK agents run on, through ADK's model interface, covering Gemini Developer API and Vertex AI through genai, private secret-file loading, model listing, and ADK defaults.
tags: [adk, models, gemini, vertex]
resource: internal/agent/models
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T07:57:53Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# models

`internal/agent/models` sits in the peer `internal/agent/` layer and gives ADK
its models, as `model.LLM` values from `google.golang.org/adk/v2/model`:

```go
type LLM interface {
	Name() string
	GenerateContent(ctx, *LLMRequest, stream bool) iter.Seq2[*LLMResponse, error]
}
```

`NewModel(ctx, Config, name)` builds any single `model.LLM` on demand for
[adk](/modules/adk.md) (coding and planner turns alike), and
`List(ctx, Config)` queries `genai` `Models.All`, stripping both
`publishers/google/models/` (Vertex AI) and `models/` (Gemini API) prefixes,
and returns `[]agentrt.Model`.
`Config` carries the provider settings (`provider`, `api_key_file`, `project`,
`location`, `credentials_file`) plus optional ADK runtime defaults
(`default_model`, `plan_model`, `hydrator_model`, `max_steps`,
`mcp_config_file`) used under `runtime.adk` in `orchestrator.json`.
`Config.Validate()` checks the provider (`gemini` or `vertex`), Vertex
`project`/`location`, private secret files, optional model IDs
(`repoconfig.ValidModel`), and `max_steps >= 0`; `Config.ValidateProvider()`
checks provider and private secret files alone; `Config.CheckAuth()` verifies
that usable credentials (private `api_key_file` or env key for `gemini`;
private `credentials_file` or Application Default Credentials for `vertex`) are
available without mutating process env or returning secret contents; and
`Config.SecretFiles()` returns expanded `api_key_file`, `credentials_file`, and
`mcp_config_file` paths so workers can deny them to checks.
Built-in ADK defaults (`DefaultModel` / `DefaultPlanModel` =
`gemini-3.1-pro-preview`, `DefaultHydratorModel` = `gemini-3.5-flash`) name
official Gemini/Vertex IDs rather than AGY-only aliases. On Vertex AI, Gemini
3.x defaults require `location: "global"`; regional endpoints (such as
`us-central1`) must override `default_model`/`plan_model`/`hydrator_model` to
models published in that region.

| `provider` | Models | Credentials |
|---|---|---|
| `gemini` | Gemini Developer API via `google.golang.org/adk/v2/model/gemini` (`genai.BackendGeminiAPI`) | `api_key_file` (regular file owned by the current user with `perm & layout.PrivatePermMask == 0`, allowing both `0400` read-only mounts and `0600`, non-empty, never printed in errors), or `GEMINI_API_KEY` / `GOOGLE_API_KEY` when `api_key_file` is empty |
| `vertex` | Vertex AI via `google.golang.org/adk/v2/model/gemini` (`genai.BackendVertexAI`) | `project` and `location`, with Application Default Credentials / Workload Identity first-class when `credentials_file` is omitted, plus optional `credentials_file` (`0400` or `0600`, user-owned regular file) loaded in-process through `cloud.google.com/go/auth/credentials` without mutating process-global `GOOGLE_APPLICATION_CREDENTIALS`; when credentials carry a default quota project (such as local `gcloud` `authorized_user` ADC) and `GOOGLE_CLOUD_QUOTA_PROJECT` is unset, `alignQuotaProject` aligns `X-Goog-User-Project` with `Config.Project` while leaving service accounts and metadata credentials with an empty quota project untouched |

genai also reads `GOOGLE_GEMINI_BASE_URL` and `GOOGLE_VERTEX_BASE_URL`, which
send every request somewhere else, and `GOOGLE_GENAI_API_VERSION`, which
chooses the API version; when `GOOGLE_GENAI_API_VERSION` is unset, the Gemini
Developer API path stays on `v1beta` (so preview and `-latest` model aliases
continue to work) while Vertex AI keeps its `v1beta1` default. The process
environment is configuration it trusts, like its config file; set it from
nothing a ticket can reach.

## The dependency line

With [adk](/modules/adk.md) (`internal/agent/adk` and `internal/agent/adk/mcp`),
this is one of the only three packages in the module that imports ADK or genai,
and the sole package allowlisted to import `cloud.google.com/go/auth` (for
in-process Vertex credential loading and ADC checks). `cmd/agy-worker` links
none of them: only the standard library and this module. [The architecture
tests](/tooling/architecture-tests.md) hold every boundary
([Go conventions](/standards/go-conventions.md)).
