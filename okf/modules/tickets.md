---
type: Platform-Package
title: tickets
description: The ticket sources, GitHub Issues as the owner through the App and Jira Cloud through an API token, covering what qualifies, how tickets are read, and how the framework reports back on them.
tags: [tickets, github, jira, sources]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/tickets
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T23:06:00Z }
---

# tickets

`internal/tickets` finds work in ticket systems and reports back on it. A
ticket qualifies when it is open, or on Jira in any status outside the Done
category, assigned to the owner, and labeled with the trigger label
(`AGY`), matched without regard to case. No status or column counts beyond
that: the label is what hands a ticket over.

```go
type Source interface {
	Name() string
	Find(ctx) ([]Ticket, error)              // what qualifies now
	Get(ctx, key) (Ticket, bool, error)      // one ticket again; false once it stops qualifying
	Comment(ctx, key, text) (time.Time, error) // a note, defused and scanned by the caller; when the system recorded it
	Link(ctx, key, title, url) error         // the pull request; only a github.com pull request URL
	Comments(ctx, key, since) ([]Remark, error) // comments made since, oldest first, the owner's marked
}
```

`Comments` is how the orchestrator reads the owner's `/approve`
([orchestrate](/workflows/orchestrate.md)), against the time `Comment` gave
for the request, so both times come from the ticket system's clock. A
`Remark` is the owner's only when the owner wrote it and nobody else changed
it:
- **On GitHub,** the owner is the `owner` login in the App's config, and
  other assignees don't count. The comment must not be posted through an app
  acting for the owner, and must never have been edited: GitHub doesn't say
  who edited a comment, and anyone with write access can edit anyone's. The
  orchestrator's own notes are posted through the App, so none of them
  counts.
- **On Jira,** the owner is the token's account. If the comment was edited,
  the owner must have edited it. The orchestrator's own notes are posted with
  that token, so they read as the owner's too; none says only `/approve`.

Comments are read at most 10 pages of 100 past `since`. A flood beyond that
fails the read rather than hide an approval behind it.

What happens between finding a ticket and reporting on it lives in the
[task table](/modules/store.md), not on the ticket. A source needs no write
access until there is something to say, and no label marks a ticket started.

## GitHub Issues

`tickets.GitHub` reads one repository's issues as the owner, with their
login, and comments in their name.

- **The query:** open issues assigned to the owner. The label is matched here
  rather than in the query, so its case doesn't matter, and pull requests,
  which the issues API also returns, are skipped. It pages 100 at a time.
- **Keys:** `owner/repo#12`. The pull request body then starts with
  `Closes owner/repo#12`, so GitHub links and closes the issue on merge.
- **`Link`:** a comment saying the agent opened the pull request, with its
  URL and nothing else. GitHub shows the title beside the link by itself,
  and a title written here would be ticket text rendered as markdown in the
  owner's name. Anything but a pull request URL on github.com is refused,
  in both sources.

## Jira Cloud

`tickets.Jira` uses REST v3 with Basic auth: the owner's email and an API
token, kept in a file that only its owner can read.

- **A token with scopes** is refused at the site's own address, so its
  requests go through Atlassian's gateway, `Gateway(cloudID)`, which is
  `https://api.atlassian.com/ex/jira/<cloud ID>`, while tickets still link
  to the site (`API` beside `BaseURL`). It needs scopes that cover every
  call below: the search, reading an issue and its comments, posting a
  comment and a remote link, and `/myself`. Atlassian's classic scopes
  `read:jira-work`, `write:jira-work` and `read:jira-user` do. A cloud ID
  must look like one before it goes in a URL.
- **Whose cloud ID it is:** `SiteCloudID` asks the site's
  `/_edge/tenant_info`, with no credential, which cloud ID is its own. The
  page and the doctor ask it before the token goes to the gateway, so a
  cloud ID copied from another site, which would send every request there
  while every link named this one, is refused.
- **Redirects** are followed only within the scheme and host a request was
  sent to. Go keeps the `Authorization` header on a redirect to the same
  host or one under it, whatever the scheme, so the token could otherwise
  go over plain http, or to a host the config never named.

- **The query:** `POST /rest/api/3/search/jql` with
  `assignee = currentUser() AND statusCategory != Done`. The token belongs to
  the owner, so `currentUser()` is the owner. The label and the project are
  matched in code.
- **The assignee:** every issue, whether found or read again, must be
  assigned to the token's account, which is read once from `/myself`. An
  issue reassigned away from the owner stops qualifying.
- **`Myself`** reads the same `/myself` to say whose the token is: the
  connection test for the doctor ([doctor](/modules/doctor.md)). The name
  is Jira's, so it is shown as text.
- **Paging:** `nextPageToken`, at most 20 pages. A token that comes back twice
  ends the search, since this endpoint has been seen to loop.
- **Projects:** the config maps each Jira project to its repo configs.
  Tickets in other projects don't qualify.
  - **One repo,** such as `"KW": {"repos": ["kodalitywasm"]}`: every
    ticket of the project is that repo's work. A project is always an
    object: a repo's name alone is refused, with the object to write
    instead.
  - **Several,** for a project that spans repos, such as Android, iOS and
    a backend: `"MOB": {"repos": ["android-app", "ios-app", "backend"],
    "components": {"Android": "android-app", "iOS": "ios-app"}}`. Each
    ticket names its repo, and the agent never guesses:
    1. a label `repo:<name>` naming one of the project's repos, matched
       without regard to case. Labels naming two of them, or one naming a
       repo outside the project, choose none;
    2. else its Jira components, when those the project maps all name one
       repo. Components it doesn't map are ignored;
    3. else the project's only repo, if it has one.
  - **A ticket that names no single repo** still qualifies, with no repo and
    a reason saying how to name one, so the owner hears of it
    ([orchestrate](/workflows/orchestrate.md)). One that names more than
    one is told to split into a ticket per repo, such as a sub-task each,
    since a ticket is one repo's work. Its labels and components
    are its own text: they are compared, never repeated, and the reason is
    written from the config alone.
  - **The config is checked when it loads:** a project is an object that
    names at least one repo, each once and each a repo config's name, and
    each component one of its own repos. The orchestrator config is decoded
    strictly, so a misspelt key in a project is refused too.
- **Descriptions and comments:** Jira sends them in Atlassian Document
  Format, flattened here to plain text. Blocks become lines, list items get a
  dash, and mentions and links become their text. Code and quotes keep
  markdown's markers, backticks, fences and `>`, so quoted or example text
  never reads as what the writer said. An attribute or mark of an unexpected
  type is skipped rather than losing the rest.
- **A search that stops early,** at the page cap, still gives the tickets it
  found.
- **Comments:** written as ADF paragraphs, and read newest first, a page at
  a time, until they pass `since`.
- **Times:** Jira's own form, such as `2026-10-13T12:00:00.000-0600`, with
  or without milliseconds, or RFC 3339. A comment whose time can't be read
  fails the read, so an approval never goes unseen without a word. A posted
  comment's unreadable time comes back as unknown instead, since failing
  would post the comment again.
- **`Link`:** a remote link whose global ID is the pull request's URL, so
  linking twice updates it rather than adding a second.
- **Keys:** they must look like Jira keys, such as `KW-12`, before they go in
  a URL.
- **Errors:** they carry the status and the start of the body, never the
  Authorization header.
