---
type: Package
title: models
description: The models the orchestrator's agents run on, through ADK's model interface, covering Ollama on this machine through a small adapter, Gemini through genai, and how a provider is chosen.
tags: [adk, models, ollama, gemini]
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
[planner](/modules/planner.md) and a strong one for plans. It refuses what
`Config.Validate()` refuses, which the doctor asks too: a provider other
than these two, missing names, a negative `num_ctx`, or an Ollama host
the table rules out.

| `provider` | Models | Credentials |
|---|---|---|
| `ollama` | served by Ollama on `host`, `http://127.0.0.1:11434` by default, such as `gemma4:12b` and `gemma4:26b` | none. `host` must be this machine over http, or any host over https, since tickets travel in every request |
| `gemini` | ADK's own Gemini model, through genai | genai's environment: `GOOGLE_GENAI_USE_VERTEXAI` (or `GOOGLE_GENAI_USE_ENTERPRISE`), `GOOGLE_CLOUD_PROJECT`, `GOOGLE_CLOUD_LOCATION` and application default credentials for Vertex AI, or `GOOGLE_API_KEY` or `GEMINI_API_KEY` |

genai also reads `GOOGLE_GEMINI_BASE_URL` and `GOOGLE_VERTEX_BASE_URL`, which
send every request somewhere else, and `GOOGLE_GENAI_API_VERSION`, which
chooses the API version; when `GOOGLE_GENAI_API_VERSION` is unset, `New`
keeps the Gemini Developer API path on `v1beta` (so preview and `-latest`
model aliases continue to work) while leaving Vertex AI on its `v1beta1`
default. The orchestrator's environment is configuration it trusts, like its
config file; set it from nothing a ticket can reach.

## The Ollama adapter

ADK has no Ollama model, so `Ollama` adapts Ollama's `/api/chat` with the
standard library rather than the `ollama` module.

- **What it maps:** the system instruction becomes a `system` message; user
  and model turns become `user` and `assistant` messages. An output schema,
  which ADK sets as `ResponseSchema` when an agent has an `OutputSchema`,
  goes to Ollama's `format` as a JSON Schema, so the answer is constrained to
  it. A temperature and `num_ctx` go to its options.
- **It never truncates.** Every request sends `truncate: false` and
  `shift: false`. By default Ollama fits a prompt that is too long for the
  context by dropping its start, and the instruction with it, so a long
  ticket would be all the model saw. Off, an oversized prompt is an error,
  which triage counts like any other failure. Set `num_ctx` large enough for
  the longest ticket expected ([Machine setup](/tooling/machine-setup.md)).
- **It always streams.** Ollama answers in lines of JSON. Asked not to stream,
  it buffers the whole answer, and a long one can outlast the response
  timeout. With `stream`, each line that carries text, other than the last,
  goes on as a partial response, and the last is complete either way, with
  token counts.
- **What it refuses:** requests that carry tools or function calls. The
  orchestrator's agents use neither, and a request it can't serve fails
  rather than lose part of what it asked.
- **Limits:** an answer stops at 1 MB, and a line at 4 MB. An error body is
  read to 64 KB at most, and an error's text is quoted to 300 bytes, since
  errors end up in records and logs. A stream that ends before Ollama says it
  is done is an error, as is any error line.

## Asking Ollama what it has

`Missing(ctx, config)` asks Ollama's `/api/tags` which of the configured
models it hasn't pulled, so the doctor can say so before triage fails on it
([doctor](/modules/doctor.md)). A model pulled without a tag counts under
its `:latest` name too. It holds the host to the same rule as the models,
this machine over http or anywhere over https, and doesn't ask Gemini,
whose credentials come from genai's environment. A host with a user or
password is refused without being quoted.

## The dependency line

With [planner](/modules/planner.md), this is the only package that imports ADK
or genai. The worker, which runs agent-written code, links neither: only the
standard library and this module. [The architecture tests](/tooling/architecture-tests.md)
hold both lines ([Go conventions](/standards/go-conventions.md)).
