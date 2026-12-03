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

`New(ctx, Config)` returns a `Pair`: a fast model for
[planner](/modules/planner.md) and a strong one for plans. `NewModel(ctx, Config, name)`
builds any single `model.LLM` on demand for [adk](/modules/adk.md), and
`List(ctx, Config)` queries `genai` `Models.List` and returns `[]agentrt.Model`.
`Config.Validate()` checks the provider (`gemini` or `vertex`), model names
(`Fast`/`Strong` on `Validate()`, or provider/credentials alone on
`ValidateProvider()`), Vertex `project`/`location`, and private secret files
before any call; `Config.SecretFiles()` returns configured `api_key_file` and
`credentials_file` paths so workers can deny them to checks. Built-in ADK
defaults (`DefaultModel` / `DefaultPlanModel` = `gemini-2.5-pro`,
`DefaultHydratorModel` = `gemini-2.5-flash`) name official Gemini/Vertex IDs
rather than AGY-only aliases.

| `provider` | Models | Credentials |
|---|---|---|
| `gemini` | Gemini Developer API via `google.golang.org/adk/v2/model/gemini` (`genai.BackendGeminiAPI`) | `api_key_file` (regular file owned by the current user with `perm & layout.PrivatePermMask == 0`, allowing both `0400` read-only mounts and `0600`, non-empty, never printed in errors), or `GEMINI_API_KEY` / `GOOGLE_API_KEY` when `api_key_file` is empty |
| `vertex` | Vertex AI via `google.golang.org/adk/v2/model/gemini` (`genai.BackendVertexAI`) | `project` and `location`, with Application Default Credentials / Workload Identity first-class when `credentials_file` is omitted, plus optional `credentials_file` (`0400` or `0600`, user-owned regular file) loaded in-process through `cloud.google.com/go/auth/credentials` without mutating process-global `GOOGLE_APPLICATION_CREDENTIALS` |

genai also reads `GOOGLE_GEMINI_BASE_URL` and `GOOGLE_VERTEX_BASE_URL`, which
send every request somewhere else, and `GOOGLE_GENAI_API_VERSION`, which
chooses the API version; when `GOOGLE_GENAI_API_VERSION` is unset, the Gemini
Developer API path stays on `v1beta` (so preview and `-latest` model aliases
continue to work) while Vertex AI keeps its `v1beta1` default. The process
environment is configuration it trusts, like its config file; set it from
nothing a ticket can reach.

## The dependency line

With [adk](/modules/adk.md) and [planner](/modules/planner.md), this is one of
the only packages that imports ADK or genai, and the sole package allowlisted
to import `cloud.google.com/go/auth` (for in-process Vertex credential loading).
`cmd/agy-worker` links none of them: only the standard library and this module.
[The architecture tests](/tooling/architecture-tests.md) hold every boundary
([Go conventions](/standards/go-conventions.md)).
