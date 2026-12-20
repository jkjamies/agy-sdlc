---
type: Package
title: publish package
description: Push, open, label, reply, escalate and unlabel in the owner's name, the marks that show the work is the agent's, and the text helpers that keep quoted text inert on GitHub.
tags: [publisher, push, lease, github, text]
resource: internal/publisher/publish
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-06T21:15:00Z }
verified: { by: human:jkjamies, at: 2026-11-11T18:55:00Z }
---

# publish package

`internal/publisher/publish` does everything the [publish](/workflows/publish.md)
command does on GitHub, with the owner's token.

## Push

`Push(ctx, token, author, committer, change, dir)` turns a patch into one
commit on GitHub:

1. **Validate the input.** The branch must be `agy/<slug>`, or, for a fix
   round on an adopted pull request (`Change.AdoptedBranch` and not
   `Change.NewBranch`), pass `ValidBranchName` (a safe git branch name that
   is never `main`, `master` or `HEAD`); `Parent` must be a full SHA (plus
   optional `MergeParent`, a distinct full SHA on a fix round's existing
   branch), the patch non-empty unless `MergeParent` is set, and a
   protected-path check supplied.
2. **Clone fresh.** In `dir`, it fetches `Parent` at depth 1 (or, when
   `MergeParent` is set, fetches both `Parent` and `MergeParent` with
   progressive deepening until a complete merge base is reached without shallow
   boundary commits above `merge-base` or truncated criss-cross merge bases,
   refusing history that remains incomplete after `--unshallow` such as a
   shallow source repository), and applies the patch to the index (when
   non-empty).
3. **Check again.** It reads the staged files with their modes:
   - symlinks and submodules are refused (except, on a 2-parent merge, a symlink
     already unchanged at `Parent` or `MergeParent` or a submodule deletion
     already present in `MergeParent`), since a `.claude` symlink to an
     innocent directory would put hooks in `.claude` once the branch is checked
     out;
   - hard-protected paths (`Change.Protected`, including edits reaching them
     through committed repository symlinks) are refused, while review-held
     paths (`Change.Held`, when supplied, including edits resolving through
     committed symlink aliases) are independently verified and
     returned sorted in `Pushed.Held` (running optional `Change.BeforePush(held)`
     before updating the remote branch, and on a 2-parent merge running an
     independent 3-way merge of `Parent` and `MergeParent`, refusing any 3-way
     conflict on a hard-protected path—including moved-aside `~` entries from
     file/directory collisions—before applying the patch, verifying that every
     hard-protected path in the final staged tree matches that clean 3-way merge blob,
     recording any review-held path that conflicted or diverged from its clean
     3-way merge blob in `Pushed.Held`, and recording `Pushed.CleanMerge` when the
     merge was conflict-free and the final tree equals that untouched 3-way merge
     tree);
   - each added or changed file is scanned for credentials against its parent
     version (and against both `Parent` and `MergeParent` on a 2-parent merge),
     lazily including the committed parent blobs of all staged paths in the
     diff so moving or splitting an existing file does not flag pre-existing
     exact-match fixture tokens.
4. **Commit.** The author and committer are the accounts the caller names,
   each with GitHub's noreply address, `<id>+<login>@users.noreply.github.com`,
   and hooks are off (using `git commit-tree <tree> -p <Parent> -p
   <MergeParent>` for a 2-parent merge commit so `MergeParent` becomes parent 2
   on `HeadRef`). The publisher names the App's bot as author and the
   owner as committer, or the owner as author with the bot as co-author
   ([publish](/workflows/publish.md)).
5. **Push with a lease.** The push uses
   `--force-with-lease=refs/heads/<branch>:<expected>`:
   - For a new branch the expected value is empty, which means the branch must
     not exist.
   - For a fix round it is the parent, so the branch must still be where the
     agent started. The new commit has `Parent` as its first parent, so the push
     is a fast-forward.
   - Either way nothing anyone else pushed can be overwritten, and GitHub
     enforces it atomically.
6. **Say why a push failed,** from where the branch is now:
   - **It holds an identical commit** (the same tree, parent or both parents on
     a merge commit, author and message, read from the raw object): that is
     adopted. It is a retry after a crash.
   - **A fix round's branch is somewhere else, or gone:** someone pushed
     to it, updated it or deleted it while the round ran. The error wraps
     `ErrBranchMoved`, naming where the branch is and where the fix was
     made, so the orchestrator plans the round again rather than retry a
     push that would be refused every time ([orchestrate](/workflows/orchestrate.md)).
   - **A new branch that exists already,** or a branch still where the fix
     was made, as when the network or a rule refused the push: the push's
     own error, for a later attempt.

The token, the owner's, reaches git only as a host-scoped
`http.<origin>/.extraheader` derived from `Change.Remote`'s origin (defaulting
to `https://github.com`, or the bound account's `web` origin such as a GHE host
passed by [flow](/modules/flow.md)), set through `GIT_CONFIG_COUNT=1`
environment variables with `GIT_ALLOW_PROTOCOL=https` (loopback `http` in
tests), `-c http.followRedirects=false`, `-c core.askPass=`, and
`-c credential.helper=`: never in arguments, which other users can list, nor on
disk, and never following HTTP redirects off-origin. Git's error output is
masked before it's returned.

## The other calls

| Function | Does |
|---|---|
| `OnBranch(ctx, api, owner, repo, branch, sha)` | whether `sha` is the branch's tip or one of its ancestors, by the compare API |
| `Behind(ctx, api, owner, repo, baseSHA, headSHA)` | whether `headSHA` is behind `baseSHA` (`behind_by > 0`, or compare `status` `"behind"` or `"diverged"` when `behind_by` is zero), by the compare API, used to detect behind-base pull requests even on drafts or repositories without strict status checks ([resolve](/workflows/resolve.md)) |
| `OpenPR(ctx, api, pr)` | opens the pull request, as a draft when `pr.Draft`, and says whether GitHub made a draft. `NoDrafts(err)` says REST (`422`) or GraphQL refused a draft because the repository can't have drafts |
| `MarkReady(ctx, gql, nodeID)` | takes a draft out of draft, by its GraphQL node ID: GitHub offers this only through GraphQL (without an expected head SHA, so `pushWithGuards` leaves a pull request converted to draft before a rejected push in draft rather than restoring readiness blindly) |
| `MarkDraft(ctx, gql, nodeID)` / `EnsureDraft(...)` / `EnsureDraftState(...)` | converts a ready pull request back to a draft (`convertPullRequestToDraft`) by its GraphQL node ID, or leaves an existing draft untouched |
| `Comment(ctx, api, owner, repo, number, body)` | posts a comment; the caller defuses and scans the text |
| `FindPR(ctx, api, owner, repo, branch)` | the open pull request from a branch in the same repo, if any, and whether it is a draft, so a retry adopts one an earlier attempt opened |
| `RequestReview(ctx, api, owner, repo, number, reviewers)` | asks people, and teams written `org/team`, to review, as a step of its own that can be retried. GitHub finds a team by its slug in the repository's organization, so another organization's team is refused before anything is asked. With no one to ask, it does nothing |
| `AddLabel(ctx, api, owner, repo, number, label)` | puts a label on, which GitHub creates if the repository lacks it. `AgentLabel`, `agent-authored`, marks every pull request the agent opens |
| `Reply(ctx, api, owner, repo, number, commentID, body)` | answers a review thread through the comment that started it |
| `RequiresCurrent(ctx, api, owner, repo, branch)` | whether a pull request into a branch merges only once it is current with it: a ruleset's required status checks with their strict policy on it, or its classic branch protection's, read through its own endpoint, which takes the Administration read permission the App doesn't have, so an error there says it can't tell. A 404 there is GitHub's answer for a branch with no classic protection |
| `UpdateBranch(ctx, api, owner, repo, number, head)` | asks GitHub to bring a pull request's branch up to date with its base, by merging the base into it, never a rewrite, and only while the branch is still at `head` |
| `ResolveThread(ctx, gql, threadID)` | marks a review thread resolved, by its GraphQL node ID: GitHub offers this only through GraphQL. Resolving one twice changes nothing |
| `Escalate(...)` / `EscalateDraft(...)` | adds the label, assigns the person, takes the draft the agent opened out of draft unless asked to keep it one (`Escalate`), or converts an already-ready pull request back to a draft before posting the handoff comment when review-held changes were pushed (`EscalateDraft`, returning conversion or `NoDrafts` errors before commenting so review-held changes never complete handoff as a ready pull request), then comments. A draft that has been ready before is someone's choice and stays one. Labels, assignees and draft transitions can be done twice harmlessly, but a comment can't, so the comment comes last and only after the label and assignee are on. A retry after a failure never posts it twice. A draft that can't be readied doesn't hold the handoff back: the comment says so. Both take a `Writer`, REST and GraphQL both |
| `Unlabel(...)` | takes a label off; a label that isn't there isn't an error |
| `BotFor(ctx, api)` | forwards to [githubapp](/modules/githubapp.md)'s `BotFor` (with `API` and `Account` aliased from `githubapp`) to resolve the App's bot account, `<slug>[bot]`, and its user ID, for the commits' author |
| `BranchFor(key)` | `agy/` plus the ticket key, made safe for git while keeping its case |

## Text

The text helpers quote text that people or the agent wrote, and make it inert
on GitHub, now and after GitHub copies a title or description into a merge
or squash commit on the default branch. `codeBlock` word-wraps quoted prose
lines past `88` visible columns (`maxCodeBlockWidth`, excluding zero-width
spaces) on word boundaries while preserving blank lines, leading indents,
hanging indents on numbered and bulleted list items, and unbroken long tokens
(paths, URLs, SHAs)—leaving excessively indented lines (`>= width/2`) or lines
whose wrapped continuation indentation would exceed `2x` byte expansion
unwrapped—then runs `defuse` on the wrapped text (so whitespace normalization
cannot turn doubled-space or tab-separated directive-like text into a live
directive) and sizes the outer backtick fence from the final body
(`longestRun`); `fencedBlock` keeps exact line-oriented path lists
(`ProtectedSummary`) unwrapped.

- `Title` returns the defused single-line ticket title (defaulting to
  `"agent change"`), truncated to `200` bytes (`maxTitleBytes`). For Jira
  tickets (`Source == "jira"`) whose valid `keyPattern` key is not already
  present in the truncated title, it appends `" (<KEY>)"`, truncating the title
  body first so the suffix stays intact and Jira's GitHub integration links the
  pull request without breaking Conventional Commit prefixes such as `feat:` or
  `fix(scope):`; GitHub, scheduled, and manual tasks omit any key prefix or
  suffix.
- `CommitMessage`, `FixMessage` (`chore: address review on #<number>, fix round <round>`),
  and `SyncMessage` (`chore: sync #<number> with <base>`) write clean
  Conventional Commit subjects (with square brackets converted to parentheses)
  and end with a trailer block carrying `Refs: <key>` (omitted when
  `t.Ticket.Key` does not match `keyPattern`), `Agy-Task:`, and, for review or
  check fixes, `Agy-Round:`, or for pure upstream base syncs, `Agy-Sync:`.
- `TicketNote`, `PlanNote` and `QuestionsPlanNote` build comments on tickets:
  `TicketNote` defuses `lead` while keeping validated `github.com` pull request
  URLs (`IsPullURL`) intact—even when an owner or repository slug contains a
  word like `fix`—and quotes `reason` as a scrubbed, wrapped `codeBlock`; `PlanNote` notes
  `Open questions: none (0 open questions).` and quotes a plan
  whole as a wrapped `codeBlock` (refusing if over `MaxPlan` or holding a credential),
  and `QuestionsPlanNote` precedes the draft plan block with a numbered `Open
  questions:` `codeBlock` when the planning pass surfaced questions for the
  owner (or delegates to `PlanNote` when there are none). `Scrub` withholds text
  that matches a credential rule before callers shorten or store untrusted
  worker reasons, so truncation cannot split a token past a scan.
- `Body` and `Handoff` build the pull request description and the handoff
  comment. `Body` opens with `Banner`, which says the agent wrote the pull
  request and opened it in its owner's name, through the App. For an
  unreviewed change it says, where the review's result would be, that no
  CodeRabbit review covers it, quoting the worker's reason as a wrapped `codeBlock`,
  withheld if it looks like it holds a credential, and how it waits for its
  owner, a draft or, where drafts can't be, labeled. When review-held files were
  modified (`ProtectedSummary`, deduplicating exact original paths before
  escaping whitespace), `Body` (`fencedBlock`) and `Handoff` list the modified
  review-held paths for owner review and keep the pull request a held draft
  (`needs-human`), stating that submitting a new review or posting a qualifying
  new unedited top-level owner comment (excluding edited comments, `/sync`, and
  single-line `@coderabbitai` commands) lifts `needs-human`, while unresolved
  threads or that qualifying comment start a fix round and a held draft stays a
  draft until the owner marks it ready. Finding and question lists format each
  entry with a `[severity] path:line — title` header (plus bypass tag in
  `BypassedSummary`) and `2`-space wrapped continuations: `nonBlockingList`
  remains title-only, while `questionList` and `BypassedSummary` render
  `2`-space indented, wrapped multi-line `Comment`/`Note` blocks underneath
  with blank lines separating entries. When local CodeRabbit CLI
  findings were bypassed (`BypassedSummary`), `Body` includes a defused summary
  of them for manual review and keeps the pull request a draft when any bypassed
  finding was blocking (`HasBypassedBlocking()`); when `Result.ReviewSkippedReason`
  is `"low_risk"` or `"resolve"`, `Body` explicitly states that local CLI review
  was skipped and CodeRabbit's pull request review covers the change without
  holding the PR as `unreviewed`; when a single-pass CLI review triggered a
  post-review fix turn that passed local checks, `Body` distinguishes fixed
  findings (`Result.FixedFindings`, rendered under `Addressed CLI findings`
  pending CodeRabbit pull request review confirmation) from declined findings
  (`Result.DeclinedFindings`, rendered under `Declined findings`) instead of
  labeling fixed findings as declined or claiming nothing was found at blocking
  severity; and when the review log included speculative
  `Question:` verification probes (`IsQuestion()`), `Body` renders a defused,
  credential-scrubbed list under `Verification questions` for manual owner
  review. When `Result.UIVerification` is present, `Body` also renders a
  defused, credential-scrubbed `#### Automated agent UI verification` section
  (explicitly labeled as an automated agent check, not a human approval or
  sign-off) with the provider, platform, status, scenario verdicts table,
  optional `**Deviations from upfront plan:**` callout, and a note that
  screenshots and recordings stay on the local dashboard only. It closes with a horizontal rule, a standalone run-telemetry line
  (task ID, rounds, optional defused inline-code model ID, CodeRabbit CLI
  reviews, and tokens), and a separate workflow status / next-step paragraph.
- `AgentMarker`, a hidden HTML comment, is in the description and in every
  comment the agent posts on a pull request. The agent posts as the owner,
  so the marker, from the owner's account, is how the resolver tells the
  agent's words from the owner's ([resolve](/workflows/resolve.md)).

| Threat | Defence |
|---|---|
| a mention pages someone or commands a bot, as `@coderabbitai ignore` would | a zero-width space after every `@` |
| a closing keyword followed by a GitHub issue reference (`#N`, `owner/repo#N`, `GH-N`, or `github.com/<owner>/<repo>/issues/N`), such as `Fixes #1` or `Resolves: https://github.com/o/r/issues/9`, closes an issue on merge | a zero-width space inside the matched keyword (leaving bare prose and Conventional Commit prefixes such as `fix:` or `fix(scope):` intact) |
| a skip directive, such as `[skip ci]`, switches CI off | its brackets become parentheses; commit messages carry no brackets at all |
| a link or image is injected | quoted text goes in code blocks or spans, with fences longer than any backtick run inside; table cells escape their pipes |
| a malformed key or URL | keys must match a pattern, and only plain https URLs become links |
| a credential in the agent's text | `CheckOutgoing` refuses it before the push; `Handoff` and the replies withhold that text |
| a fast-model PR authoring pass checks human checklist boxes or adds fake sign-offs | `SanitizeAuthoredPR` force-unchecks all markdown checkboxes to `[ ]`, strips `Signed-off-by`/`Reviewed-by`/`Approved-by`/HTML comments/`Closes #N` lines, and `BodyWithAuthor` wraps output in trusted `AgentMarker`, `Banner`, verified ticket link, and worker-verified sections; `SelectPRTemplate` matches GitHub native single/multi-template dirs (`MatchTemplatePaths`) read via `Change.OnBaseClone` from `BaseSHA` without modifying target repos |

The agent answers review threads by its verdict, quoting its own words as
code ([publish](/workflows/publish.md)):
- `FixedReply(sha, note)`: `Fixed in <sha>:` and what it changed, on one
  line, or `Fixed in <sha>.` alone;
- `DeclinedReply(note)`: that it changed nothing because it judged the
  thread mistaken, and its reason;
- `QuestionReply(note)`: that the thread needs the owner's decision, and
  the agent's question.

Each opens with `Tag`, "🤖 **agy-sdlc agent:**", as `ReadyNote`,
`TakeoverNote`, `DisconnectNote` and
`Handoff` do, and ends with the marker. CodeRabbit can learn from replies in
its threads. That is governed in CodeRabbit, through its learnings and their
approval, rather than by keeping the agent from saying why.

`RoundReply(head, commit, checks, comments)` answers a round's failing checks
of `head` and/or top-level owner pull-request comments in a single comment,
placing every `CheckMarker(head, name)` and non-omitted
`CommentMarker(commentID)` (`<!-- agy-sdlc:comment-<id> -->`) on header lines
before `AgentMarker`. `ChecksReply(head, commit, answers)` and
`CommentsReply(commit, answers)` delegate to `RoundReply` for single-section
replies (`CheckMarker` hashes the check name case-insensitively so no CI text
goes in a marker; `CommentAnswer.OmitMarker` omits the marker on truncated
comments that exceeded `queue.MaxItem`). `RoundHandoff(reason, head, commit,
checks, comments, open)` consolidates a resolve round's handoff into one
top-level pull request comment carrying `HandoffMarker`, each `CheckMarker`,
and each non-omitted `CommentMarker` before `AgentMarker`, listing fixed and
declined check and comment outcomes once, keeping every `needs_person` check
and top-level comment visible under `Needs a person:` even when review threads
exceed `maxThreadsListed` (`30`), bounding the combined comment body within
`60,000` bytes (under GitHub's `65,536`-character limit) while preserving
header markers and the closing instructions, neutralizing `<!--` in untrusted
notes, and withholding credentials.

`ReadyNote(head, note)` is the comment that says why a ready pull request is
handed off to reviewers at `head`, tagged with `ReadyMarker(head)` (matched
across heads via `ReadyMarkerPrefix`, `<!-- agy-sdlc:ready `), so Step 2
reviewer handoff runs at most once per pull request. The note is defused like
every other text the agent posts. `AskCodeRabbit(head)` asks CodeRabbit to
review a ready pull request at `head`: the fixed `@coderabbitai review`, tagged
with `AskMarker(head)` (`<!-- agy-sdlc:review-asked <head> -->`) and
`AgentMarker`. `AskCodeRabbitVerify(head)` asks CodeRabbit to verify a ready
pull request at `head`: the fixed `@coderabbitai verify`, tagged with
`VerifyMarker(head)` (`<!-- agy-sdlc:verify-asked <head> -->`, matched across
heads via `VerifyMarkerPrefix`) and `AgentMarker`. Both are fixed commands with
zero untrusted text, posted as separate comments when both are due, and all
three markers hold the head only as a full SHA.
