---
type: Package
title: secretscan
description: The credential rules, how a credential counts as added, and why only rule names are ever reported.
tags: [security, credentials, scanning]
resource: internal/platform/secretscan
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-13T00:00:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# secretscan

An agent can read files outside its checkout, and the repo's checks run code
it wrote, so a key could end up in the working tree or in the agent's own
report. `internal/platform/secretscan` finds credentials before they leave the machine.

## Rules

The rules are few and specific, so they rarely misfire on ordinary code:

| Rule | Matches |
|---|---|
| private key | a whole PEM private-key block, and the header alone |
| private key | the base64 body of an RSA, EC, Ed25519 or OpenSSH private key, header or not, to the end of the base64 run |
| GitHub token | `ghp_`, `gho_`, `ghu_`, `ghs_` and `ghr_` tokens, and fine-grained `github_pat_` tokens |
| Google API key | `AIza…` |
| Google OAuth client secret | `GOCSPX-…` |
| AWS access key | `AKIA…` and `ASIA…` |
| Slack token | `xoxa-`, `xoxb-`, `xoxp-`, `xoxo-`, `xoxs-` and `xoxr-` |
| Anthropic API key | `sk-ant-…` |
| OpenAI API key | `sk-proj-…`, `sk-svcacct-…` and `sk-admin-…` |
| Atlassian API token | `ATATT3…` |

*Why whole blocks and bodies:* every RSA key has the same header line. A rule
that matched only the header would let a real key hide behind a test fixture
already in the file, and would miss a key pasted without its header. The body
prefixes come from keys generated for the purpose, one per format.

Tokens are matched without leading boundaries, even glued to preceding
characters as in `x_ghs_…` (the `AWS access key` rule includes a trailing word
boundary `\b` so 17+-character uppercase identifiers don't false-positive).
Every scanning API (`Found`, `Added`, `AddedAll`, `Baseline.Added`) returns
sorted, deduplicated rule names.

## API

- `Added(before, after)` names the rules that match in `after` but not in
  `before`. Matches are compared by sha256, so a credential a file already
  held, such as a fixture, doesn't count against a change; a different one
  added beside it does. Pass a nil `before` for a new file.
- `AddedAll(after, befores...)` names the rules that match in `after` and do
  not already appear in any of `befores`, scanning each baseline separately so
  bytes at a boundary between two baselines never join into a synthetic match.
- `Baseline` (`NewBaseline(befores...)`, `(*Baseline).Add(befores...)`,
  `Baseline.Added(after, extraBefores...)`) pre-indexes the SHA-256 match
  digests across baseline blobs once—scanning each slice separately without
  retaining raw blob bytes—so multi-file scans (`run` and `publish` when
  moved or split files hold fixture tokens) reuse the digest set across
  candidates instead of rescanning baseline blobs per file.
- `Found(text)` names the rules that match anywhere in a text about to be
  posted.
- `RedactLines(text)` replaces every rule match (including multi-line PEM blocks
  and multi-line base64 private key bodies) expanded to its enclosing line
  boundaries with rule-only `[REDACTED: <rules>]` markers while preserving
  surrounding non-sensitive lines; a final full-string re-scan falls back to
  `[credential withheld: <rules>]` if any match still survives.

Only rule names leave this package. A secret it finds is never printed,
logged or returned.

## Where it runs

- **The worker and validator** ([run](/workflows/run.md), [validator](/modules/validator.md), [workspace](/modules/workspace.md)):
  - before the CodeRabbit review, comparing each changed file with its version
    at the base (or against both `head_sha` and `base_sha` via `AddedAll` on a
    2-parent base sync);
  - on every patch it is about to write, whatever the outcome, and on staged
    check logs (`64 MiB` streaming scan) and live CodeRabbit NDJSON streams.
- **The publisher** ([publish package](/modules/publish.md)):
  - on every staged file before the commit (against both `Parent` and
    `MergeParent` via `AddedAll` on a 2-parent merge commit);
  - on every text it posts.
- **Platform and orchestrator boundaries:**
  - [agy](/modules/agy.md) scrubs live step breadcrumbs, `Envelope.ErrorDetail`,
    and `Run.Denied`/`Run.DeniedDetails`;
  - [gitx](/modules/gitx.md) withholds credential-bearing file diffs or chunks
    in `WriteReviewDiff` and `writeMergeDiffs`;
  - [githubapp](/modules/githubapp.md) scans downloaded GitHub Actions job logs
    whole in `JobLogTail`;
  - [hydrator](/modules/hydrator.md) streams downloaded attachments up to
    `64 MiB` and scrubs MCP tool descriptions, items, and warnings;
  - [app](/modules/app.md), [notify](/modules/notify.md), and config/schedule
    editors reject credential-bearing `owner`, `client_id`, config edits,
    scheduled prompts, and Teams card payloads.

**Limit:** an encoded or split copy of a credential passes. Keeping the
owner's credentials out of the agent's reach is the real defence
([Security](/standards/security.md)).
