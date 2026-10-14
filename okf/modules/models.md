---
type: Platform-Package
title: models
description: The models the orchestrator's agents run on, through ADK's model interface, covering Ollama on this machine through a small adapter, Gemini through genai, and how a provider is chosen.
tags: [adk, models, ollama, gemini]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/models
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T23:45:00Z }
---

# models

`internal/models` gives ADK its models, as `model.LLM` values from
`google.golang.org/adk/v2/model`:

```go
type LLM interface {
	Name() string
	GenerateContent(ctx, *LLMRequest, stream bool) iter.Seq2[*LLMResponse, error]
}
```

`New(ctx, Config)` returns a `Pair`: a fast model for
[triage](/modules/triage.md) and a strong one for plans.

| `provider` | Models | Credentials |
|---|---|---|
| `ollama` | served by Ollama on `host`, `http://127.0.0.1:11434` by default, such as `gemma4:12b` and `gemma4:26b` | none |
| `gemini` | ADK's own Gemini model, through genai | genai's environment: `GOOGLE_GENAI_USE_VERTEXAI`, `GOOGLE_CLOUD_PROJECT`, `GOOGLE_CLOUD_LOCATION` and application default credentials for Vertex AI, or `GOOGLE_API_KEY` |

## The Ollama adapter

ADK has no Ollama model, so `Ollama` adapts Ollama's `/api/chat` with the
standard library rather than the `ollama` module.

- **What it maps:** the system instruction becomes a `system` message; user
  and model turns become `user` and `assistant` messages. An output schema,
  which ADK sets as `ResponseSchema` when an agent has an `OutputSchema`,
  goes to Ollama's `format` as a JSON Schema, so the answer is constrained to
  it. A temperature and `num_ctx` go to its options.
- **It always streams.** Ollama answers in lines of JSON. Asked not to stream,
  it buffers the whole answer, and a long one can outlast the response
  timeout. With `stream`, each line goes on as a partial response, and the
  last is complete either way, with token counts.
- **What it refuses:** requests that carry tools or function calls. The
  orchestrator's agents use neither, and a request it can't serve fails
  rather than lose part of what it asked.
- **Limits:** an answer stops at 1 MB. A stream that ends before Ollama says
  it is done is an error, as is any error line.

## The dependency line

With [triage](/modules/triage.md), this is the only package that imports ADK
or genai. The worker, which runs agent-written code, links neither, and
[the architecture tests](/tooling/architecture-tests.md) hold both lines
([Go conventions](/standards/go-conventions.md)).
