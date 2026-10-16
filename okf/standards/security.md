---
type: Standard
title: Security
description: The threat model and the rules that answer it, covering untrusted text, the agent's reach, protected paths, git, credentials, identities, writes to GitHub, and the risks that remain.
tags: [security, threat-model, trust-boundaries]
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-16T01:00:00Z }
---

# Security

The framework runs an AI agent on text written by other people, then runs
code that agent wrote, then acts on GitHub in its owner's name. Every rule
here exists because one of those steps can be turned against the next.

## The threat model

**Untrusted inputs:** ticket titles and bodies, pull request titles and
descriptions, review comments, the agent's own reports and everything it
writes, and, as seen from [publish](/workflows/publish.md), everything
[run](/workflows/run.md) wrote. The repo's checks run agent-written code, so
`run`'s outputs are only as trustworthy as that code.

**What an attacker wants:** a prompt injected into a ticket or a review
comment, or code planted by an earlier round, could aim to

- change a protected path: CI, CodeRabbit's config, CODEOWNERS, or an agent's
  settings and hooks, which run on a developer's machine;
- leak a credential through the patch, the review upload or the pull request
  text;
- tamper with the review, or with what ships after it;
- make the agent act on GitHub as the owner: page people, command
  CodeRabbit, close issues, skip CI, or overwrite a branch;
- leave instructions for the agent's later rounds.

## The rules

### Untrusted text stays data

- In prompts it sits inside a [fence](/orientation/glossary.md) whose random
  marker it can't predict, and any copy of the marker is stripped from it. The
  brief labels it as a description, not instructions.
- It is never passed to a shell. Every process starts from an argv list.
- Before it is posted to GitHub it is defused: mentions and closing keywords
  are broken with a zero-width space, skip directives such as `[skip ci]` lose
  their brackets, and quoted blocks go in code blocks and spans. This holds
  for titles too, because GitHub copies a pull request's title, and with some
  settings its description, into the merge or squash commit on the default
  branch ([publish](/modules/publish.md)).
- The one command the agent gives a bot is its own fixed `@coderabbitai
  review`, once for each head of its own drafts
  ([resolve](/workflows/resolve.md)). Nothing untrusted reaches that comment.

### Model answers are untrusted too

The ticket shapes what triage and planning answer.
- **Instructions:** the ticket never reaches an agent's instruction, which
  ADK would fill from session state ([triage](/modules/triage.md)). Ollama is
  told never to truncate a prompt, so a long ticket can't push the
  instruction out ([models](/modules/models.md)).
- **Checking:** each answer is checked against its schema before it is used.
- **Kind and risk decide nothing alone.** A ticket can talk triage into any
  kind and risk, so every planned change waits for the owner's approval
  unless the owner lists kind and risk pairs to skip.
- **Triage's reason** reaches the ticket defused and scanned.
- **The plan** reaches the coding agent fenced, as a suggestion that the
  ticket and the repository's instructions outrank.

### Webhooks are hints, and signed

An event from GitHub or Jira only starts a pass sooner; the pass reads
everything from the source again, so nothing in an event is trusted. Each
must carry an HMAC-SHA256 of its body under its source's secret, compared in
constant time, and a source without a secret takes nothing. A body is never
held whole, and only 16 are read at once. A signed body seen before starts
nothing under any delivery ID, and events start passes no faster than
polling at its shortest interval, so old deliveries can't be replayed into
more work ([intake](/modules/intake.md)).

### The owner approves what runs

- **The whole plan, or none.** The request for approval quotes the whole
  plan, and the agent gets exactly that plan. A plan too long to show, or one
  that looks like it holds a credential, is dropped rather than cut or
  hidden.
- **The ticket as it stands.** Every pass reads the ticket again while it
  waits. An edit plans again and asks again, and an approval never carries
  over to a later request.
- **Only the owner's own word.** A new comment from the owner that says
  `/approve` and nothing else, after the request by the ticket system's
  clock. Not a quote or an example of it, not a comment someone else edited,
  and on GitHub not an edited comment or one an app posted for the owner
  ([orchestrate](/workflows/orchestrate.md)).

### The agent's reach is minimal

- `agy` runs headless with `--sandbox`. Its `write_file` permission covers the
  work root only. The only commands it may run are the checks the repo config
  marks `agent_may_run`, and those must match its allowlist exactly, because
  a denied command can end its turn with no result.
- It has no git permission. A `git diff` rule isn't read-only: `--output`,
  `--no-index` and `--ext-diff` all reach beyond the tree.
- Its environment is scrubbed to a short allowlist: no SSH agent, no tokens
  ([proc](/modules/proc.md)). Every program the worker starts gets the
  same allowlist, and the clone the SSH agent too, so nothing else in the
  environment of the process that starts them, the orchestrator's when it
  runs the tasks, passes down.
- Only one agent runs on the machine at a time, because the write permission
  covers the whole work root and two agents could write into each other's
  checkouts ([lock](/modules/lock.md)).

### The worker trusts nothing the agent says

Headless `agy` can report `SUCCESS` after auto-denying a tool, or return a
previous turn's report unchanged. So [run](/workflows/run.md) checks the
envelope, then reads the tree itself: HEAD must not move, and no protected path
may change. It checks again after the repo's checks have run, refuses
symlinks, packages the patch before the review and requires the identical
patch after it.

### Protected paths

The agent may never change:
- the repo config's `protected_paths`;
- the repo's instruction files, because the agent is told to follow them, and
  in a fix round it reads them from its own pull request;
- `.coderabbit.yaml` and `.coderabbit.yml` in every repo, because the CLI
  reads its config from the working tree.

Matching ignores case: on macOS, `.CodeRabbit.yaml` is `.coderabbit.yaml`
to anything that opens it there. Changes are caught both by git and by
fingerprints taken straight off disk after setup, since an agent can hide a
file from git with a `.gitignore` ([repoconfig](/modules/repoconfig.md)).

### Git can't be turned against the worker

The agent can write a `.git` file or directory into the work tree, and the
worker's git runs outside the sandbox. So:
- the git directory lives under the state root;
- every call names it explicitly, or `/dev/null` for a remote read with no
  checkout, so no repository around the working directory is read either,
  and switches off `core.fsmonitor` and hooks;
- system and global config are ignored;
- diffs take no external drivers or text conversions;
- path lookups take paths literally ([gitx](/modules/gitx.md));
- a repo config's clone URL holds no password or token, and a URL's user
  and password are hidden in every git error
  ([repoconfig](/modules/repoconfig.md)).

The copy of each repo the worker keeps between runs, to fetch only what
changed, is under the state root too. The checks run as the worker's own
user, so they could have written it, and nothing in it is trusted:
- the commit a run gets is the one the remote names, asked by `ls-remote`
  naming no repository, so the copy has no say in it;
- the copy's config is written afresh before each fetch, and its alternates
  and grafts are removed;
- the fetch's command line and environment override each setting known to
  have it run a program, and allow the URL's own protocol alone;
- the fetch must bring the commit the remote named;
- each run still clones into a git directory of its own, through git's
  transport, which checks every object against its name;
- the clone must hold exactly that commit;
- a copy that fails any of it is made again from scratch.

### The page opens for this machine, and its link, alone

The orchestrator's page can approve a plan, retry a record and pause the
work, so it is guarded like a credential ([page](/modules/page.md)):
- it listens on a loopback address alone, never a name;
- its key, 32 random bytes made afresh each run, is in every path, and
  anything without it is not found;
- the key is kept nowhere but its link, mode 600, and `page` follows that
  link only while `serve` holds the orchestrator's lock, so neither an open
  tab nor `page` can hand a lasting key to a program that took the port
  while `serve` was down;
- it answers to its own address alone, so DNS rebinding gets nothing, and
  it sets no cookies, which another port of this machine would be sent;
- an action is a POST whose `Origin` and `Sec-Fetch-Site`, where the browser
  sends them, say it came from the page;
- every answer forbids scripts, frames and other origins, sends a referrer
  to its own origin alone, so the key never reaches another in a `Referer`,
  and is never cached;
- its link never goes on a command line, where `ps` would show it to every
  user: `osascript` reads it on standard input;
- what a ticket, a model or the agent wrote is escaped, with characters
  that could reorder it on screen dropped, and only `https` links are made.

Its setup can log in to GitHub, save Jira's token and change every config
the orchestrator reads, the repo configs' setup and check commands among
them, which run as the owner. So its link is worth as much as the owner's
shell, and the same guards cover it. A site can't use it: the key is in
every path, the `Origin` and `Sec-Fetch-Site` must be the page's, and the
Host its own address. What can is something that reads the page's tab, as
a browser extension with that access does, and such an extension holds
the owner's GitHub and Jira sessions already. A Jira token posted there travels over loopback alone, is saved with
mode 600 only once Jira has taken it and the config is one `serve` would
take, and is never shown back. The saved token goes to the site, email and
cloud ID it was saved for alone: one left blank in the form is never sent
anywhere else, and a save switches the token and the config under one lock,
which `serve`'s passes, the page and its checks hold to read them, so none
reads one site with another's token. An edit of the orchestrator config,
on the page or with `edit`, can't add Jira or change its site, email,
cloud ID or token file: only Jira's own setup does, which tests the token
with them first.

**A secret goes in a file of its own,** which a config names. A config
edit that holds what looks like a credential is refused, on the page and
in the CLI alike, naming the rule and never the match, and the page won't
show a config that holds one already: a config is printed and shown, and a
secret in it would be too.

**agy's settings change only by the rules it needs.** `agy-rules --write`,
and the page's **Add them**, add to `permissions.allow` the rules `doctor`
checks for, keeping every other setting as it is and the file as it was
beside it, and never show what else it holds, which can be a key. A rule
there holds for every agy session of the owner's, so neither adds one
unasked. A login that isn't the owner's is
refused, and the owner's kept.

What it doesn't stop:
- anyone who has the link while its run lasts and can reach this machine's
  loopback, such as another user of the Mac shown it, or code running as
  the owner, which can read the link as it can the login. On a shared user,
  that includes the checks;
- a program of another user's that takes the port while `serve` is down,
  and shows an open tab a page of its own when it refreshes. The link it is
  sent opens nothing once `serve` is back, but what that page asks of the
  owner is its own. Open the page with `agy-orchestrator page`, which checks
  `serve` is running.

### Credentials never leave the machine

The [credential scan](/modules/secretscan.md) runs:
- before the review, the change's first exit from the machine;
- on every patch the worker writes, whatever the outcome;
- on every changed file before a push;
- on every text the publisher posts.

A credential counts only if the change adds it, so a test fixture already in a
file doesn't stop work. Results name the rule, never the match, so a secret it
finds is never printed or logged.

### Identities

- **The owner's GitHub login** is how the framework acts on GitHub. It
  comes from `agy-orchestrator login` ([githubauth](/modules/githubauth.md)).
  - It is a token that acts as the owner, with the App's badge. It is
    limited to the owner's access, the App's permissions and the App's
    repositories, and lasts 8 hours, with a 6-month refresh token that is
    replaced on every use.
  - Logging in takes only the App's client ID, which is public. No App
    secret or key ships with the tool or sits on the machine.
  - The login file is the owner's alone, or it is refused. It prints as
    the owner's login, never the tokens.
  - A login that isn't the configured owner's is refused before any call.
  - It reaches git only through its environment, never in arguments or on
    disk ([publish](/modules/publish.md)).
  - Whoever gets a person to enter their device code gets that person's
    login, so `login` says to enter only a code you started yourself.
- **The GitHub App is the door, not an actor.** It never acts as itself.
  It has Contents, Pull requests and Issues write and no Workflows
  permission, so no login through it can change CI, whatever its user may
  do in the browser.
- **The agent's work is marked as its own**, since it is in the owner's
  name ([publish](/workflows/publish.md)):
  - each pull request opens with a banner saying the agent wrote it, and
    carries the `agent-authored` label;
  - its commits name the App's bot as author and the owner as committer,
    or, where a push rule refuses that, the owner as author with the bot
    as co-author;
  - every comment it posts on a pull request carries a hidden marker, and
    every one on a ticket says it is the agent's.
- **The agent's own comments are known by marker and author together.**
  Only a comment by the owner's account that carries the marker is the
  agent's. Anyone can type the marker, so it proves nothing alone, and the
  owner's comments without it are the owner's review
  ([resolve](/workflows/resolve.md)).
- **The user that runs agent code:** `run` and `agy-worker serve` refuse to
  start as a user that can read the owner's GitHub login. `--shared-user`
  overrides that on a single-user machine, with a warning each time one
  starts.
- **A worker of its own user can't change what it trusts.** Without
  `--shared-user`, `run` and `serve` refuse repo configs their user could
  change: by writing one, by making one it owns writable again, or by
  replacing one through a folder above it. Code a check runs as that user
  could otherwise rewrite them for every later task
  ([CLI](/modules/cli.md)).
- **The orchestrator holds the login, and runs agent code only when told
  to.** Without `serve --shared-user` it never does: the tasks wait in the
  queue for a worker. With it, the orchestrator runs them in its own
  process, through the same [worker](/modules/worker.md) loop, and warns as
  the worker does. The flag is the opt-in, since the orchestrator can always
  read the login it acts with. Wherever the worker runs, a result in the
  queue says only what the worker claims. It moves only the record waiting
  for that task, and publishing re-verifies it. Every comment it posts on a
  ticket is defused, scanned and clipped. The GitHub link comment carries
  the pull request's URL alone, and Jira's link title is defused and
  scanned.
- **The work root holds nothing the orchestrator trusts.** agy may write
  it, so when the orchestrator runs the tasks it refuses a work root that
  is, holds or sits inside its state, the queue, the worker's outputs or
  the repo configs, and one that holds its own config, the App config or
  the login. Paths are compared by what they name, not how they are
  spelled, so no link, mount, firmlink or difference of case hides one
  inside another ([run package](/modules/run.md)). The worker refuses a
  work root that overlaps its state root the same way. What keeps agy to
  the work root is its own settings ([Machine setup](/tooling/machine-setup.md)).
- **The Jira token** is the owner's API token. It lives in a file that only
  its owner can read, or it is refused. It reaches only the Authorization
  header, and never appears in an error. It goes to the site, or, for a
  token with scopes, to Atlassian's gateway under a cloud ID that the page
  and the doctor check is the site's own. A redirect is followed only
  within the scheme and host it began on ([tickets](/modules/tickets.md)).

### Writes to GitHub

- **Pushes never overwrite.** A new branch must not exist yet, and a fix round
  lands only while the branch is still at the commit the agent worked from.
  The push's lease enforces both on GitHub's side.
- **Pushes go only to `agy/` branches.** Before a push, the publisher checks
  that the parent commit is on the base branch. It also re-checks protected
  paths and refuses symlinks and submodules.
- **The framework never merges or approves**, and never touches branch
  protection or required checks.
- **Only the owner's and CodeRabbit's threads count by themselves.** Anyone
  else's starts nothing until the owner backs it: a 👍 or ❤️ on it, or a
  reply in it. For a teammate in the repo config, a reply from CodeRabbit
  backs it too. A bot can't reopen a thread the agent answered, so
  CodeRabbit's acknowledgement of a fix can't buy another round. Rounds are
  capped, and repeated failures go to a person
  ([resolve](/workflows/resolve.md)).
- **The agent says what it did, quoted.** It answers every thread by its
  verdict: the fix and its commit, its reason for a thread it judged
  mistaken, or its question for the owner. Its words go out as code, so
  mentions and links in them do nothing, and anything that looks like a
  credential is withheld. It resolves a thread only when a bot started it
  and the fix was pushed ([publish](/workflows/publish.md)).
- **Its replies can't instruct its later rounds.** A round reads only what
  reviewers wrote after the agent's last reply in each thread.
- **CodeRabbit can learn from the agent's replies.** It can turn replies in
  its threads into learnings, credited to the owner whose account posted
  them, and for a private repository applied across the organization. The
  owner governs that in CodeRabbit: an approval delay holds every new
  learning for an admin, whoever's reply prompted it.

## What remains

- **Approval on Jira trusts the owner's token.** The orchestrator posts with
  the owner's Jira token, and so might any other integration given it. Jira
  can't tell those comments from the owner's own, so a tool holding that
  token can approve.
- **A shared user.** On a single-user machine, the checks run as the same
  user that holds the owner's GitHub login, unsandboxed and with network
  access. They could read the login, and an encoded copy would pass every
  scan. That is so whether the orchestrator runs them, with
  `serve --shared-user`, or a worker of its own does: as one user, they can
  read the login and write the orchestrator's state either way. What bounds
  it is the token's own limits: the owner's access, the App's permissions
  and repositories, 8 hours at a time, and a refresh token whose theft
  breaks the next renewal here. Running the worker as `agent-runner`, which
  reaches the orchestrator only through its socket, removes this
  ([Machine setup](/tooling/machine-setup.md)). Without a second user, a
  repo config's `sandbox_checks` narrows it: setup and the checks run in
  macOS's Seatbelt sandbox, where they can't themselves read or write the
  login wherever it is, the framework's secrets folder, `~/.ssh`, gh's
  config, agy's settings or the keychains ([seatbelt](/modules/seatbelt.md)).
  That stops code that reads the keys where they lie, but it is no wall:
  the network, other programs and the rest of the home folder stay open, so
  a check bent on it can leave a program that something outside the
  sandbox runs later, and that program can read them. It is off until a
  repo's real build has been tried under it.
- **The owner's name on the agent's work.** GitHub shows the agent's pull
  requests, comments and pushes as the owner's, with the App's badge. The
  banner, the label and the commits' author say whose work it is, but a
  reader who skips them sees the owner. And GitHub doesn't notify people of
  their own actions, so the owner hears of the agent's through a macOS
  notification ([orchestrate](/workflows/orchestrate.md)).
- **What `agent-runner` keeps between tasks.** Code a check runs can change
  anything `agent-runner` can write, such as its tools, its settings and the
  worker's own outputs, and so shape later tasks. Everything it hands the
  orchestrator is re-verified; installing the worker, its repo configs and
  agy's permissions where it can't write them narrows the rest.
- **What `agent-runner` can read.** Its own sign-ins, to agy and CodeRabbit,
  and any MCP keys, are within reach of the code its checks run. So is
  anything of the owner's that other users can read: macOS opens homes to
  group `staff`, which every user is in, until the owner closes theirs with
  `chmod 700 ~` ([Machine setup](/tooling/machine-setup.md)). The owner's
  GitHub login is safe either way.
- **Processes that outlive their check.** A process a check starts in a new
  session survives the process-group kill. Comparing the patch before and
  after the review stops it from changing what ships, but not from running.
  It could also rewrite a repo's copy in the moment between its config
  being written and the fetch reading it ([gitx](/modules/gitx.md)). A
  fetch it sends elsewhere is caught, since the run's commit is the one the
  remote names, and the fetch overrides each setting known to run a
  program, though not one a later git might add.
- **Output on disk.** The worker's outputs live under the same user as the
  agent's checks, so code a check left behind could rewrite them after `run`
  ends. [publish](/workflows/publish.md) re-verifies them, keeps its own
  records in its own state and checks those too. The orchestrator lets a
  worker's report move only the record waiting for it. On a shared user, the
  publisher's state is as writable as the worker's, which is why the
  publisher belongs to another user.
