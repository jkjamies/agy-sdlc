---
type: Platform-Package
title: notify
description: Telling the owner on their Mac when the agent's work needs them, with a macOS notification whose text reaches osascript as data.
tags: [notifications, macos, owner]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/notify
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-14T22:35:00Z }
---

# notify

`internal/notify` shows the owner a macOS notification. The agent acts on
GitHub in the owner's name, and GitHub doesn't notify people of their own
actions, so without it the owner would hear nothing of the agent's work.
The [orchestrator](/workflows/orchestrate.md) says when.

`Mac.Notify(ctx, subtitle, message)` runs `osascript` from an argv list:

```sh
osascript -e 'on run argv' \
  -e 'display notification (item 3 of argv) with title (item 1 of argv) subtitle (item 2 of argv)' \
  -e 'end run' agy-sdlc "<subtitle>" "<message>"
```

- **The text is data.** It reaches the script as the run handler's
  arguments, never inside the script, so nothing in a ticket or in the
  agent's words is read as AppleScript. The title, `agy-sdlc`, always comes
  first, so no ticket's text is where osascript reads its options.
- **One short line.** Runs of whitespace, control characters and the bidi
  controls that make text read in another order become single spaces. A
  subtitle is cut to 80 characters and a message to 240, ending with an
  ellipsis.
- **Bounded.** One notification gets 10 seconds, with a scrubbed
  environment ([proc](/modules/proc.md)). A failure names what osascript
  said, and holds nothing else back.

macOS shows the notifications as Script Editor's, the app behind
`osascript`. If none appear, notifications for Script Editor are off in
System Settings ([Machine setup](/tooling/machine-setup.md)).
