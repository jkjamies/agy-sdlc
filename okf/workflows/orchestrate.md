---
type: Workflow
title: orchestrate
description: How the orchestrator moves a ticket to a merged pull request, a durable state machine over the task table that finds tickets, hands tasks to the worker, publishes, links and runs review rounds.
tags: [orchestrator, state-machine, tickets, queue]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/orchestrator
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T02:16:00Z }
---

# orchestrate

```sh
agy-orchestrator init               # make the folders and first configs, keeping what is there
agy-orchestrator doctor             # check this machine is ready, and say how to fix what isn't
agy-orchestrator start              # serve under launchd, with the page, and open it; on a Mac
agy-orchestrator stop               # stop it, and keep it from starting at login
agy-orchestrator page               # open the page: what is running, what waits on you
agy-orchestrator pause | resume     # hold every pass and task, or let them go again
agy-orchestrator tick               # one pass
agy-orchestrator serve [--every 2m] # a pass every interval, until stopped
agy-orchestrator serve --shared-user # the same, running the tasks too, on a single-user Mac
agy-orchestrator serve --page 127.0.0.1:8249 # the same, with the page
agy-orchestrator list               # the task table
agy-orchestrator retry --id KW-12   # start a stopped record over
agy-orchestrator approve --id KW-12 # approve a plan, as /approve would
agy-orchestrator login              # log in to GitHub as yourself, through the App
agy-orchestrator whoami             # whose the GitHub login is
agy-orchestrator logout             # forget the GitHub login here
agy-worker serve [--queue DIR]      # the worker side, as a program of its own
```

The orchestrator decides when work starts and moves it along. It holds the
owner's GitHub login and acts on GitHub in their name. The worker runs the
agent-written code, taking tasks from the queue. Where it runs is up to the
machine ([Machine setup](/tooling/machine-setup.md)):
- **as a user that can't read the login,** `agent-runner`, reaching the
  queue through a socket `serve --worker-socket` offers it;
- **in the orchestrator,** on a single-user Mac, with `serve --shared-user`.
  Only then does the orchestrator run agent-written code.

## A pass

Each `tick` does three things, and a failure in one record doesn't stop the
others:

1. **Intake.** Every [ticket source](/modules/tickets.md) lists what
   qualifies now: open, or on Jira in any status outside the Done category,
   assigned to the owner, and labeled `AGY`, matched without regard to case.
   A ticket without a record gets one, in state
   `found`. Records are keyed by the ticket (a Jira key as it is, or a GitHub
   issue's owner, repo and number), so a ticket never starts twice.
2. **Results.** Each report the worker left in the [queue](/modules/queue.md)
   moves its record on, and is then removed. A report moves only the record
   waiting for that very task, `queued` for a new task or `fixing` for a fix
   round, and only once. A report that is stale, forged, unreadable or for a
   record that isn't waiting moves nothing.
3. **Steps.** Every record that isn't finished takes at most one step.
   Steps that call a model go last, so a slow or hung model holds nothing
   else up, and once one model call fails, the records still waiting for a
   model wait for the next pass.

Each step is saved before the next begins, so a restart, or a pass that
stops halfway, resumes where it was.

**When passes run:** `serve` runs one every interval, two minutes by
default. With `webhooks` in the config it also listens, and a signed event
from GitHub or Jira starts a pass sooner: 5 seconds after it, and no sooner
than 30 seconds after the last ([intake](/modules/intake.md)). Polling goes
on either way, so a lost event only means a later pass. When `serve` runs
the tasks itself, a report from its worker starts a pass sooner the same
way, to collect it, as do Resume, Retry and Approve on the page.

**Pausing:** `pause`, or Pause on the page, holds everything: no pass runs,
`tick` included, and no task starts, whichever worker would take it
([queue](/modules/queue.md)). A pass or a task running finishes, and the
report waits. `resume` lets it all go again. The pause lasts across
restarts.

## The page

`serve --page` offers a page on a loopback address, and `start` runs `serve`
with it under launchd and opens it ([page](/modules/page.md),
[launchd](/modules/launchd.md)). It shows what waits on the owner, what is
working and queued, the open pull requests, what is done, and each
record's history. The owner can approve a plan, retry a record, pick its
model, cancel its task, and pause or resume there.
- **Retry, approve, a model's pick and a cancel run between passes,** never
  during one, since a pass may be changing the same record. They do what
  the commands do, which while `serve` runs go to it as requests it takes
  up the same way ([page](/modules/page.md)).
- **Only this machine, and only its link,** open it: its key is in every
  path, it answers to its own address alone, and its actions are POSTs from
  the page itself ([Security](/standards/security.md)).
- **It keeps no state:** it reads the task table and the queue.
- **Setup is on it too:** the GitHub login through the device flow, Jira
  with a test before anything is saved, which repos' issues are tickets,
  the App's repositories, a test notification and every `doctor` check.
  What it saves takes effect on the next pass. A setting changed by hand
  waits for the orchestrator to start again, which the page does itself
  under launchd.

**The ticket sources are read from the config on every pass,** with Jira's
token file, so a change to them, the page's or by hand, holds from the
next pass. A config that can't be read leaves them as they were, and the
pass says so.

**A source that is off takes no new tickets,** a repo's GitHub issues with
`"off": true` in its `github` entry, or Jira with `"off": true` in `jira`.
It is still built each pass, and serves the tickets it took: a record finds
its source by name to read its ticket again, comment and link its pull
request, so those go on to the end, where a source taken out would leave
each failing on every pass. One that can't be built while off goes unsaid.

## Two rules for running unattended

**Nothing the worker writes is a fact about a record.** The worker runs
agent-written code, so its reports, results and patches are claims, in its
own process or the orchestrator's. A report can move only the record waiting
for it, and [publishing](/workflows/publish.md) re-checks the rest. The
orchestrator keeps its own records apart from the worker's outputs.

**Every step that can fail has a limit, after which a person takes over:**

| What fails | Limit | Then |
|---|---|---|
| a new task's run, including a task lost from the queue | `max_attempts`, 3 | a note on the ticket, `waiting` |
| each run's fix rounds, tokens, CodeRabbit reviews and wall-clock time, which the worker enforces, with a limit on each step of the run as well ([run](/workflows/run.md)); a run tried again starts afresh | the repo config's `budget` | `needs_human`: a note on the ticket, or a fix round's handoff on the pull request, `waiting` |
| a ticket's tokens and CodeRabbit reviews over all its runs, as each run's result reports them, checked before every run the orchestrator queues. A run stopped before it reported, as when `serve` stops, reports nothing, so its spend isn't counted. Each result counts once, cut to what a run can spend: twice its token budget, and its reviews. One that says it finished more than an hour from now counts nothing, since counting it would leave every later one uncounted. The owner's review that lifts the cap label, or `retry`, starts the count again | the repo config's `spend`: 10,000,000 tokens and 15 reviews | a note on the ticket, or a handoff on the pull request, `waiting` |
| a fix round, counted on one pull request head, whether or not the worker left a result | 3 | the pull request is handed off, `waiting` |
| triage or planning, in a row | 3 | a note, `waiting` |
| posting the request for approval | 5 | a note, `waiting` |
| reading the ticket or its comments while it waits for approval, in a row | 10 | a note, `waiting` |
| edits to the ticket while it waits for approval, each triaged and planned again | 5 | a note, `waiting` |
| publishing, in a row. A pull request it opened before a later step failed is the record's from then on, so a handoff goes on it, and `retry`, which would start the ticket over beside it, is refused | 10, since GitHub's outages are usually short | a note, or a handoff on the pull request, `waiting` |
| acting on a published pull request's review on GitHub, such as making a draft ready, in a row; a read that fails is retried without counting | 10 | the pull request is handed off, `waiting` |
| reading a published pull request, its state or its review, failing on every pass with none that worked between, as no outage lasts | 24 hours | the pull request is handed off with the last error, `waiting` |
| posting one message | 5 | dropped, with the reason in the record's history |
| linking the pull request on the ticket | 5 | left unlinked; GitHub links it through `Closes` anyway |

**The ticket hears when its work starts:** a comment that the agent picked
it up and that its pull request will be linked there, posted as the task is
first queued, and again, saying so, when the owner's retry starts it over.
A run queued again after a failure says nothing new. A note still waiting
to be posted, such as why a run stopped, is kept, and this comment isn't
posted then: a record holds one note. `"picked_up": false` in the config
turns it off.

**Messages never hold the work back.** A note for the ticket or a handoff for
the pull request is saved with the record, which moves on at once, and is
posted on this pass or a later one. A crash between posting and saving can
post a message twice, and a record that can't be saved posts it again on
each pass until it can be, but neither loses it. Every message is defused,
scanned for credentials and clipped to fit the comment limits
([publish package](/modules/publish.md)).

## Telling the owner

The agent acts on GitHub in the owner's name, and GitHub doesn't notify
people of their own actions. So the owner would hear nothing of a pull
request going ready, or of one handed back to them. On a Mac, the
orchestrator shows a notification ([notify](/modules/notify.md)) when:
- a record comes to `waiting`, for any reason: "KW-12 needs you", and the
  reason. That includes a change that went up unreviewed, as a draft for
  the owner, and the reason says why no review covers it. *Why:* a CLI
  that broke would otherwise make every pull request unreviewed, unseen;
- a record comes to `approval`: "KW-12 waits for your approval";
- a draft goes ready for review: "KW-12 is ready for review", and why;
- tasks have waited 5 minutes in the queue with none running and no pause:
  "Nothing is taking tasks", and what to do, by what was meant to take
  them ([page](/modules/page.md)). It goes out once a stretch, which a task
  taken, a pause or an empty queue ends. It names no ticket and opens
  nothing when clicked, since the page's link holds its key.

A record's notice goes out once, as the record changes, named by the
ticket's key. With terminal-notifier installed, a click opens the pull
request, or the ticket before there is one, and a later notice about the
same ticket replaces the earlier one. One that can't be shown is reported
with the pass's errors and holds nothing back. They are on by default on
macOS, and `"notify": false` in the config turns them off. Elsewhere there
are none.

## The states

| State | What happens next |
|---|---|
| `found` | The ticket is read again, and must still qualify, then triaged. Triage can decline it with a note on the ticket (`declined`). A ticket that names no single repo of its project goes to `waiting` instead, with a note saying how to name one ([tickets](/modules/tickets.md)) |
| `triaged` | A plan is written, when a planner is configured |
| `planned` | Work that needs the owner's approval moves to `approval`, and the request goes on the ticket; anything else becomes a [task](/modules/task.md) in the queue (`queued`) |
| `approval` | Each pass reads the ticket again. One that stops qualifying is `closed`; an edit, or a move to another repo, sends it back to `found`, to be triaged and planned again. Once the owner approves, the task is queued |
| `queued` | The worker runs it. A task that left the queue without a result is queued again, within its limit |
| `verified` | The change is [published](/workflows/publish.md): the pull request opens, and is linked on the ticket |
| `published` | Each pass reads the pull request. Merged or closed ends the record; review that [resolve](/workflows/resolve.md) plans a round for becomes a fix task (`fixing`). CodeRabbit is asked to review each head of a draft, which goes ready for review once CodeRabbit has had its say, and the repository's reviewers are asked; the record's history says both, and the owner is told |
| `fixing` | The worker runs the fix round, which is then published like the first change. A fix round lost from the queue counts as a failed one. One whose branch moved while it ran, as when someone pushed to it or updated it, goes back to `published`, so the pull request is read again: the round is planned again on its head as it is now, or, where the branch was deleted, GitHub has closed the pull request, and the record closes with it. It isn't counted as a failure, and the ticket's spend cap still bounds its runs |
| `waiting` | A person has it. With a pull request, the owner's next review starts a round again; without one, only `retry` restarts it, except a ticket that waits only for its repo to be named, which the pass that finds it named sends back to `found` |
| `merged`, `closed`, `declined` | Finished. The record stays, so the ticket never starts again |

Worker outcomes:

| Outcome | A new task | A fix round |
|---|---|---|
| `ready_for_pr` | `verified` | `verified` |
| `unreviewed` | `verified`, then published as a draft for the owner: `waiting`, and the owner is told why no review covers it | `verified`, so publishing pushes the fix and hands the pull request to the owner, a draft kept one |
| `needs_human` | a note on the ticket, then `waiting` | `verified`, so publishing hands the pull request to the owner with the agent's notes |
| `failed` | queued again, up to `max_attempts` (3), then a note and `waiting` | counted on the pull request's head, then `published` to plan the round again; the third failure hands the pull request off |
| `cancelled` | `waiting`, not counted as a failure: the owner cancelled it, before it ran or while it ran ([queue](/modules/queue.md)) | the pull request is handed to the owner, saying they cancelled the round, so it isn't planned straight back: their review starts it again |

*Why `retry` is explicit:* a ticket's update time can't tell the owner's
edit from the agent's own comment, so restarting on a change could loop.
A ticket waiting for its repo to be named is the one exception: whether it
names one is decided by its labels and components, which the agent's own
note doesn't change, so going on when it does can't loop. Its note goes
once, and the owner is told once, as for any record that comes to
`waiting`.

## The worker side

The [worker](/modules/worker.md) takes the oldest task, runs it exactly as
[run](/workflows/run.md) does, behind the same locks, and reports the
outcome. Before its first claim, it puts back any task a previous worker
claimed but never finished. An interrupted task goes back the same way.
`agy-worker serve` runs it behind the same credential guard as `run`.

**In the orchestrator,** with `serve --shared-user`:
- **The warning:** the orchestrator holds the login, so it has no guard to
  pass. The flag is its opt-in, and it warns at every start, naming the
  credential the checks can read.
- **Where tasks run:** the worker's state root is `--outputs`, where the
  passes read results. Its checkouts go in `--work`, `~/.agy-sdlc/work` by
  default, the one place agy may write. So a work root that is, holds or
  sits inside the orchestrator's state, the queue or the repo configs is
  refused, as is one that holds the orchestrator's config, the App config
  or the login, with paths compared by what they name
  ([Security](/standards/security.md)). `--sandbox` and `--keep-checkout`
  are as the worker's, and those three are refused without
  `--shared-user`.
- **One worker at a time:** it takes the `worker` lock that
  `agy-worker serve` takes, so with the default directories the two refuse
  each other. `--worker-socket` is refused beside it.
- **Passes and tasks:** each pass wakes the worker, so a task it queued
  starts at once, and each report starts a pass sooner, to collect it. The
  worker's lines go to the same log as the passes', marked `worker:`, each
  on one line with every control character dropped, line breaks too, since
  a task's reason can quote the agent.
- **Stopping:** a worker whose queue keeps failing stops `serve`, which
  exits 1. Stopping `serve` stops the task it is running, whether by
  Ctrl-C, SIGTERM, the page's **Stop** or closing its terminal, unless
  nohup keeps it running then. The task's programs are killed, and it goes
  back to the queue to start over. A crash ends `serve` without that, and
  leaves the task's programs running.
- **A task can't run forever:** one claimed 3 times without a report is
  reported failed by the queue, which counts as one of its attempts. Stops
  count too, since a check runs as the owner and could stop `serve` itself,
  every time.

## What it holds

| Thing | Where |
|---|---|
| The task table | `~/.agy-sdlc/orchestrator/table/`, one [record](/modules/store.md) per ticket, with every state change and its reason |
| The owner's GitHub login | `~/.agy-sdlc/secrets/github-user.json`, from `login` ([githubauth](/modules/githubauth.md)) |
| Its publish records and planned rounds | `~/.agy-sdlc/orchestrator/published/` and `tasks/`, the orchestrator's own state (`--state`) |
| The worker's results | `~/.agy-sdlc/state/`, read and never trusted (`--outputs`); with `--shared-user`, its own worker's state root |
| Checkouts, with `--shared-user` | `~/.agy-sdlc/work/` (`--work`) |
| The queue | `~/.agy-sdlc/queue/`, holding `pending/`, `claimed/` and `done/` |
| Its config | `~/.agy-sdlc/orchestrator.json` ([Machine setup](/tooling/machine-setup.md)) |
| Locks | `orchestrator`, so only one runs; with `--shared-user`, the worker's as well, under `--outputs` |
| The page's link | `~/.agy-sdlc/orchestrator/page.url`, mode 600, while the page is up, with a key made afresh each run |
| The pause | `~/.agy-sdlc/queue/paused`, while there is one |
| Under launchd | `~/Library/LaunchAgents/agy-sdlc.orchestrator.plist`, and its log, `~/.agy-sdlc/logs/orchestrator.log` |

## Pruning

Once a day, a pass clears the files of records that finished, merged,
closed or declined, `prune_days` ago, 14 when the config doesn't say, and 0
for never ([flow](/modules/flow.md)). That is each of their tasks' state
and outputs, the publisher's records and planned rounds, and the pull
request's resolver record. The record stays, marked pruned, so a finished
ticket never starts again, and its history, its runs' figures and its
usage total stay with it ([usage](/modules/usage.md)). A record with a
note or handoff still to send waits until it is sent, since sending it may
need what pruning clears, and each is marked as the table holds it, not as
the pass does. *Why:* a run's
outputs, its git directory among them, are kept for publishing and the
page, and a finished record's would otherwise stay for good. The worker
clears the checkouts crashed runs left as it starts
([worker](/modules/worker.md)).

## Choosing the model

The orchestrator picks the model agy runs each task on, as it queues the
task, and the task carries it to the worker. The most specific choice wins:
1. **The owner's pick for the ticket,** on its page or with `model pick ID
   MODEL`. Every run of the ticket from the next one uses it, fix rounds
   too, until they pick another, or `auto` lets the rules choose again.
2. **The first rule its triage fits,** from `agent_model.rules` in the
   orchestrator config: a kind, a risk or both, which a rule may narrow to
   one repo, such as `feature high = gemini-4-argon` or `docs
   repo:kodalitywasm = gemini-3.8-flash-low`. Without triage, no rule fits.
3. **The repo config's `model`** ([repoconfig](/modules/repoconfig.md)).
4. **`agent_model.default`.**
5. **The built-in `gemini-3.8-flash-high`.**

`model set` and the page's Agent models form change the default and the
rules, and `model list`, like the page's models list, shows what agy can
run, by asking it ([agy](/modules/agy.md)). The config is read as each task
is queued, so a change holds from the next one, with no restart, and a
config that can't be read holds the task back for a pass, as a repo
config does. Each run on a record's page says why it got its model.
*Why:* the owner runs a fast model and a strong one, and the choice should
follow the work and be easy to change, not sit in one fixed setting.

A ticket can talk triage into any kind and risk ([triage](/modules/triage.md)),
and so into a rule's model. So a rule chooses cost and quality, never
safety: the checks, the review and the ticket's spend cap hold whichever
model runs.

## Triage, plans and approval

With `models` in the config, [triage](/modules/triage.md) judges each ticket
on the fast model: whether it is workable, its kind and risk, and a reason.
Planning then writes a short plan on the strong model.
- **Without `models`:** every ticket is taken as workable and goes to the
  agent as written.
- **A declined ticket** gets a note saying why.
- **The plan** goes to the agent with the task, fenced as a suggestion
  ([run](/workflows/run.md)).

**Approval.** Work that needs approval waits in `approval`, after a request
on the ticket that quotes the plan.
- **What is approved is what runs.** The request quotes the whole plan, and
  the agent gets exactly that plan. A plan that can't be shown whole, because
  it is too long or looks like it holds a credential, is dropped, the request
  says so, and the agent works from the ticket alone. Every pass reads the
  ticket again, and an edit plans again and asks again, so the ticket that
  runs is the one the owner last saw.
- **What counts:** a new comment from the owner that says `/approve` and
  nothing else, made after the request by the ticket system's own clock. A
  quote of it, an example in code, a comment someone else edited, and on
  GitHub any edited comment or one an app posted for the owner, don't count
  ([tickets](/modules/tickets.md)). An approval never carries over to a later
  request.
- **At the command line:** `agy-orchestrator approve --id KW-12` approves
  the plan in the posted request: at once with the orchestrator stopped,
  or, while it runs, as a request it takes up between passes, like the
  page's buttons. The next pass makes the same checks first.
- **What needs it:** with models configured, everything does.
  `approval.skip` lists kind and risk pairs, such as `docs:low`, that go
  ahead unasked, and is empty unless set. *Why:* the kind and risk come from
  a model that reads the ticket, and a ticket can talk it into any of them,
  so each entry trusts whoever can write the tickets.
- **Turning it on or off:** `approval.required`. It defaults to on with
  models and off without them; on without models, everything waits, since
  there is no kind or risk to skip on.
