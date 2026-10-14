---
type: Platform-Package
title: tickets
description: The ticket sources, GitHub Issues through the App and Jira Cloud through an API token, covering what qualifies, how tickets are read, and how the framework reports back on them.
tags: [tickets, github, jira, sources]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/tickets
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-13T23:45:00Z }
---

# tickets

`internal/tickets` finds work in ticket systems and reports back on it. A
ticket qualifies when it is open, assigned to the owner, and labeled with the
trigger label (`AGY`), matched without regard to case.

```go
type Source interface {
	Name() string
	Find(ctx) ([]Ticket, error)              // what qualifies now
	Get(ctx, key) (Ticket, bool, error)      // one ticket again; false once it stops qualifying
	Comment(ctx, key, text) error            // a note, defused and scanned by the caller
	Link(ctx, key, title, url) error         // the pull request
	Comments(ctx, key, since) ([]Remark, error) // comments made since, oldest first, the owner's marked
}
```

`Comments` is how the orchestrator reads the owner's `/approve`
([orchestrate](/workflows/orchestrate.md)). On GitHub the owner is the
assignee login. On Jira it is the token's account.

What happens between finding a ticket and reporting on it lives in the
[task table](/modules/store.md), not on the ticket. A source needs no write
access until there is something to say, and no label marks a ticket started.

## GitHub Issues

`tickets.GitHub` reads one repository's issues with an installation token
from the App.

- **The query:** open issues assigned to the owner. The label is matched here
  rather than in the query, so its case doesn't matter, and pull requests,
  which the issues API also returns, are skipped. It pages 100 at a time.
- **Keys:** `owner/repo#12`. The pull request body then starts with
  `Closes owner/repo#12`, so GitHub links and closes the issue on merge.
- **`Link`:** a comment with the pull request's URL and nothing else.
  GitHub shows the title beside the link by itself, and a title written here
  would be ticket text rendered as the App's markdown.

## Jira Cloud

`tickets.Jira` uses REST v3 with Basic auth: the owner's email and an API
token, kept in a file that only its owner can read.

- **The query:** `POST /rest/api/3/search/jql` with
  `assignee = currentUser() AND statusCategory != Done`. The token belongs to
  the owner, so `currentUser()` is the owner. The label and the project are
  matched in code.
- **The assignee:** every issue, whether found or read again, must be
  assigned to the token's account, which is read once from `/myself`. An
  issue reassigned away from the owner stops qualifying.
- **Paging:** `nextPageToken`, at most 20 pages. A token that comes back twice
  ends the search, since this endpoint has been seen to loop.
- **Projects:** the config maps each Jira project to a repo config, such as
  `KW` to `kodalitywasm`. Tickets in other projects don't qualify.
- **Descriptions:** Jira sends them in Atlassian Document Format, flattened
  here to plain text. Blocks become lines, list items get a dash, and mentions
  and links become their text. An attribute of an unexpected type is skipped
  rather than losing the rest.
- **A search that stops early,** at the page cap, still gives the tickets it
  found.
- **Comments:** written as ADF paragraphs.
- **`Link`:** a remote link whose global ID is the pull request's URL, so
  linking twice updates it rather than adding a second.
- **Keys:** they must look like Jira keys, such as `KW-12`, before they go in
  a URL.
- **Errors:** they carry the status and the start of the body, never the
  Authorization header.
