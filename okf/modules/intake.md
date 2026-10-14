---
type: Platform-Package
title: intake
description: The webhook endpoint for hosting GitHub and Jira can reach, covering signature checks, deduplication by delivery, which events start a pass, and why an event's body is never trusted.
tags: [webhooks, hmac, triggers, cloud-run]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/intake
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T01:30:22Z }
---

# intake

`internal/intake` receives webhooks, for when the [orchestrator](/workflows/orchestrate.md)
runs where GitHub and Jira can reach it, such as Cloud Run. Locally it polls
and needs no public endpoint. With `webhooks` in its config,
`agy-orchestrator serve` listens as well as polls
([Machine setup](/tooling/machine-setup.md)).

| Route | Signed by | Delivery ID |
|---|---|---|
| `POST /webhooks/github` | `X-Hub-Signature-256` | `X-GitHub-Delivery` |
| `POST /webhooks/jira` | `X-Hub-Signature` | `X-Atlassian-Webhook-Identifier` |
| `GET /healthz` | | |

**An event is only a hint.** A verified one starts a pass sooner, and the
pass reads everything it acts on from the source again. So nothing in an
event's body is trusted, or even parsed.

**What an event must be:**
- **Signed** with its own source's secret: `sha256=` and the hex HMAC-SHA256
  of the raw body, compared in constant time. A source without a secret is
  refused outright, so an empty key can't sign anything.
- **At most 5 MB,** and a `POST`.
- **New:** a delivery ID seen before is answered and starts nothing, so
  retries and replays don't. The last 4,096 are remembered, per source.

**Which events start a pass:** on GitHub, `issues`, `issue_comment` and the
pull request and review events. Others, such as the ping a new webhook
sends, are answered and start nothing. On Jira, every event, since the
webhook is set up for the ones that matter.

**Answers** carry no detail beyond the status: 401 unsigned, 400 no delivery
ID, 413 too large, 404 an unknown route or a source with no secret, and 200
otherwise. Only 200 means delivered, since Jira retries anything else.

**Passes coalesce.** A burst of events, such as a review's comments, starts
at most one pass at once and one more after 10 seconds. Polling goes on at
its interval either way.

The server has read, write and idle timeouts and a 64 KB header limit.
