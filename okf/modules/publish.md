---
type: Platform-Package
title: publish package
description: Push, open, reply, escalate and unlabel as the App, and the text helpers that keep quoted text inert on GitHub.
tags: [publisher, push, lease, github, text]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/publish
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T04:37:00Z }
---

# publish package

`internal/publish` does everything the [publish](/workflows/publish.md)
command does on GitHub.

## Push

`Push(ctx, token, bot, change, dir)` turns a patch into one commit on GitHub:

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
4. **Commit as the bot.** The author and committer are `<slug>[bot]` with
   GitHub's noreply address, `<id>+<slug>[bot]@users.noreply.github.com`, and
   hooks are off.
5. **Push with a lease.** The push uses
   `--force-with-lease=refs/heads/<branch>:<expected>`:
   - For a new branch the expected value is empty, which means the branch must
     not exist.
   - For a fix round it is the parent, so the branch must still be where the
     agent started. The new commit is a child of that, so the push is a
     fast-forward.
   - Either way nothing anyone else pushed can be overwritten, and GitHub
     enforces it atomically.
6. **Adopt an identical commit.** If the push fails but the branch already
   holds an identical commit (the same tree, parent, author and message, read
   from the raw object), it is adopted. That is a retry after a crash.

The token reaches git only as an `http.extraheader` set through
`GIT_CONFIG_COUNT` environment variables: never in arguments, which other
users can list, nor on disk. Git's error output is masked before it's
returned.

## The other calls

| Function | Does |
|---|---|
| `OnBranch(ctx, api, owner, repo, branch, sha)` | whether `sha` is the branch's tip or one of its ancestors, by the compare API |
| `OpenPR(ctx, api, pr)` | opens the pull request, as a draft when `pr.Draft`, and says whether GitHub made a draft. `NoDrafts(err)` says it refused one because the repository can't have drafts |
| `MarkReady(ctx, gql, nodeID)` | takes a draft out of draft, by its GraphQL node ID: GitHub offers this only through GraphQL |
| `Comment(ctx, api, owner, repo, number, body)` | posts a comment; the caller defuses and scans the text |
| `FindPR(ctx, api, owner, repo, branch)` | the open pull request from a branch in the same repo, if any, and whether it is a draft, so a retry adopts one an earlier attempt opened |
| `RequestReview(ctx, api, owner, repo, number, reviewers)` | asks for reviews, as a step of its own that can be retried |
| `Reply(ctx, api, owner, repo, number, commentID, body)` | answers a review thread through the comment that started it |
| `Escalate(...)` | adds the label, assigns the person, takes the draft the agent opened out of draft, then comments. A draft that has been ready before is someone's choice and stays one. Labels, assignees and readying can be done twice harmlessly, but a comment can't, so the comment comes last and only after the label and assignee are on. A retry after a failure never posts it twice. A draft that can't be readied doesn't hold the handoff back: the comment says so. It takes a `Writer`, REST and GraphQL both, and a `Readier`, which mints the client with Contents write only when a draft needs readying |
| `Unlabel(...)` | takes a label off; a label that isn't there isn't an error |
| `BotFor(ctx, asApp, withToken)` | the App's bot login and user ID, for commit authorship |
| `BranchFor(key)` | `agy/` plus the ticket key, made safe for git while keeping its case |

## Text

The text helpers quote text that people or the agent wrote, and make it inert
on GitHub, now and after GitHub copies a title or description into a merge
or squash commit on the default branch.

- `Title` puts the ticket key first.
- `CommitMessage` and `FixMessage` end with `Agy-Task:` and, for fixes,
  `Agy-Round:` trailers.
- `Body` and `Handoff` build the pull request description and the handoff
  comment.

| Threat | Defence |
|---|---|
| a mention pages someone or commands a bot, as `@coderabbitai ignore` would | a zero-width space after every `@` |
| a closing keyword, such as `Fixes #1`, closes an issue on merge | a zero-width space inside the keyword |
| a skip directive, such as `[skip ci]`, switches CI off | its brackets become parentheses; commit messages carry no brackets at all |
| a link or image is injected | quoted text goes in code blocks or spans, with fences longer than any backtick run inside; table cells escape their pipes |
| a malformed key or URL | keys must match a pattern, and only plain https URLs become links |
| a credential in the agent's text | `CheckOutgoing` refuses it before the push; `Handoff` withholds that text |

`FixedReply(sha)` is `Fixed in <sha>.`, the only thing an agent says in a
review thread.

`ReadyNote(head, note)` is the comment that says why a draft went ready at
`head`, tagged with `ReadyMarker(head)`, so a retry finds the note it posted.
The note is defused like every other text the App posts.
`AskCodeRabbit(head)` asks CodeRabbit to review a draft at `head`: the fixed
`@coderabbitai review`, tagged with `AskMarker(head)`, the one command the App
gives a bot. Both markers hold the head only as a full SHA.
