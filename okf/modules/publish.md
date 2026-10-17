---
type: Platform-Package
title: publish package
description: Push, open, label, reply, escalate and unlabel in the owner's name, the marks that show the work is the agent's, and the text helpers that keep quoted text inert on GitHub.
tags: [publisher, push, lease, github, text]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/publish
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T04:36:00Z }
---

# publish package

`internal/publish` does everything the [publish](/workflows/publish.md)
command does on GitHub, with the owner's token.

## Push

`Push(ctx, token, author, committer, change, dir)` turns a patch into one
commit on GitHub:

1. **Validate the input.** The branch must be `agy/<slug>`, the parent a full
   SHA, the patch non-empty, and a protected-path check supplied.
2. **Clone fresh.** In `dir`, it fetches only the parent, at depth 1, and
   applies the patch to the index.
3. **Check again.** It reads the staged files with their modes:
   - symlinks and submodules are refused, since a `.claude` symlink to an
     innocent directory would put hooks in `.claude` once the branch is checked
     out;
   - protected paths are refused;
   - each added or changed file is scanned for credentials against its parent
     version.
4. **Commit.** The author and committer are the accounts the caller names,
   each with GitHub's noreply address, `<id>+<login>@users.noreply.github.com`,
   and hooks are off. The publisher names the App's bot as author and the
   owner as committer, or the owner as author with the bot as co-author
   ([publish](/workflows/publish.md)).
5. **Push with a lease.** The push uses
   `--force-with-lease=refs/heads/<branch>:<expected>`:
   - For a new branch the expected value is empty, which means the branch must
     not exist.
   - For a fix round it is the parent, so the branch must still be where the
     agent started. The new commit is a child of that, so the push is a
     fast-forward.
   - Either way nothing anyone else pushed can be overwritten, and GitHub
     enforces it atomically.
6. **Say why a push failed,** from where the branch is now:
   - **It holds an identical commit** (the same tree, parent, author and
     message, read from the raw object): that is adopted. It is a retry
     after a crash.
   - **A fix round's branch is somewhere else, or gone:** someone pushed
     to it, updated it or deleted it while the round ran. The error wraps
     `ErrBranchMoved`, naming where the branch is and where the fix was
     made, so the orchestrator plans the round again rather than retry a
     push that would be refused every time ([orchestrate](/workflows/orchestrate.md)).
   - **A new branch that exists already,** or a branch still where the fix
     was made, as when the network or a rule refused the push: the push's
     own error, for a later attempt.

The token, the owner's, reaches git only as an `http.extraheader` for
github.com, set through `GIT_CONFIG_COUNT` environment variables: never in
arguments, which other users can list, nor on disk. Git's error output is
masked before it's returned.

## The other calls

| Function | Does |
|---|---|
| `OnBranch(ctx, api, owner, repo, branch, sha)` | whether `sha` is the branch's tip or one of its ancestors, by the compare API |
| `OpenPR(ctx, api, pr)` | opens the pull request, as a draft when `pr.Draft`, and says whether GitHub made a draft. `NoDrafts(err)` says it refused one because the repository can't have drafts |
| `MarkReady(ctx, gql, nodeID)` | takes a draft out of draft, by its GraphQL node ID: GitHub offers this only through GraphQL |
| `Comment(ctx, api, owner, repo, number, body)` | posts a comment; the caller defuses and scans the text |
| `FindPR(ctx, api, owner, repo, branch)` | the open pull request from a branch in the same repo, if any, and whether it is a draft, so a retry adopts one an earlier attempt opened |
| `RequestReview(ctx, api, owner, repo, number, reviewers)` | asks people, and teams written `org/team`, to review, as a step of its own that can be retried. GitHub finds a team by its slug in the repository's organization, so another organization's team is refused before anything is asked. With no one to ask, it does nothing |
| `AddLabel(ctx, api, owner, repo, number, label)` | puts a label on, which GitHub creates if the repository lacks it. `AgentLabel`, `agent-authored`, marks every pull request the agent opens |
| `Reply(ctx, api, owner, repo, number, commentID, body)` | answers a review thread through the comment that started it |
| `RequiresCurrent(ctx, api, owner, repo, branch)` | whether a pull request into a branch merges only once it is current with it: a ruleset's required status checks with their strict policy on it, or its classic branch protection's, read through its own endpoint, which takes the Administration read permission the App doesn't have, so an error there says it can't tell. A 404 there is GitHub's answer for a branch with no classic protection |
| `UpdateBranch(ctx, api, owner, repo, number, head)` | asks GitHub to bring a pull request's branch up to date with its base, by merging the base into it, never a rewrite, and only while the branch is still at `head` |
| `ResolveThread(ctx, gql, threadID)` | marks a review thread resolved, by its GraphQL node ID: GitHub offers this only through GraphQL. Resolving one twice changes nothing |
| `Escalate(...)` | adds the label, assigns the person, takes the draft the agent opened out of draft, unless asked to keep it one, as for a pull request that holds a change no CodeRabbit review covers, then comments. A draft that has been ready before is someone's choice and stays one. Labels, assignees and readying can be done twice harmlessly, but a comment can't, so the comment comes last and only after the label and assignee are on. A retry after a failure never posts it twice. A draft that can't be readied doesn't hold the handoff back: the comment says so. It takes a `Writer`, REST and GraphQL both |
| `Unlabel(...)` | takes a label off; a label that isn't there isn't an error |
| `BotFor(ctx, api)` | the App's bot account, `<slug>[bot]`, and its user ID, for the commits' author. A person's token lists only the installations of the App it came through, so the first names the App |
| `BranchFor(key)` | `agy/` plus the ticket key, made safe for git while keeping its case |

## Text

The text helpers quote text that people or the agent wrote, and make it inert
on GitHub, now and after GitHub copies a title or description into a merge
or squash commit on the default branch.

- `Title` puts the ticket key first.
- `CommitMessage` and `FixMessage` end with `Agy-Task:` and, for fixes,
  `Agy-Round:` trailers.
- `Body` and `Handoff` build the pull request description and the handoff
  comment. `Body` opens with `Banner`, which says the agent wrote the pull
  request and opened it in its owner's name, through the App. For an
  unreviewed change it says, where the review's result would be, that no
  CodeRabbit review covers it, quoting the worker's reason as a code block,
  withheld if it looks like it holds a credential, and how it waits for its
  owner, a draft or, where drafts can't be, labeled. It closes with
  the run's cost: its rounds, the model they ran on, as inline code and
  defused like any text a result brings, its CodeRabbit reviews and its
  tokens.
- `AgentMarker`, a hidden HTML comment, is in the description and in every
  comment the agent posts on a pull request. The agent posts as the owner,
  so the marker, from the owner's account, is how the resolver tells the
  agent's words from the owner's ([resolve](/workflows/resolve.md)).

| Threat | Defence |
|---|---|
| a mention pages someone or commands a bot, as `@coderabbitai ignore` would | a zero-width space after every `@` |
| a closing keyword, such as `Fixes #1`, closes an issue on merge | a zero-width space inside the keyword |
| a skip directive, such as `[skip ci]`, switches CI off | its brackets become parentheses; commit messages carry no brackets at all |
| a link or image is injected | quoted text goes in code blocks or spans, with fences longer than any backtick run inside; table cells escape their pipes |
| a malformed key or URL | keys must match a pattern, and only plain https URLs become links |
| a credential in the agent's text | `CheckOutgoing` refuses it before the push; `Handoff` and the replies withhold that text |

The agent answers review threads by its verdict, quoting its own words as
code ([publish](/workflows/publish.md)):
- `FixedReply(sha, note)`: `Fixed in <sha>:` and what it changed, on one
  line, or `Fixed in <sha>.` alone;
- `DeclinedReply(note)`: that it changed nothing because it judged the
  thread mistaken, and its reason;
- `QuestionReply(note)`: that the thread needs the owner's decision, and
  the agent's question.

Each opens with `Tag`, "🤖 **agy-sdlc agent:**", as `ReadyNote` and
`Handoff` do, and ends with the marker. CodeRabbit can learn from replies in
its threads. That is governed in CodeRabbit, through its learnings and their
approval, rather than by keeping the agent from saying why.

`ChecksReply(head, commit, answers)` answers a round's failing checks of
`head` in one comment: each check's name and what the agent made of it,
fixed in `commit`, not the change's doing, or left to the owner, with its
note, both as code. `CheckMarker(head, name)` tags the answer to each, with
the name, in any case, only as a hash, so no CI text goes in a marker.

`ReadyNote(head, note)` is the comment that says why a draft went ready at
`head`, tagged with `ReadyMarker(head)`, so a retry finds the note it posted.
The note is defused like every other text the agent posts.
`AskCodeRabbit(head)` asks CodeRabbit to review a draft at `head`: the fixed
`@coderabbitai review`, tagged with `AskMarker(head)`, the one command the
agent gives a bot. Both markers hold the head only as a full SHA.
