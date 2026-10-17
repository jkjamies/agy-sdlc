---
type: Platform-Package
title: page
description: The orchestrator's page on this machine, covering what it shows of the work and the queue, the owner's actions on it, setup, how it looks and works by keyboard and screen reader, how only this machine and only its link open it, and why an action waits for the pass running.
tags: [page, status, actions, local, security]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/page
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T04:36:00Z }
---

# page

`internal/page` is the page `agy-orchestrator serve --page` offers, and
`agy-orchestrator start` opens ([orchestrate](/workflows/orchestrate.md)). It
keeps no state of its own: it reads the [task table](/modules/store.md), the
[queue](/modules/queue.md) and, for what a run left, the worker's outputs,
and hands each action to `serve`.

## What it shows

- **Needs you:** records waiting for approval, and records handed to a
  person, each with why.
- **Working:** every record on its way, with whether its task is running or
  waiting, and its place in line.
- **Open pull requests,** each linked.
- **The queue:** the tasks running, waiting and finished, by name alone, so
  nothing a worker wrote is read ([queue](/modules/queue.md)).
- **Done:** the last 20 records merged, closed or declined.
- **Usage:** what the work used, the last 7 and 30 days by model and by
  repo, and all time, as `agy-orchestrator usage` prints it
  ([usage](/modules/usage.md)).
- **How the passes stand:** when the last ran and for how long, whether one
  runs now, what the last couldn't do, and whether `serve` runs the tasks
  too.
- **Tasks nothing takes:** once tasks have waited 5 minutes with none
  running and no pause, a banner says nothing is taking them, and what to
  do, by what was meant to take them: to start the orchestrator again with
  `--shared-user`, with `start` on macOS and `serve` elsewhere, to start
  the worker of another user, or to read the log. A claim no worker has
  asked after for 2 minutes, as a crashed one leaves, runs nothing
  ([queue](/modules/queue.md)). `serve` looks every 30 seconds, and the
  page reads the queue as it is when shown, so a task taken since hides the
  banner.
- **A record's own page:** its ticket and pull request, its plan, what its
  runs used, and its whole history as a timeline, the newest first. Its
  Runs table gives each counted run: when it finished, the model it ran on,
  by agy's label with its ID beside it and why it got that model, its
  rounds, its input and output, with how much of the output was thinking,
  its cache reads, its reviews and its outcome. A record that isn't merged
  or closed, declined ones and those with no pull request among them, also
  takes a model for its runs: **Use it from the next run** picks one, as
  `model pick` does, and **Let the rules choose** undoes the pick
  ([orchestrate](/workflows/orchestrate.md)).
- **What a record's last run left,** linked from its page once it has a
  counted run, and read from the worker's outputs each time it is asked for
  ([flow](/modules/flow.md)): how the run ended and why, the agent's
  summary, its last round's checks, with the end of a failing one's log, the
  review's findings, and the patch, whose added, removed and header lines
  show in their own colors, with where the log and the whole patch are. Each
  part is cut to a size: a log to its last 16 KiB and the patch to its first
  256 KiB, each at a line's end, the findings to 100, and a reason, summary
  or finding to 2,000 characters. A part that looks like it holds a
  credential is withheld whole, a log's end too: a private key spans lines,
  and its lines alone don't look like one. What the result names but the
  outputs don't hold, such as a log a worker of its own user didn't hand
  over, is listed. While the record's task is running again, the view says a
  part may be the new run's. For a record pruned some days after it
  finished, the view says its files were cleared
  ([orchestrate](/workflows/orchestrate.md)). `agy-orchestrator show ID`
  prints the same.

The page refreshes itself every 30 seconds, with no script. An action leads
back to the page with what came of it, so reloading shows the page rather
than doing the action again. A setup action that fails shows setup again,
with the reason in a banner where the action was.

## How it looks

- **One column under a bar.** The bar holds the heartbeat, how the passes
  stand, the views, Work and Setup, and Pause or Resume. Below it come a
  count of what needs the owner, works, is open and waits, then the
  sections by urgency, with Needs you in a panel of its own.
- **A record is a row:** its ticket, title, repo and why it is where it
  is, its state as a word in a pill, with a color and an icon beside it,
  when it changed, and its links and actions.
- **Dark first,** with a light theme where the system asks for one
  (`prefers-color-scheme`). The system's own fonts, and icons and a logo
  drawn as inline SVG from a sprite in the page, so nothing is loaded from
  anywhere.
- **Motion is CSS alone,** a pulse on the heartbeat and a spinner on a
  running task, and stops where the system asks for reduced motion.
- **By keyboard and screen reader:**
  - a skip link past the bar, and a `main` landmark;
  - the current view marked `aria-current`;
  - every field with its label and its help text tied to it
    (`aria-describedby`);
  - focus that shows;
  - every state said in words as well as color, so the icons are
    decoration, hidden from screen readers;
  - a link that opens elsewhere says so.
- **A field says when what is typed can't be right,** such as a Jira site
  that isn't https, with CSS alone (`:user-invalid`), before anything is
  sent. The page checks it again when it is.

*Why no script, and no style attribute:* the policy lets in the page's own
stylesheet by its hash, and nothing else, so a style attribute would be
refused as surely as a script. Tests render every template and check each
for a script, an event handler, a style attribute, and a link anywhere but
on the page, the page's own paths or https, and every field for its label.

## What the owner can do on it

| Action | What it does | When it applies |
|---|---|---|
| Approve the plan | what `approve` and a `/approve` comment do, offered once the request is on the ticket, and not once approved here. It approves the plan the page showed alone: a ticket planned again since has a request the owner hasn't seen, and is refused | between passes |
| Retry | what `retry` does, offered for a record waiting for a person or declined, before a pull request | between passes |
| Cancel its task | what `cancel` does, offered for a record whose task is queued or running: a new one, or a fix round. One still waiting leaves the queue, and a running one stops within seconds. Either way the record then waits for the owner, not counted as a failure, and a fix round's pull request goes to them, as a handoff, so the round isn't planned straight back | between passes |
| Pause | no pass runs, and no task starts, until Resume, across restarts; a pass or a task running finishes | at once |
| Resume | lifts the pause, and starts a pass within a minute | at once |

*Why approve and retry wait for the pass running:* both change a record,
which a pass may be changing too. `serve` runs them between passes, never
during one, and the page waits five seconds for that. Past five seconds it
says the action applies when the pass ends, and its record shows it then.
The CLI's `retry`, `approve`, `model pick` and `cancel` take the same way while the
orchestrator runs: each writes a request into its own state, in
`requests/`, which only the owner can use, and `serve` takes it up through
these same actions, between passes, and answers beside it, for the CLI to
print. A request waits up to 80 seconds for a pass running then to end,
where the page's action waits 5, since the CLI shows nothing else, and the
CLI waits 90 for the answer. A request is a small regular file of one of those kinds, or it is
refused.
What the orchestrator refuses, such as a retry of a published record, the
page says, and changes nothing. A record's history says its approval was
the owner's, on this machine. While the work is paused, the page says a
retried or approved record starts once it resumes; and once `serve` is
stopping, nothing would apply an action, so the page takes none. An action
already waiting as `serve` stops either runs, and the page gives its
answer, or is given up, and then never runs: the two are settled once, so
the page never says nothing was done of one that ran.

## Setup

The setup page, `/<key>/setup`, does what the setup commands do, through
the same code, so a machine sets up from either one, `init` and `start`
aside: the configs, the login and the token files in `~/.agy-sdlc`, and
agy's rules ([Running it](/tooling/operations.md)). It keeps nothing of its
own but a GitHub login under way.

| Part | What it shows | What it does |
|---|---|---|
| GitHub | whose login it is, when its token renews and when it ends, and whether it is the App config's owner | a login through the device flow, as `login` does: the page shows the code and where to enter it, and follows the login until it is saved, under the renewal lock ([githubauth](/modules/githubauth.md)). A login that isn't the owner's is refused, and the owner's kept: the orchestrator acts only as the owner. **The App's settings**, its client ID, owner and commit author, saves them as `app set` does |
| Jira | the site, email, projects and cloud ID, and whether a token is kept: a kept token shows as saved, with **Replace the token** opening a box for a new one, and with none kept the box is there to fill. Projects are one a line: `KEY=repo` for a project of one repo, `KEY=repo,repo` for one of several, and `KEY/Component=repo` mapping a component to one of its repos ([tickets](/modules/tickets.md)), saved as an object for each project and written back the same way | **Test** asks Jira who the token is, as `doctor` does, through Atlassian's gateway for a token with scopes, which needs the cloud ID ([tickets](/modules/tickets.md)), and shows setup again with what was typed, but the token, and a cloud ID only if it is one, so a token pasted into that box by mistake doesn't come back in the page; **Test and save** saves only what Jira takes, and only once the config is one `serve` takes: it writes the token to its file, mode 600, and then switches the config, under one lock that everything in `serve` reading the two holds too, so none pairs one site with another's token. The site is kept as https and its host. A token left blank keeps the one saved, for the site, email and cloud ID it was saved for alone: the saved token goes nowhere else. With a cloud ID, the site is asked first, with no credential, which cloud ID is its own, and another site's is refused before the token goes anywhere; a site that can't say is trusted as the passes trust it, and the answer says so. A refusal says what to check: the cloud ID and the token's scopes, or, without a cloud ID, that a token with scopes needs one. Once Jira is set up, **Stop taking Jira tickets** turns it off, as `jira off` does, and **Take Jira tickets** on: off, it takes no new tickets, those it took go on to the end, and every setting and the token stay as saved |
| Agent models | how a ticket's model is chosen: the default, with the built-in one when none is set, and the rules, one a line | **Save** sets both, as `model set` does: each rule is a kind, a risk or both, which may name a repo, then `=` and the model, the first that fits winning, and a refused save shows setup again with what was typed, and why. **The models agy lists** asks agy what it can run, as `model list` does, on a page of its own |
| Repos | each repo config's checks and reviewers, the checks of its pull requests a draft doesn't wait for, whether its setup and checks are sandboxed, whether its GitHub issues are tickets, whether CodeRabbit reviews its changes, and which Jira projects' tickets are its work, marked off while Jira is, and a repo whose GitHub issues are tickets but whose config is gone | **Take its GitHub issues**, for a config whose repository is on GitHub, or **Stop taking its GitHub issues**, as `repo issues` does: GitHub's alone, since Jira's are Jira's. Stopping keeps the repo, off, so the issues it took go on to the end, but for a repo whose config is gone, which goes. **Turn CodeRabbit off**, or **on**, as `repo coderabbit` does, for a repo whose config can be read: off, its changes go up unreviewed, as drafts for the owner ([repoconfig](/modules/repoconfig.md)). **Edit its config** opens it in the editor |
| The App's repositories | each repository the App is installed on that the owner can reach, asking GitHub as them, with the repo config that names it | for one no config names, **Add it** writes a first config to the repo configs' folder, `~/.agy-sdlc/repos` unless `--config` names another, as `repo add` does: setup and checks for the toolchain its files show, the usual instruction files and protected paths, under a name a config may have and none has yet |
| Notifications | whether they are on | a test notification, so macOS asks its permission before a notice that matters; one that doesn't go says what to allow: terminal-notifier, or Script Editor where it isn't installed, under System Settings, Notifications |
| agy's rules | the rules agy needs that its settings lack: to write in the work root, and to run the checks a repo config lets it run | **Add them**, as `agy-rules --write` does: they join `permissions.allow`, and everything else in the file stays, with the file as it was kept beside it |
| The config files | a link to edit each: the orchestrator config, the App config and each repo config | an editor of the file's JSON, which saves an edit once what reads the file would load it, as `edit` does, with the browser's CRLF line ends saved as LF, as the CLI writes them, and shows a refused one again as typed, with why. Jira's site, email, cloud ID and token file change only through the Jira form, which tests the token with them. A file holding what looks like a credential isn't shown, and an edit holding one isn't saved: a secret goes in a file of its own, which the config names |
| Checks | | every check `doctor` makes, with how to fix what fails |
| Restart or stop | | **Restart**, under launchd alone, once the configs are ones `serve` would start with, stops the orchestrator for launchd to start again, so a setting changed by hand takes effect. **Stop**, always, ends it, as `stop` does, so the terminal is needed only to start it: under launchd it removes the job's file first, so it doesn't start at the next login, then ends `serve` with exit code 0, which launchd doesn't start again ([launchd](/modules/launchd.md)); elsewhere it ends `serve` as Ctrl-C does. A file that won't go keeps the orchestrator running, to say so. Either way the page goes with it, and its answer leads nowhere |

- **Saving changes the config the way the owner would,** key by key, one
  save at a time: every other setting is kept, a link to the config stays
  a link, and a result `serve` wouldn't take is refused with the file left
  as it was. A config with no ticket source is one it takes: `serve` runs,
  and the page with it, until one is added.
- **What the page saves takes effect on the next pass:** the login, which
  each pass reads, and Jira and the repos whose issues are tickets, since
  the sources are read from the config on each pass
  ([orchestrate](/workflows/orchestrate.md)). Other settings, changed by
  hand, wait for the orchestrator to start again. Under launchd the page
  restarts it: `serve` exits 75, which launchd starts again
  ([launchd](/modules/launchd.md)), and the page comes back at a new link.
  A task the orchestrator runs itself, with `--shared-user`, stops then,
  and starts over after, as it does at a stop. Elsewhere the page says to
  start it again.
- **A slow answer gets its time:** every check, the App's repositories and
  a login's start may ask the network for a while, so they get 2½ minutes,
  past the page's usual 30 seconds.
- **A Jira token is never shown back:** a kept one shows only as saved,
  the box for a new one is empty each time, a cloud ID's box is refilled
  only with a cloud ID, and an answer that quotes Jira's refusal holds no
  token.
- **The code a login shows comes with the warning `login` gives:** enter
  only a code this page shows you, since whoever gets you to enter theirs
  gets your access.

## Only this machine, and only its link

- **On a loopback address alone,** such as `127.0.0.1:8249`. A name, even
  `localhost`, is refused, since it could resolve elsewhere.
- **Its key in every path:** `http://127.0.0.1:8249/<key>/`. The key is 32
  random bytes, made afresh each time `serve` starts and kept nowhere but
  in its link: `page.url` in the orchestrator's state, mode 600, written
  as the page starts and removed when it stops. A path without the key, or
  with another, is not found. The key is compared in constant time.
- **A key dies with its run.** While `serve` is down, any user of this Mac
  can take its port, and an open tab, refreshing, sends that program the
  link. So no key outlives the run that made it, and `agy-orchestrator
  page` uses the link only while `serve` holds the orchestrator's lock,
  and the port with it: otherwise it removes the link, unsent.
- **Port 80 is refused:** browsers leave it out of the address they send,
  which the page checks.
- **Its own address alone, as the Host:** a site whose name a rebinding DNS
  points at `127.0.0.1` reaches the port but gets nothing. The page sets no
  cookies, so there are none for another port of this machine to be sent.
- **Actions are POSTs from the page itself:** a GET is refused, and so is a
  POST whose `Origin` is another, or whose `Sec-Fetch-Site` says it came
  from another site. A form takes 4 KiB at most, and a record's ID must be
  one a record can have.
- **Every answer** forbids scripts, frames, plugins and other origins
  (`Content-Security-Policy: default-src 'none'`, with the page's one style
  let in by its hash), sends a referrer to its own origin alone
  (`Referrer-Policy: same-origin`), so the key never leaves in a `Referer`,
  and is never cached. No referrer at all would refuse every action: under
  `no-referrer` a browser sends a form's POST with `Origin: null`, even to
  the page itself. The header alone sets it, and no page's HTML has a
  `<meta name="referrer">`, which a browser takes in the header's place.
- **The link never goes on a command line,** where every user's `ps` would
  show it: `agy-orchestrator page` and `start` hand it to `osascript` on its
  standard input ([launchd](/modules/launchd.md)).

## What a ticket says stays text

Titles, reasons, plans, what a run left and errors can say anything a
ticket, a model or the agent wrote. `html/template` escapes all of it; format characters that
could reorder it on screen, such as a right-to-left override, are dropped
with control characters; and only an `https` URL with no credentials in it
becomes a link, opened with no referrer. Tests plant each.
