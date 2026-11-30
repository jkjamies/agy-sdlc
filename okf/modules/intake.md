---
type: Package
title: intake
description: The webhook endpoint for hosting GitHub and Jira can reach, covering signature checks, deduplication by delivery, which events start a pass, and why an event's body is never trusted.
tags: [webhooks, hmac, triggers, cloud-run]
resource: internal/orchestrator/intake
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-14T02:00:52Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# intake

`internal/orchestrator/intake` receives webhooks, for when the [orchestrator](/workflows/orchestrate.md)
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
- **Signed** with its own source's secret: `sha256=` and the 64-digit hex
  HMAC-SHA256 of the raw body, compared in constant time. A source without a
  secret is refused outright, so an empty key can't sign anything.
- **Small:** at most 1 MB. A body is never held whole: it is read straight
  through the signature check. A request whose headers already rule it out,
  with no signature, no delivery ID or a length over the cap, is refused
  before its body is read.
- **One of a few:** at most 16 are read at once, and a request past that is
  answered 503. Polling catches up on anything dropped.

**A delivery is its signed body.** The signature covers the body alone, not
the delivery ID or event type beside it, so deliveries are told apart by
their bodies: a body seen before starts nothing, whatever ID or event type
comes with it. The last 4,096 are remembered, across both sources.

**Which events start a pass:** on GitHub, `issues`, `issue_comment` and the
pull request and review events; on Jira, every event, since the webhook is
set up for the ones that matter. The event type is a header the signature
doesn't cover, so this only keeps the ping a new webhook sends, and the
like, from starting passes; it guards nothing.

**Answers** carry no detail beyond the status:

| Status | When |
|---|---|
| 200 | taken, or seen before |
| 400 | no delivery ID, or a body that couldn't be read |
| 401 | not signed by the source's secret |
| 404 | an unknown route, or a source with no secret |
| 405 | not a `POST` |
| 413 | over 1 MB |
| 503 | 16 already being read |

Jira counts only 200 as delivered, and retries 408, 409, 425, 429 and 5xx.

**Passes keep their pace.** A pass an event starts waits 5 seconds first, so
Jira's search can catch up with the change, and starts no sooner than 30
seconds after the last pass, the shortest interval polling allows. Events
that arrive while it waits are covered by it. So anyone holding old
deliveries can start passes no faster than polling at its shortest would.
Polling goes on at its interval either way.

**The server** has read, write and idle timeouts and a 64 KB header limit,
and gives events in flight a second when it stops. Each secret must be at
least 32 characters.
