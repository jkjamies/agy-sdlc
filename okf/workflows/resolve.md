---
type: Workflow
title: resolve
description: How review on an agent's pull request becomes a planned fix round or a handoff, covering whose threads count, the cap, failures and the task it writes.
tags: [resolver, review, fix-rounds, cap]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/flow
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T23:06:00Z }
---

# resolve

```sh
agy-worker resolve --repo NAME --pr N [--app ...] [--config ...] [--state ...]
agy-worker run --task <state>/tasks/<repo>-pr<N>-r<seq>.json       # as the worker's user
agy-worker publish --task <state>/tasks/<repo>-pr<N>-r<seq>.json   # as the publisher's
```

`resolve` plans one fix round; it never runs the agent. The
[orchestrator](/workflows/orchestrate.md) plans rounds the same way, through
[flow](/modules/flow.md), and queues them for the worker. It needs the
owner's GitHub login to read the pull request and to hand it off, and the
agent must run as a user that can't read that login. So the round itself is
the two commands after it.

## What it does

1. **Locks the pull request.** One resolver at a time per pull request.
2. **Reads the pull request** as the owner, using one GraphQL query
   ([resolve package](/modules/resolve.md)): the labels, when the cap label
   was last added, whether it has been ready for review before, the reviews,
   the commits, the recent comments and the review threads; then, in a
   query of their own, the head's checks. It records when it first saw the
   head commit, in its own state (`prs/<repo>-<N>.json`). A handoff it
   started there and didn't finish is finished first.
3. **Decides,** as below.
4. **Plans the round, if there is one:**
   - **The task:** a resolve task with ID `<repo>-pr<N>-r<seq>`, where `seq`
     numbers the round over the pull request's whole life, so a later round
     never reuses an earlier one's directories. The same round planned
     again, as after a handoff that pushed nothing, keeps its ID. Each
     planning is issued as a run of its own, so publishing tells the runs
     apart ([task](/modules/task.md)).
   - **Failures:** if this round has already failed 3 times on the same head
     commit, the pull request is handed off instead. A failure leaves nothing
     on GitHub, so without that limit the same failing round would run on
     every trigger.
   - **The label:** comes off if the owner's review just lifted it.
   - **The file:** the task is written to `<state>/tasks/`, and the command
     prints the two commands that finish the round.

## The decision

**Which pull requests:** open, from a branch in the same repo, on an `agy/`
branch, and opened by the agent: by the owner's account, with the agent's
marker in the description ([publish](/workflows/publish.md)). Anything else
is left alone, the owner's own pull requests and any a bot opened among
them.

**When it waits:** while the cap label is on and the owner hasn't reviewed
since it was added, nothing runs. "Run nothing more on it" means exactly that.
A held draft, below, is still asked about, once for each head, so
CodeRabbit's review is there when the owner looks; its threads wait for
them like any others.

**A held draft stays one.** A pull request the publisher pushed a change to
that no CodeRabbit review covers holds it for good, by the publisher's own
record ([publish](/workflows/publish.md)). Then the resolver never makes it
ready, whatever CodeRabbit says or however long it waits, and no handoff
readies it: the owner does, once they have looked. Fix rounds still run on
it after their review, as on any other.

**A draft goes ready once CodeRabbit has had its say.** A new pull request
opens as a draft ([publish](/workflows/publish.md)), and nobody is asked to
review it until then:
- **Threads to fix:** the owner's and CodeRabbit's threads on the draft
  start fix rounds, as below. Each round ran the CodeRabbit CLI clean before
  it was pushed.
- **Reviewed:** CodeRabbit reviewed the head, and nothing is left to fix.
  That takes positive evidence about that very commit:
  - a review of it, which paid plans post;
  - or the head as the newest commit of the recent-review section in the
    summary comment CodeRabbit edits in place, once that summary has stood
    for 2 minutes, so the threads of the review it describes have landed.

  A summary that doesn't name the head, as while a review is in progress or
  after one failed, is no review. Nor is the commit range in its
  rate-limit notice, which names the commits it would have reviewed.
- **Asked:** by default CodeRabbit doesn't review a draft unless asked. So,
  unless the repo config turns CodeRabbit off, for each head of the agent's
  draft the agent asks once, in the owner's
  name, with the fixed comment `@coderabbitai review`, tagged with the head,
  and waits for that review. It records the request in its own state too,
  so it holds once the comment is no longer among the recent ones. A skip
  from before it asked is no review. CodeRabbit didn't act on the request
  when the App's bot made it, live on KodalityWasm #54, which is why the
  agent acts as the owner; that it acts on the owner's is yet to be seen
  live. If it doesn't, the draft goes ready when the wait runs out. Only
  drafts are asked about: once a pull request is ready, its reviewers have
  it, and fix rounds on it aren't.
- **No review in time:** rate-limited, skipped, or nothing about the head,
  for 30 minutes from the later of when the resolver first saw the head and
  when it asked. The first time is its own, since no date on a commit says
  when it was pushed. It goes ready.
- **Its checks:** once nothing else holds it back, a draft waits for the
  head's checks that are still running: its check runs, such as GitHub
  Actions jobs, and its commit statuses, read with the pull request in a
  query of their own. A check the repo config's `ignore_checks` names
  doesn't count, nor does CodeRabbit's own status, whose review it waits
  for as above. An hour from when the resolver first saw the head, it goes
  ready with some still running, and its note names them. A check that
  failed starts a fix round instead, as below. Reading checks takes the App's Checks and
  Commit statuses permissions, read-only. Without them, or with more than
  100 checks, a draft is decided as before, without its checks, and
  `doctor` says which installations lack them.
- **Made a draft again:** a pull request that has been ready before is a
  draft by someone's choice. The resolver doesn't make it ready again,
  though fix rounds still run on it.
- **Going ready:**
  1. checks the note that says why for credentials, before writing anything;
  2. asks the repo config's `reviewers`, if it names any. GitHub won't ask
     the owner to review a pull request in their own name, so the owner
     hears through a notification ([orchestrate](/workflows/orchestrate.md));
  3. posts the note, tagged with the head;
  4. marks it ready, last.

  A failure leaves a draft to try again. Asking twice is harmless, and a
  retry finds the note it already posted, so each head gets one. Acting on
  the review, by asking, promoting, handing off or unlabeling, that keeps
  failing goes to a person, as publishing does; a read that fails is simply
  tried again ([orchestrate](/workflows/orchestrate.md)).
- **Handed off,** at the cap or for any reason below, a draft the agent
  opened goes ready with the handoff, which says why, unless it is held.
  One that can't be readied doesn't hold the handoff back: the comment says
  so.

CodeRabbit is `coderabbitai[bot]` in the App config's `review_bots`, wherever
it is listed. Without it, nobody is asked, and a draft goes ready once
nothing is left to fix.
Only its bot's own comments count, and its summary is its first comment
that starts with the summary marker, so a later reply can't stand in for it.

On the Free plan, CodeRabbit's GitHub app writes only a summary for private
repositories, with no threads. So the review that can find something to fix
is the CLI's, before every push; threads on GitHub come with a paid plan.

**Which threads count.** The thread is unresolved, the agent doesn't have
the last word, and the thread is one of these:
- **The owner's or CodeRabbit's.** Their threads always count.
- **Anyone else's, once it is backed.** Nobody else's comment starts work by
  itself. A thread counts once the owner reacts to its first comment with
  👍 or ❤️, or replies in it. Or, for a teammate, one of the repo config's
  `reviewers`, once CodeRabbit replies in it. Anyone can summon CodeRabbit
  with `@coderabbitai`, so its reply backs a teammate's thread alone. The
  task says how each such thread was backed ([run](/workflows/run.md)).

Within those:
- Before the agent replies, every comment from the owner, a review bot, and
  the person who started a backed thread is something to do.
- After it replies, only a follow-up from the owner reopens the thread.
  CodeRabbit acknowledges fixes by default; if that counted, every
  acknowledgement would buy another round.
- **The agent's own words** are the owner's comments that carry the agent's
  marker: its replies, and its asks, handoffs and ready notes. Anyone can
  type the marker, but only the owner's account posts as the owner, so
  nobody else passes for the agent, and the owner's own comments, without
  the marker, are the owner's review.
- **The agent's replies aren't the owner's review.** GitHub files each reply
  in a thread as a review by its author, the owner. A review made only of
  marked replies is the agent's, so it neither restarts the round count nor
  lifts the label.
- Comments from anyone else are ignored.
- **Each asker's role goes with the task:** the owner, the review bot, a
  teammate, or another reviewer. Whose word comes first is the owner's,
  then CodeRabbit's, then a teammate's, and a matter of taste is the
  owner's to decide ([run](/workflows/run.md)).

**Failing checks start fix rounds.** A check of the head that failed, of
those that count, is taken up as a thread is, in the same round as any
threads, up to 10 a round, the rest waiting for the next if they still
fail. *Why:* the worker's checks run on the Mac, and CI often runs on
Linux, or runs checks the Mac can't.
- **What the agent gets:** each check's name, and what it said of itself:
  a check run's title and summary, then its first 10 annotations, the lines
  its errors point at, or a status's description. It is the CI's text, so
  it is fenced as untrusted ([run](/workflows/run.md)).
- **What it answers:** a verdict on each, as for a thread: `fixed`;
  `invalid`, not this change's doing, such as a flaky test, an outage or a
  failure the base branch has too; or `needs_person`.
- **Once a head:** one comment answers them all, each with its verdict and
  note, tagged with a marker for its name and the head
  ([publish](/workflows/publish.md)), and the publisher records them in
  its own state. A check answered on a head, by either, isn't taken up
  again on it, so one judged not this change's doing doesn't loop. A fix
  pushes a new head, whose checks run again: a check that fails again
  starts another round, which counts toward the cap like any other.
- **What doesn't count:** a check the repo config's `ignore_checks` names,
  and CodeRabbit's own status.
- **Without the App's permission to read checks,** none is read, and none
  starts a round.

**Behind or in conflict.** *Why:* a pull request that can't merge waits on
someone, and it should be clear on whom.
- **In conflict** with its base, it goes to the owner, as a handoff, threads
  or not: the agent never merges or rewrites a branch, and no fix round
  settles a conflict. Once the owner has settled it, their review starts
  the agent again.
- **Behind** its base, where the repository requires branches to be current
  before they merge, and with nothing else to do, the publisher asks GitHub
  to update the branch: GitHub merges the base into it, never rewriting it,
  and only while it is at the head read.
  - **Only where required.** GitHub's `BEHIND` alone doesn't say the
    repository requires it, so the publisher reads that too: a ruleset's
    required status checks with their strict policy, or the branch's classic
    protection. GitHub shows classic protection only with the Administration
    read permission, which the App doesn't ask for, so where classic
    protection alone requires it, the owner updates the branch, as before. A
    base that doesn't require it, or whose rules can't be read, is left as
    it is, with no merge commit it needn't have.
  - **Once a head,** by the publisher's own record. Still behind at that
    head 30 minutes after GitHub took the update, it goes to the owner
    rather than wait for good.
  - **A draft** is a draft to GitHub rather than behind, so it is updated
    once it is ready.
- **When GitHub refuses,** as for a base whose new commits change its
  workflows, which the App may not touch, that is acting that failed: it
  is tried again, and goes to a person once it keeps failing
  ([orchestrate](/workflows/orchestrate.md)).

**The cap:** rounds are the commits with an `Agy-Round:` trailer, counted by
author date, which survives a rebase, unlike the commit date.
- At `max_rounds` rounds since the owner's last review, 3 by default, the pull
  request is handed off.
- A new review from the owner starts the count again, and takes the label
  off if it was on.

**Handoffs:**
- **What happens:** the pull request gets the cap label (`needs-human`), is
  assigned to the owner, and gets a comment tagged with a hidden marker.
- **Posted once:** the marker lets later runs see that the handoff was already
  posted and nothing has happened since. Removing the label alone doesn't
  restart the rounds; only the owner's review does.
- **Finished:** the resolver records a handoff in its own state before it
  starts, since the label it adds stops the resolver from deciding again. A
  handoff cut short, such as by a comment that failed, is finished on the
  next pass, as long as it still applies: the pull request is open and
  labeled, the owner hasn't reviewed since the label went on, and no
  handoff comment from the agent has gone up since. Otherwise its record is
  dropped and the resolver decides afresh, so it never posts twice.
- **A draft** the agent opened goes ready for review with it, unless it is
  held.
- **Other triggers:**
  - a pull request with more than 100 review threads, more than the resolver
    reads, so some could go unseen;
  - a round that fails 3 times;
  - from [publish](/workflows/publish.md), a round that ends `needs_human`,
    or threads or checks that need the owner's decision, or a change that
    went up unreviewed. A thread the agent judged mistaken gets its reason,
    and the work carries on, and so does a check it judged not the change's
    doing. A check left to the owner links to the pull request's checks,
    never to the link the CI gives;
  - from the [orchestrator](/workflows/orchestrate.md), fix rounds or review
    steps that keep failing.

## Configuration

From the App config ([app](/modules/app.md)):
- `owner`, whom the agent acts as, whose threads count and whose review
  restarts the count;
- `review_bots`, such as `coderabbitai[bot]`, whose threads count, and
  CodeRabbit among them the reviewer a draft waits for;
- `max_rounds`, 3 by default and between 1 and 10;
- `cap_label`, `needs-human` by default.

From the repo config ([repoconfig](/modules/repoconfig.md)): `reviewers`,
who are asked when a draft goes ready; `coderabbit_off`, with which the
agent never asks CodeRabbit for a review; and `ignore_checks`, the head's
checks that count for nothing: a draft doesn't wait for them, and they
start no round.

Only a thread that a bot such as CodeRabbit started is resolved, by the
publisher once its fix is pushed ([publish](/workflows/publish.md)). The
rest stay open for the people who started them, and so does any thread the
agent judged mistaken or left to the owner. Branch protection that requires
resolved conversations waits on them.
