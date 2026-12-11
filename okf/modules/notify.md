---
type: Package
title: notify
description: Telling the owner via macOS notifications (terminal-notifier/osascript) and Microsoft Teams Workflows Adaptive Card threads, with credential redaction and untrusted text kept out of notifier options.
tags: [notifications, macos, teams, owner]
resource: internal/orchestrator/notify
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-17T03:00:00Z }
verified: { by: human:jkjamies, at: 2026-11-18T15:52:00Z }
---

# notify

`internal/orchestrator/notify` shows the owner a macOS notification. The agent acts on
GitHub in the owner's name, and GitHub doesn't notify people of their own
actions, so without it the owner would hear nothing of the agent's work.
The [orchestrator](/workflows/orchestrate.md) says when.

`Mac.Notify(ctx, notice)` takes a `Notice`: a subtitle, a message, a link
to open on a click, and a group (`<record>` for needs-you/approval/ready-for-review
notices, or `<record>.review` for human PR review progress pings so review updates
never overwrite an unread `needs you` alert), so that a later notice in the same
group replaces the earlier one. It tries two notifiers in turn.

## terminal-notifier, when installed

[terminal-notifier](https://github.com/julienXX/terminal-notifier), from
Homebrew, shows the notice under its own name, and a click opens the link:
the pull request, or the ticket before there is one. It is found on the
PATH, or where Homebrew puts it, since launchd's PATH leaves that out.

```sh
echo "<message>" | terminal-notifier -title agy-sdlc -subtitle "<subtitle>" \
  -group agy-sdlc.<record> -open <link>
```

No text from a ticket reaches its options. *Why:* one of them, `-execute`,
runs a shell command when the notification is clicked.
- `-execute`, and every option but these four, is never passed.
- **The message** goes in through standard input.
- **The subtitle** can't begin as anything but text. terminal-notifier
  reads its arguments as macOS reads settings, so a leading hyphen would
  start an option, and a leading bracket, brace, parenthesis, angle bracket
  or quote a property list. The hyphen becomes a non-breaking one, which
  looks the same, and the others get an invisible word joiner in front.
  osascript gets the subtitle as it is.
- **The link** must be a plain https URL, with a host and no user name, or
  it is left off.
- **The group** is the record's ID, which has a pattern of its own, or it
  is left off.

The first time it runs, it waits for macOS to ask the owner's permission.
A notice that runs out of time there, or fails for any reason, goes through
osascript instead, so none is lost.

## osascript, otherwise

```sh
osascript -e 'on run argv' \
  -e 'display notification (item 3 of argv) with title (item 1 of argv) subtitle (item 2 of argv)' \
  -e 'end run' agy-sdlc "<subtitle>" "<message>"
```

The text reaches the script as the run handler's arguments, never inside
the script, so nothing in a ticket or in the agent's words is read as
AppleScript. The title, `agy-sdlc`, always comes first, so no ticket's text
is where osascript reads its options. macOS files these notices under
Script Editor, so a click only opens Script Editor, and there is no link.

## Both

- **One short line.** Runs of whitespace, control characters and the bidi
  controls that make text read in another order become single spaces. A
  subtitle is cut to 80 characters and a message to 240, ending with an
  ellipsis.
- **Bounded.** Each notifier gets 10 seconds of its own, so the fallback
  keeps its time when terminal-notifier used all of its, as on its first
  run. Each runs with a scrubbed environment ([proc](/modules/proc.md)). A
  failure names what the notifier said, and holds nothing else back.

Whether a notice stays on screen is the owner's choice in **System Settings
→ Notifications**, per notifier: **Persistent** keeps it until dismissed.
Either way it waits in Notification Center
([Machine setup](/tooling/machine-setup.md)).

## Microsoft Teams channel webhook, when configured

`Teams` posts to a Microsoft Teams Workflows incoming webhook URL stored in
`~/.agy-sdlc/secrets/teams-webhook` (mode `0600`) and referenced by
`teams.webhook_file` in `orchestrator.json`:
- `PostThread(ctx, thread)` sends an Adaptive Card v1.4 (`attachments` non-null)
  with the ticket key (and title, when there is one) in the card header, a
  `FactSet` (Ticket, Repo, State, PR), and `Action.OpenUrl` buttons for
  validated `TicketURL`/`PRURL` (`cleanLink` + `secretscan.Found`), opening one
  top-level thread when a ticket is picked up.
- `PostReply(ctx, reply)` sends a plain payload (`attachments` omitted,
  `ticket_key` and HTML-escaped `message` formatting `<b>state</b> — reason ·
  <a href="...">PR #N</a>`) so the channel workflow finds the parent
  thread whose `attachments` contain `ticket_key` and posts a reply on each
  subsequent history event—including `human review:` `Remark` events when a
  pull request becomes ready to merge, receives `changes_requested`, or gets
  new human review feedback (skipping no-op triage/plan steps when no model is
  configured, intermediate approval transitions before the prompt is posted,
  and Teams retry-exhaustion remarks).
- `Teams.Test(ctx)` posts a setup-verification Adaptive Card
  (`"agy-sdlc · A test from setup"`) used by `teams test` and Setup.
- **Safety and redaction:** `safeText` strips control/bidi characters, clips
  fields (`80`/`240` chars), and replaces credential matches with
  `[redacted: <rules>]`; a final whole-payload `secretscan.Found` check refuses
  to POST if any secret survives; `defaultTimeout` is `10s` (configurable via
  `Teams.Timeout`); `CheckTeamsURL` requires `https://` with a host and a path,
  no user or password, and no fragment, refuses redirects, and `scrubURL`
  replaces the webhook URL with `<webhook>` on transport errors so secrets
  never leak into logs or the Setup page.
