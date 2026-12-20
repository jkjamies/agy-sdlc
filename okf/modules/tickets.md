---
type: Package
title: tickets
description: The ticket sources, GitHub Issues as the owner through the App and Jira Cloud through an API token, covering what qualifies, how tickets are read, and how the framework reports back on them.
tags: [tickets, github, jira, sources]
resource: internal/orchestrator/tickets
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-10T15:25:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-11T18:55:00Z }, { by: agent:antigravity, at: 2026-11-14T02:15:00Z }, { by: human:jkjamies, at: 2026-11-18T15:52:00Z }]
---

# tickets

`internal/orchestrator/tickets` finds work in ticket systems and reports back on it. A
ticket qualifies when it is open, or on Jira in any status outside the Done
category, assigned to the owner, and labeled with the trigger label
(`AGY`), matched without regard to case. No status or column counts beyond
that: the label is what hands a ticket over.

```go
type Source interface {
	Name() string
	Find(ctx) ([]Ticket, error)                  // what qualifies now
	Get(ctx, key) (Ticket, bool, error)          // one ticket again; false once it stops qualifying
	Comment(ctx, key, text) (time.Time, error)   // a note, defused and scanned by the caller; when the system recorded it
	Link(ctx, key, title, url) error             // the pull request; only a github.com pull request URL
	Comments(ctx, key, since) ([]Remark, error)  // comments made since, oldest first, the owner's marked
	Unlabel(ctx, key) error                      // removes trigger label (absent is no-op; Jira ignores 404, GitHub fails on issue-read 404)
	UnlabelRepo(ctx, key, repo) (bool, error)    // removes repo:<repo> label when present; reports if removed
}

type IntakeState interface {
	IntakeEnabled() bool // reports whether a source scans for new tickets (false for off sources or empty Jira projects)
}

type Labeler interface {
	TriggerLabel() string // reports the live trigger label configured on a ticket source
}
```

`IntakeEnabled(src)` returns `false` when `src` is `nil` or implements `IntakeState` returning `false`, and `true` otherwise; `cmd/agy-orchestrator`'s `offSource` and `*Jira` with empty `Projects` return `false` so turning a source off preserves repickup suppression. `TriggerLabel(src)` returns the trimmed trigger label from `Labeler` (`GitHub`, `*Jira`, and `offSource` forwarding to its wrapped source) or `""` when unimplemented.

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

- **The query:** open issues assigned to the owner, with `labels=<trigger>`
  sent on the REST request when a trigger label is configured (and contains no
  commas; still case-insensitively matched in code), skipping pull requests,
  which the issues API also returns. It pages 100 at a time.
- **Keys:** `owner/repo#12`. The pull request body then starts with
  `Closes owner/repo#12`, so GitHub links and closes the issue on merge.
- **Native hydration (`HydrateData`, `DownloadImage`, `DownloadFile`, `GitHubRefResolver`):**
  requests issues and pre-pickup comments (omitting `since` when zero) with
  `application/vnd.github.full+json` (`Client.DoAccept`) so private-repo
  `user-attachments` asset URLs resolve via `body_html` signed image URLs
  without storing `?jwt=...` query parameters or logging them on download errors,
  extracts uploaded non-image file URLs (`FileURLs` under
  `github.com/user-attachments/files/...`) downloaded via `DownloadFile`
  (`Client.Download` with cross-origin `Authorization`/`Cookie`-stripping HTTPS
  redirect protection), enriches same-organization linked PRs with bounded
  `GET /pulls/{N}/files` diffstat/patches (running `ctxbundle.StripMarkdownCode`
  before scanning for issue/PR references and filtering bare `#N` matches
  immediately preceded on the same line by a standalone case-insensitive ordinal
  noun such as `verify`, `review`, `round`, `pass`, `step`, or `check` while
  keeping parenthesized `(#N)`, compound words like `double-check #N`, explicit
  `issue`/`PR`/`ticket`/`fixes`/`see #N`, `owner/repo#N`, and full GitHub URLs),
  and exposes `GitHubRefResolver` for
  cross-source O(1) resolution of explicitly cited GitHub PRs (with bounded
  `/pulls/{N}/files`), commits, and `blob/<sha>/path#L...` permalinks (with an
  optional `LocalBlob` fast path backed by `gitx.Copies.Blob`) across any repo
  readable by the owner's GitHub client for [hydrator](/modules/hydrator.md),
  refusing untrusted off-host downloads without credentials.
- **`Link`:** a comment saying the agent opened the pull request, with its
  URL and nothing else. GitHub shows the title beside the link by itself,
  and a title written here would be ticket text rendered as markdown in the
  owner's name. Anything but a pull request URL on github.com is refused,
  in both sources.
- **`Unlabel` and `UnlabelRepo`:** reads current issue labels (`GET /repos/<owner>/<repo>/issues/<N>`,
  returning a pre-change error on `404` because GitHub returns `404` when access to a private issue is lost), matches `Label` or `repo:<repo>` case-insensitively (`HasRepoLabelFor`), and deletes each match via
  `DELETE /repos/<owner>/<repo>/issues/<N>/labels/<label>` (treating `404` as
  already removed). `UnlabelRejectedBeforeChange(err)` reports `true` only when
  an error guarantees no remote label change occurred (key validation, `GET`
  read failures, or a first non-`408` `4xx` response on `DELETE`/`PUT`), and
  `false` for partial multi-label deletes (`removed == true`), `408`, `5xx`, or
  transport/opaque errors whose remote outcome is unknown.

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

- **The query:** `POST /rest/api/3/search/jql` with validated
  `project in (...) AND assignee = currentUser() AND statusCategory != Done`
  (project keys checked against `jiraProjectKey`). The token belongs to the
  owner, so `currentUser()` is the owner. Labels stay matched in code because
  Jira JQL label matching is case-sensitive.
- **The assignee:** every issue, whether found or read again, must be
  assigned to the token's account, which is read once from `/myself` and cached
  across unchanged reloads via `SetOwnerID` / `OnOwnerID` (keyed in
  `sourceLoader` by site, API, email, and SHA-256 of the token). An issue
  reassigned away from the owner stops qualifying.
- **`Myself`** reads the same `/myself` to say whose the token is: the
  connection test for the doctor ([doctor](/modules/doctor.md)). The name
  is Jira's, so it is shown as text.
- **`ListProjects`** discovers the Jira projects where the token's account has
  activity by querying `POST /rest/api/3/search/jql` with
  `assignee = currentUser() OR reporter = currentUser() OR creator = currentUser() ORDER BY updated DESC`
  (`fields: ["project"]`, `maxResults: 100`, paged with `nextPageToken` up to
  `maxJiraPages` and stopping cleanly at the cap) and unioning
  `GET /rest/api/3/project/recent` best-effort, returning the deduplicated
  `JiraProject` list (`Key` and `Name`) sorted by `Key`, so `serve` startup and
  credential setup can discover and cache the owner's active projects for the
  Setup page ([page](/modules/page.md)) without paging thousands of unrelated
  organization projects.
- **`Project`** reads `GET /rest/api/3/project/<key>` (after checking that
  `key` matches `jiraProjectKey`) to verify that a manually entered project key
  exists and is accessible to the token, returning its canonical `Key` and
  `Name`.
- **Paging:** `nextPageToken`, at most 20 pages. A token that comes back twice
  ends the search with an incomplete-scan error while returning what it found, since this endpoint has been seen to loop.
- **Projects and repository routing:** `Projects` (`jira.projects` in
  `orchestrator.json`) lists the Jira project keys to watch, such as
  `["PROJ", "KW"]`. When `Projects` is empty (such as when Jira credentials
  are first saved before selecting projects), `Find` is a no-op and `doctor`
  warns rather than failing, while `Get` still qualifies already-taken tickets
  on reread by assignment, status and label. When `Projects` is non-empty,
  tickets in other projects don't qualify. Each qualifying
  ticket is routed across the configured repositories (`Repos`, and `KnownRepos`
  when `Repos` is narrowed in `token` mode) by `ChooseRepos` /
  `ChooseReposWithKnown`:
  1. one or more `repo:<name>` labels naming configured repositories
     (`KnownRepos` when set, else `Repos`), matched without regard to case. Any
     `repo:` label naming a repository that isn't configured chooses none;
  2. else any Jira components on the ticket whose names match `Repos`, without
     regard to case;
  3. else the only repository in `Repos`, when there is just one.
  - **One or several repositories:** when `ChooseRepos` matches more than one
    repository, `Ticket.Repo` is the first and `Ticket.Repos` lists them all, so
    the orchestrator spawns a separate record and pull request per repository
    ([orchestrate](/workflows/orchestrate.md)).
  - **A ticket that names no repository** still qualifies, with `Repo` empty and
    `Unrouted` (`RepoGuide`) saying why and how to name one (`repo:<name>` label
    or matching Jira component), written from the config alone: the ticket's
    labels and components are compared, never repeated. In `found`, when the
    ticket carries no invalid `repo:` label (`!HasRepoLabel`) and a `Router`
    ([planner](/modules/planner.md)) is configured, the orchestrator asks
    `Router.Route` to infer the target repository or repositories before falling
    back to `waiting`.
  - **The config is checked when it loads:** each entry in `jira.projects` must
    be a valid Jira project key (`^[A-Z][A-Z0-9_]{0,19}$`), listed at most once;
    the list may be empty before any projects are selected.
- **Descriptions and comments:** Jira sends them in Atlassian Document
  Format, flattened here to plain text. Blocks become lines, list items get a
  dash, and mentions and links become their text. Code and quotes keep
  markdown's markers, backticks, fences and `>`, so quoted or example text
  never reads as what the writer said. An attribute or mark of an unexpected
  type is skipped rather than losing the rest.
- **A search that stops early,** at the page cap, still gives the tickets it
  found.
- **Comments:** written as ADF v1 documents and read
  newest first, a page at a time, until they pass `since`. `adfDoc` converts
  closed fenced markdown code blocks (`3+` leading backticks) into ADF
  `"codeBlock"` nodes (defaulting `"language"` to `"text"` and omitting
  `"content"` when empty) while falling back to plain unmarked paragraphs for
  unclosed fences. Outside code fences, lines become paragraphs where `adfRuns`
  attaches an ADF `"link"` mark strictly to validated
  `https://github.com/<owner>/<repo>/pull/<N>` URLs at clean word/punctuation
  boundaries so pull request URLs in milestone notes are clickable in Jira,
  while quoted untrusted text inside code fences and non-PR URLs remain plain
  unmarked text.
- **Times:** Jira's own form, such as `2026-10-13T12:00:00.000-0600`, with
  or without milliseconds, or RFC 3339. A comment whose time can't be read
  fails the read, so an approval never goes unseen without a word. A posted
  comment's unreadable time comes back as unknown instead, since failing
  would post the comment again.
- **`Link`:** a remote link whose global ID is the pull request's URL, so
  linking twice updates it rather than adding a second.
- **`Unlabel` and `UnlabelRepo`:** reads `GET /rest/api/3/issue/<key>?fields=labels`
  (ignoring `404`), matches `Label` or `repo:<repo>` case-insensitively,
  no-ops cleanly when absent, and removes matches via `PUT /rest/api/3/issue/<key>`
  (`update.labels` `remove`, ignoring `404`) using `write:jira-work`.
- **Keys:** they must look like Jira keys, such as `KW-12`, before they go in
  a URL.
- **Errors:** they carry the status and the start of the body, never the
  Authorization header.
- **Layer 1 hydration (`HydrateData`, `DownloadAttachment`):** requests
  `attachment`, `issuelinks`, `parent`, `/remotelink`, pre-pickup comments, and
  bounded recent comments on parent/linked issues (`maxJiraLinkedComments = 5`)
  using ADF AST link-mark and media-node traversal (`adfExtract`, preserving
  `MediaRefs` so downloaded screenshots map to ticket steps), routing API calls
  through Atlassian's gateway when configured and stripping `Authorization` on
  cross-host HTTPS attachment redirects while failing closed on insecure
  schemes.
