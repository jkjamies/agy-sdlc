---
type: Standard
title: Security
description: The threat model and the rules that answer it, covering untrusted text, the agent's reach, protected paths, git, credentials, identities, writes to GitHub, and the risks that remain.
tags: [security, threat-model, trust-boundaries]
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:cursor, at: 2026-11-12T16:10:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }]
---

# Security

The framework runs an AI agent on text written by other people, then runs
code that agent wrote, then acts on GitHub in its owner's name. Every rule
here exists because one of those steps can be turned against the next.

```mermaid
flowchart LR
    subgraph Untrusted["Untrusted Inputs"]
        T["Tickets, PRs, reviews,<br/>webhooks, HARs, MCP outputs"]
    end
    subgraph Defense1["Prompt & Intake Defenses"]
        F["Random fences · no shell (argv)<br/>HMAC-SHA256 webhooks · schema checks<br/>secretscan + HAR/URLUserinfo scrub"]
    end
    subgraph Defense2["Execution Isolation"]
        E["SlotSettings (sibling slots denied)<br/>TreeCommandRules · mcp(*) denied<br/>external .git · optional Seatbelt<br/>os.OpenRoot + 0400 staged inputs"]
    end
    subgraph Defense3["Publish & GitHub Defenses"]
        P["Independent patch & 2-parent merge check<br/>2-tier protected vs review-held paths<br/>lease-only push · defuse + HTML comment<br/>neutralization · owner + AgentMarker auth"]
    end

    T --> F --> E --> P
```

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
  followed by a GitHub issue reference (`#N`, `owner/repo#N`, `GH-N`, or a
  `github.com/<owner>/<repo>/issues/N` URL) are broken with a zero-width space
  (preserving bare prose and Conventional Commit prefixes such as `fix:` or
  `fix(scope):`), skip directives such as `[skip ci]` lose
  their brackets, and quoted blocks go in code blocks and spans. This holds
  for titles too, because GitHub copies a pull request's title, and with some
  settings its description, into the merge or squash commit on the default
  branch ([publish](/modules/publish.md)).
- The only commands the agent gives a bot are its own fixed `@coderabbitai
  review` (at most once per unreviewed Ready head unless `coderabbit_off`) and,
  when `coderabbit_verify` is enabled for the repo and triage risk is `medium`
  or `high`, `@coderabbitai verify` (at most once per pull request on Ready
  prior to Step 2 reviewer handoff, with cross-head
  `<!-- agy-sdlc:verify-asked ` detection strictly gated to owner +
  `AgentMarker` comments so third parties cannot spoof suppression), each
  posted as a separate comment carrying its head marker and `AgentMarker`
  ([resolve](/workflows/resolve.md)). Draft pull requests never receive either
  command. Nothing untrusted reaches either comment, and both are validated
  with `publish.CheckOutgoing` before posting. Worker runs never invoke
  `coderabbit verify` locally; `coderabbit_verify` is strictly PR-comment-only,
  and CodeRabbit-side Verify and `auto_review` setup remains manual per project.

### Model answers are untrusted too

The ticket shapes what triage and planning answer.
- **Instructions:** the ticket never reaches an agent's instruction, which
  ADK would fill from session state ([planner](/modules/planner.md)). Ollama is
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
  plan (and any open questions with recommended defaults), and the agent gets
  exactly that plan—plus, when approved with `/approve`, those approved open
  questions and recommended defaults bounded, validated, `secretscan`-scrubbed,
  and wrapped in a fresh random `APPROVED-DEFAULTS` fence as untrusted data
  subordinate to the ticket and repository instructions. A plan or question
  list too long to show, exceeding `task.MaxQuestions`, or looking like it
  holds a credential is dropped rather than cut or hidden.
- **The ticket as it stands.** Every pass reads the ticket again while it
  waits. An edit plans again and asks again, and an approval never carries
  over to a later request.
- **Only the owner's own word.** A new comment from the owner that says
  `/approve` and nothing else, after a non-zero `AskedAt` recorded by the
  ticket system's own clock. `ask()` never falls back to the local clock for
  `AskedAt`: when the ticket source omits a comment timestamp, `AskedLocalAt`
  marks the request posted for local CLI or page approval while ticket-comment
  responses (including `/approve`) are refused so local clock skew can never
  authorize stale comments. Not a quote or an example of it, not a comment
  someone else edited, and on GitHub not an edited comment or one an app posted
  for the owner ([orchestrate](/workflows/orchestrate.md)).

### The agent's reach is minimal

- `agy` runs headless with `--sandbox`. Its `write_file` permission covers the
  work root only. The only commands it may run are the checks the repo config
  marks `agent_may_run` (matched literally in `settings.json`) plus, when
  `--sandbox` is active, the worker slot's built-in `TreeCommandRules`
  (`ls [-1|-a|-l|-F|-R]`, `find <dir> [-maxdepth N] [-mindepth N] [-type f|d] [-name <exact>]`,
  `grep` (one or more `-[rnliEFwc]+` and/or numeric `-[ABC] ?[0-9]+` context-line flag groups, `[--] 'pattern' <path>...`—also allowing
  unquoted safe tokens and safe double-quoted `"pattern"` without `$`, `` ` ``,
  `\`, or `!`, limited to printable ASCII (forbidding non-ASCII, control
  characters and newlines), and forbidding leading `-` inside quoted patterns
  unless `--` precedes the pattern so shell quote stripping cannot smuggle
  flags—`mkdir [-p]`,
  `mv [-f]`, and `rm -f|-rf|-fr` confined strictly to clean repo-relative paths
  inside the checkout with no leading `-`/`/`/`~`, no `..` or case-insensitive
  `.git` segment, no symlink-dereferencing `-L`/`-H`/`grep -R` flags, and no
  globs, quotes outside `grep` patterns, or shell metacharacters; [run](/modules/run.md) refuses
  checkouts with committed symlinks resolving outside the repository root before
  starting `agy`), because a denied command can end its
  turn with no result.
- It has no git permission. A `git diff` rule isn't read-only: `--output`,
  `--no-index` and `--ext-diff` all reach beyond the tree.
- `mcp(*)` is in `permissions.deny`, any `mcp(...)` allow rule is refused by
  `doctor`, and the worker, triage, routing and planning prompts forbid MCP
  tools (`call_mcp_tool`, `list_resources`, `read_resource`), so headless runs
  never reach user-configured MCP servers or abort on an unconfigured `ask` MCP
  permission.
- Its environment is scrubbed to a short allowlist: no SSH agent, no tokens
  ([proc](/modules/proc.md)). Every program the worker starts gets the
  same allowlist, and the clone the SSH agent too, so nothing else in the
  environment of the process that starts them, the orchestrator's when it
  runs the tasks, passes down.
- Up to `max_concurrent` / `--concurrency` (`1..8`, default `3`) worker slots
  run concurrently ([worker](/modules/worker.md)), each holding its numbered
  `agent-<slot>` lock ([lock](/modules/lock.md)), isolating its checkout under
  `<work>/slot-<slot>/<task-id>` and its JSON schema at
  `<state>/schemas/slot-<slot>-<schema>.json`, and running `agy` with
  session-scoped `SlotSettings` (`--settings`) that explicitly allow
  `write_file(<work>/slot-<slot>/<task-id>)` (without trailing slashes, so
  `agy`'s `exebox` Seatbelt sandbox mounts the active checkout read-write even
  under `~/.agy-sdlc/work`) and `TreeCommandRules()` (plus surgical `read_file(<dir>)`, an
  explicit `write_file(<dir>)` deny, and—when `--sandbox` is active and the
  directory uses only safe unquoted shell characters `[A-Za-z0-9_./:@+-]`
  without a `.git` segment—a deduplicated `regexp.QuoteMeta`-escaped `ls`
  command allow rule covering that directory and clean relative subpaths beneath
  it without `..`, `.git`, globs, `-L`/`-H`, or shell metacharacters, omitted
  under `--sandbox=false` and never added to `ReadOnlySettingsWithDirs` or
  `HydratorSettingsWithScope`, only for any clean absolute
  worker-staged `readOnlyDirs` (including macOS `/tmp` `<->` `/private/tmp`
  aliases)—such as a task's `/tmp/agy-diff-*` chunk directory (`0700`,
  holding `0600` base-sync/seed merge diffs and `0400` `secretscan`-scrubbed,
  rename/copy-aware `review-*` diff chunks and `review-index.txt` staged from
  `base_sha` to the staged `treeSHA` without `.git` or commit-history exposure)
  or a task's
  `/tmp/agy-logs-*` staged check log directory—validated outside `<state>`,
  `<work>` and sibling slots, while host paths outside the checkout stay
  default-closed in headless `agy`; any log or CI check output staged into
  `/tmp/agy-logs-*` is bounded to `8 MiB` (`4 MiB` head + omission notice +
  `4 MiB` tail), scans the full unclipped stream in bounded `1 MiB` overlapping
  chunks (`4 KiB` overlap) up to a `64 MiB` scan budget (`MaxLogScanBytes`,
  withholding oversized logs that cannot finish scanning within budget) before
  truncation and also re-checks the clipped buffer, redacts credentials line-by-line
  with `secretscan.RedactLines` on logs `<= 8 MiB` (falling back to whole-block
  withholding on any residual match) while withholding oversized `> 8 MiB` streamed
  logs whole when `secretscan.Found` matches (naming only the matching rule),
  rejects non-regular files and FIFOs via `os.OpenRoot` +
  `O_NONBLOCK` verification, and is wrapped in a fresh random untrusted fence)
  and deny `mcp(*)`, `read_file` and
  `write_file` on every sibling `<work>/slot-<j>` (`j != slot`),
  `read_file(<state>/plans)` and `write_file(<state>)` (`Deny > Ask > Allow`,
  overriding the top-level `write_file(<work>/)` and any broader `read_file` rule
  in `settings.json`) ([agy](/modules/agy.md)). Read-only `planner.Agy` passes run
  outside `<work>` under `<state>/plans/<tmp>/work` (or `plans/route-<tmp>/work/<repo>`
  for routing) with `ReadOnlySettings()`—or `ReadOnlySettingsWithDirs(...)`
  when staged hydrated attachments or spilled tracked file trees exist, adding
  surgical read-only access to the `/tmp/agy-ctx-*` directory while explicitly
  denying `write_file` on it—denying `write_file(*)`, `command(*)` and `mcp(*)`,
  supplying the checkout's tracked path index as control-escaped,
  [secretscan](/modules/secretscan.md)-filtered, randomly fenced untrusted
  `REPO-FILES` metadata (inline when within `1,500` entries / `32 KiB`, or
  spilled losslessly to a `0400` `O_EXCL` randomly fenced
  `repo-tracked-files.txt` in `/tmp/agy-ctx-*` with a directory overview and
  `read_file` pointer on tool-enabled turns, rather than loosening
  `command(*)`) ([planner](/modules/planner.md)).
  When `sandbox_checks` is enabled, Seatbelt also denies `<state>/plans` and
  every sibling `<work>/slot-<j>` to setup and checks while keeping
  `<state>/<task-id>/git` readable ([seatbelt](/modules/seatbelt.md)).

### The worker trusts nothing the agent says

Headless `agy` can report `SUCCESS` after auto-denying a tool, or return a
previous turn's report unchanged. So [run](/workflows/run.md) checks the
envelope, then reads the tree itself: HEAD must not move, and no hard-protected path
may change (nor may a review-held path be hidden from git on disk). It checks again after the repo's checks have run, iterates local
symlink and added-credential repair turns within `max_check_fixes` before
anything reaches CodeRabbit (when `max_check_fixes` is exhausted, symlink
findings end the run as `needs_human` and write `change.patch` for inspection,
whereas credential findings end the run as `needs_human` without writing
`change.patch`), packages the patch before the review and requires the identical
patch after it.

### Protected and review-held paths

Path guards split into two tiers ([repoconfig](/modules/repoconfig.md)):
- **Hard `protected_paths`** (`.github/`, `.claude/`, `.gemini/`, `.cursor/`,
  `.vscode/` by default, or whatever the repo config's `protected_paths` sets):
  the agent may never change them, because CI workflows and local IDE or CLI
  agent settings and hooks execute code on runners or a developer's machine.
  Any edit stops the worker immediately as `needs_human` and is refused by
  `publish.Push`.
- **Review-held paths** (`AllHeld`: the repo's `instruction_files`—`AGENTS.md`,
  `CLAUDE.md`, `GEMINI.md` by default—plus `CODEOWNERS`, `docs/CODEOWNERS`, `.github/CODEOWNERS` (when `.github/` is not hard-protected), `.agents/`,
  `.coderabbit.yaml`, and `.coderabbit.yml`, unless also listed in
  `protected_paths`): the agent may edit them when a ticket or owner comment
  calls for it, because instruction files, skill docs, ownership rules, and
  CodeRabbit config are legitimate documentation and repository maintenance
  targets, yet editing them can shape review or later rounds. Any git-tracked
  change to a review-held path (`Result.ProtectedFiles`, independently
  re-verified from the staged index by `publish.Push` into `Pushed.Held`) is
  refused on branch-only (`no_pr`) tasks and otherwise published straight to a
  **held draft pull request** (`Held: true`, labeled `needs-human`, assigned to
  the owner, with the modified review-held paths named in the pull request body
  and handoff comment—never falling back to opening or keeping a ready pull
  request if draft pull requests are unsupported—so the resolver never promotes
  it to ready automatically; edits to `.coderabbit.yaml` or `.coderabbit.yml`
  also mark the run `unreviewed`, because the CodeRabbit CLI reads its
  configuration from the working tree).

Matching ignores case: on macOS, `.CodeRabbit.yaml` is `.coderabbit.yaml`
to anything that opens it there. Hard-protected changes are caught both by git
and by fingerprints taken straight off disk after setup, and review-held disk
fingerprints also verify that every on-disk modification to a review-held path
appears in `gitx.Changed` so an agent cannot hide a `.coderabbit.yaml` or
instruction-file edit from `Result.ProtectedFiles` with `.gitignore`. On a
2-parent base sync (`pr.base_sha`), any 3-way conflict on a hard-protected path
stops with `needs_human` before `agy` starts, and both [run](/modules/run.md)
and [publish](/modules/publish.md) verify every hard-protected and review-held
path against the clean 3-way merge of `head_sha` and `base_sha`: upstream
`base_ref` updates pass through verbatim without blocking or holding the pull
request, hard-protected agent edits or rollbacks are refused, and any agent
edit or conflict resolution on a review-held path marks it in
`Result.ProtectedFiles` / `Pushed.Held` and holds the pull request for the
owner.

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

The copy of each repo kept between runs (`<state>/copies/`), to fetch only what
changed, is under the state root too:
- **Orchestrator-side HTTPS mirrors (default for newly synced repos):** the
  orchestrator fetches and deepens `copies/` over HTTPS using each repository's
  bound GitHub account token (`GIT_CONFIG_COUNT=1` with host-scoped
  `http.<origin>/.extraheader`, `GIT_ALLOW_PROTOCOL=https`,
  `-c http.followRedirects=false`, `-c core.askPass=`, `-c credential.helper=`,
  zero `SSH_AUTH_SOCK`, and error scrubbing) and pins required SHAs under
  `refs/agy/commits/<sha>`, recording only secret-free `BaseSHA`, `SeedBaseSHA`,
  and `MirrorKey` on `task.Task`. `agy-worker` stays 100% token-free and
  SSH-free: in `--shared-user` mode it hardens the mirror config (stripping
  alternates/grafts), clones and prepares merges strictly offline over `file://`
  with `GIT_ALLOW_PROTOCOL=file`, and verifies `HEAD == pinnedSHA`; in two-user
  `--worker-socket` mode it streams a per-claim `git bundle` plus minimal
  reachable `X-Agy-Shallow` boundary SHAs from `POST /v1/mirror/<claim>`
  ([queue](/modules/queue.md)) without ever receiving full history or tokens.
- **Explicit SSH overrides and standalone `agy-worker run`:** when a task has
  no `MirrorKey` (e.g. an explicit `git@...`/`ssh://...` `clone_url`), the
  worker falls back to `Copies.Clone` where nothing in the copy is trusted:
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
- an action is a `Content-Type: application/json` POST to `/<key>/api/*` whose
  `Origin` and `Sec-Fetch-Site`, where the browser sends them, say it came from
  the page, bounded by `http.MaxBytesReader`;
- every answer forbids frames and other origins (`default-src 'none';
  script-src 'self'; style-src 'self'; frame-ancestors 'none'; base-uri 'none'`,
  with zero `unsafe-inline`, zero `unsafe-eval`, zero inline `style={{}}`, and
  zero `dangerouslySetInnerHTML`), sends a referrer to its own origin alone so
  the key never reaches another in a `Referer`, and is never cached;
- its link never goes on a command line, where `ps` would show it to every
  user: `osascript` reads it on standard input;
- what a ticket, a model or the agent wrote is scrubbed through `plain()` (with
  characters that could reorder it on screen dropped) and rendered as text, and
  only credential-free `https` links are made.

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
and the page's **Add them**, add to `permissions.allow` and
`permissions.deny` (`mcp(*)`) the rules `doctor` checks for, keeping every
other setting as it is and the file as it was beside it, and never show what
else it holds, which can be a key. A rule there holds for every agy session
of the owner's, so neither adds one unasked. A login that isn't the owner's is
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

A credential counts only if the change adds it—comparing against the file's
committed base blob and, when a match appears, against the committed base blobs
of all paths touched by the diff so moving or splitting an existing test file
does not flag pre-existing synthetic fixtures while any distinct token hash
still fails. Results name the rule, never the match, so a secret it
finds is never printed or logged. During [run](/workflows/run.md), a finding
after `Checks` feeds only `path (rule)` back into the same local `agy`
conversation within `max_check_fixes` so accidental tokens or literal test
fixtures can be removed before CodeRabbit runs or `change.patch` is written; if
findings remain once `max_check_fixes` is exhausted, the run halts as
`needs_human` without writing `change.patch`.

### Identities

- **Multi-account GitHub logins and deterministic repo binding:** the
  orchestrator supports multiple simultaneous GitHub accounts under
  `~/.agy-sdlc/accounts/<id>.json` (mixing GitHub Apps and fine-grained PATs
  with distinct handles such as personal + EMU), each keeping its own mode `600`
  login file (`~/.agy-sdlc/secrets/github-user-<id>.json`) and adjacent
  `token-repos-<id>.json` cache, all covered by `app.SecretPaths` and Seatbelt
  deny rules ([githubauth](/modules/githubauth.md), [app](/modules/app.md)).
  - Every repository (`orchestrator.json` `github[].account`), active record
    (`store.Record.Account`), and pull request (`prs/<repo>-<N>.json` `account`)
    deterministically binds to one account so intake, hydration, publishing,
    review rounds, `/approve`, `/sync`, `AgentMarker`, and unedited top-level
    owner comments validate against that account's `owner`.
  - **Fail closed, never fallback:** newly discovered repositories visible to
    2+ accounts stay unbound (`account: ""`, `off: true`, `ambiguous: true`)
    until explicitly bound via `repo set --account ID`. Unbound, ambiguous, or
    unknown-account operations fail closed (and cross-repo URL hydration skips
    unbound repos) without ever iterating through other accounts' tokens.
  - **Per-account graceful degradation:** an expired PAT or logged-out App only
    affects repositories bound to that account while healthy accounts continue
    polling.
  - In `app` mode, an account's login acts as its owner, with the App's
    badge. It is limited to the owner's access, the App's permissions and
    the App's repositories, and lasts 8 hours, with a 6-month refresh token
    that is replaced on every use. Logging in takes only the App's client
    ID, which is public; no App secret or key ships with the tool or sits
    on the machine.
  - In `token` mode, it is a fine-grained personal access token of the
    owner's (`github_pat_...`), scoped to the repositories and permissions
    chosen when the owner creates it on GitHub (except that GitHub still
    grants read-only access to public repositories outside the selected set),
    and verified against `/user` before it is saved. Classic tokens (`ghp_...`)
    and other token prefixes are refused. Unlabelled ticket routing skips
    unstarred, unconfigured synced repositories so public or organization-wide
    repositories outside the owner's active set are not cloned into triage.
  - Each login file is the owner's alone, or it is refused. It prints as
    the owner's login, never the tokens.
  - A login that isn't the account's configured owner is refused before any call.
  - It reaches git only through its environment, never in arguments or on
    disk ([publish](/modules/publish.md)).
  - Whoever gets a person to enter their device code gets that person's
    login, so `login` says to enter only a code you started yourself.
- **The GitHub App is the door, not an actor.** In `app` mode, it never acts
  as itself. It has Contents, Pull requests and Issues write and no
  Workflows permission, so no login through it can modify `.github/workflows`
  files on GitHub (though scripts invoked by workflows, such as `package.json`
  scripts, can still change unless covered by `protected_paths`), whatever its
  user may do in the browser. In `token` mode, the framework requires a
  fine-grained personal access token (`github_pat_...`) and refuses classic
  tokens (`ghp_...`), which carry broad scopes such as `workflow`. Because
  GitHub's API does not report a fine-grained token's repository permission
  set, `doctor` warns that permissions are not checked in `token` mode and
  the owner must leave Workflows off when creating the token on GitHub.
- **The agent's work is marked as its own**, since it is in the owner's
  name ([publish](/workflows/publish.md)):
  - each pull request opens with a banner saying the agent wrote it, and
    carries the `agent-authored` label;
  - in `app` mode, its commits name the App's bot as author and the owner
    as committer, or, where a push rule refuses that, the owner as author
    with the bot as co-author; in `token` mode, where no App bot account
    exists, the owner is both author and committer;
  - every comment it posts on a pull request carries a hidden marker, and
    every one on a ticket says it is the agent's.
- **The agent's own comments are known by marker and author together.**
  Only a comment by the owner's account that carries the marker is the
  agent's. Anyone can type the marker, so it proves nothing alone, and the
  owner's comments without it are the owner's review
  ([resolve](/workflows/resolve.md)); both an explicit `/sync` pull request
  command and any top-level owner pull-request conversation comment that lifts
  `needs-human` or starts a fix round require an unedited owner `User` comment
  (`updatedAt == createdAt`, tracked by `OwnerCommentID` and `CommentMarker`),
  since anyone with write access on GitHub can edit an existing comment.
- **The user that runs agent code:** `run` and `agy-worker serve` refuse to
  start as a user that can read the owner's GitHub login. `--shared-user`
  overrides that on a single-user machine, with a warning each time one
  starts. Each queued task carries its own resolved `repo_config`, which the
  orchestrator builds from the GitHub App installation (or fine-grained PAT in
  `auth_mode: "token"`) and `orchestrator.json`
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
  is, holds or sits inside its state, the queue or the worker's outputs,
  and one that holds its own config, the App config or
  the login. Paths are compared by what they name, not how they are
  spelled, so no link, mount, firmlink or difference of case hides one
  inside another ([layout](/modules/layout.md)). The worker refuses a
  work root that overlaps its state root the same way. What keeps agy to
  the work root is its own settings ([Machine setup](/tooling/machine-setup.md)).
- **The Jira token** is the owner's API token. It lives in a file that only
  its owner can read, or it is refused. It reaches only the Authorization
  header, and never appears in an error. It goes to the site, or, for a
  token with scopes, to Atlassian's gateway under a cloud ID that the page
  and the doctor check is the site's own. A redirect is followed only
  within the scheme and host it began on ([tickets](/modules/tickets.md)).
- **The Microsoft Teams webhook URL** (`teams.webhook_file`) lives in a
  mode-`600` secret file, is validated against allowed webhook URL rules and
  tested before saving, is denied to Seatbelt-sandboxed checks via
  `secretFiles()`, is replaced with `<webhook>` on transport errors, and every
  Adaptive Card/reply payload is cleaned and refused if `secretscan.Found`
  matches ([notify](/modules/notify.md)).
- **Scheduled prompts and adopted PRs** carry explicit input guards: scheduled
  prompts in `orchestrator.json` are bounded to `16 KiB`, scanned with
  `secretscan.Found`, and branch-only (`no_pr`) schedules hard-block any
  review-held path edits; `flow.Adopt` refuses forks, closed/merged PRs,
  non-owner PRs (unless reconnecting an agent-opened PR), `needs-human` PRs,
  and invalid branch names, snapshotting `OwnerCommentID` and `ReadyHandedOff`
  so pre-adoption activity cannot trigger surprise rounds or duplicate
  handoffs.
- **Pre-PR Cancel and Reset barrier:** `CancelPending` and `UnlabelPending`
  block `Publish` and `Reset` until in-flight task cancellations settle and
  remote trigger/repo unlabeling finishes, preventing race conditions between
  cancelling and publishing or restarting work.

### Writes to GitHub

- **Pushes never overwrite.** A new branch must not exist yet, and a fix round
  lands only while the branch is still at the commit the agent worked from.
  The push's lease enforces both on GitHub's side.
- **Pushes go only to `agy/` branches** (or an adopted pull request's validated
  non-base branch). Before a push, the publisher checks that the parent commit
  is on the base branch (or at the pull request's head, with any 2-parent
  `merge_parent` verified on `base_ref` through GitHub's compare API). It also
  re-checks hard-protected and review-held paths (running an independent 3-way
  merge of `parent` and `merge_parent` on a base sync, refusing hard-protected
  changes and recording review-held changes in `Pushed.Held`), refuses submodules and added or modified
  symlinks (allowing, on a 2-parent merge, only a symlink already unchanged at
  `parent` or `merge_parent` or a submodule deletion already present in
  `merge_parent`), and scans every changed file for credentials against both
  parents on a 2-parent merge (while pre-staged merge diff chunks withhold any
  file diff or chunk matching a credential rule behind a rule-only placeholder).
- **The framework never merges or approves**, and never touches branch
  protection or required checks.
- **Only the owner's and CodeRabbit's threads (and unedited top-level owner
  pull request comments) count by themselves.** Anyone
  else's starts nothing until the owner backs it: a 👍 or ❤️ on it, or a
  reply in it. For a teammate in the repo config, a reply from CodeRabbit
  backs it too. A bot can't reopen a thread the agent answered, so
  CodeRabbit's acknowledgement of a fix can't buy another round. Rounds are
  capped, and repeated failures go to a person
  ([resolve](/workflows/resolve.md)).
- **The agent says what it did, quoted.** It answers every thread and top-level
  owner comment by its verdict: the fix and its commit, its reason for an item it judged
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

## Hydrated ticket context

Unified post-route context hydration ([hydrator](/modules/hydrator.md),
[ctxbundle](/modules/ctxbundle.md)) runs strictly orchestrator-side (`HydrateAll`
combining Layer 1 deterministic native hydration and Layer 2 opt-in read-only
MCP hydration after `Route` confirms a target repository):
- **Worker isolation preserved:** `agy-worker` never holds Jira or GitHub
  tokens, makes external API calls, or runs MCP tools. Over `--worker-socket`,
  attachments stream per claim via `POST /v1/attachment/<claim>/<name>`
  ([queue](/modules/queue.md)).
- **Scrubbing and allowlisting before caching:** `.har` captures pass through
  `ctxbundle.SanitizeHAR` (redacting auth headers, cookies, query params, and
  sensitive request/response body fields) and text/structured files stream
  through [secretscan](/modules/secretscan.md) up to `64 MiB` before clipping
  and random fencing; archives and executables stay skipped metadata. Every
  non-empty text item is also staged as a randomly fenced `.md` overflow file
  on disk so manifest-only follow-up prompts (`ResolveBrief`,
  `FixResetBrief`) preserve full context via `read_file` without inlining
  multi-KB dumps (`Route` stays completely hydration-free).
- **Cross-host token protection:** Jira attachment downloads and GitHub
  non-image file downloads (`githubapp.Client.Download` for
  `github.com/user-attachments/files/...`) strip `Authorization` and `Cookie`
  headers when redirected off-origin (e.g. CDN/media pre-signed URLs) and
  enforce HTTPS redirects; media files require matching magic bytes. Explicit
  non-issue GitHub URLs cited in Jira or GitHub tickets (PRs, commits,
  `blob/<sha>/path#L...` permalinks) resolve via O(1) lookups using a
  checkout-local `os.OpenRoot` regular-file `O_NONBLOCK` read when `Checkout`
  matches the cited repository and `BaseSHA` (rejecting symlinks, traversal,
  and `.git` segments), falling back to read-only `gitx.Copies.Blob` and the
  cited repository's bound account GitHub client (skipping unbound or ambiguous
  repos without cross-token fallback), bounded in count and size and scrubbed
  through [secretscan](/modules/secretscan.md) before caching.
- **Read-only SHA-256 staging:** both planner and worker verify every staged
  attachment's SHA-256 digest (failing closed on mismatch) before writing to an
  isolated `/tmp/agy-ctx-*` (`0700`) directory with file mode `0400`, granted
  read-only via session-scoped `--settings`. Inside `HydrateMCPWithOptions`, a
  temporary `0400` `/tmp/agy-ctx-*` directory is staged only when Layer 2 MCP
  actually executes with non-overflow attachments (removed immediately on
  return; skipped when MCP is disabled or fingerprint-skipped), and
  `planner.Agy.exec` stages the final merged bundle once after `Agy.Hydrate`.
- **Opt-in MCP discovery and strict `--settings` scoping:** standalone and
  enabled plugin-bundled MCP discovery (`agy mcp list`, `agy plugin list`, and
  `mcp_config.json`) discards all `command`, `url`, `headers`, and `env` values,
  intersects active servers with cached tool schemas, parses standard MCP
  `annotations.readOnlyHint`/`destructiveHint` alongside conservative read-only
  name classification, scrubs descriptions via [secretscan](/modules/secretscan.md),
  and keeps every tool OFF by default in `orchestrator.json` and `0600`
  `hydrator-mcp.json`. `agy.HydratorSettings` (empty-dir mode) and
  `agy.HydratorSettingsWithScope` (post-route shared-checkout mode) grant only
  exact `mcp(<server>/<tool>)` allows while omitting `mcp(*)` from `deny`
  (keeping `mcp(*)` denied in `settings.json`, `ReadOnlySettings*`, and
  `SlotSettings*`). Under `HydratorSettingsWithScope`, `read_file` is permitted
  strictly for the single active planning checkout and staged `/tmp/agy-ctx-*`
  read-only context directories (resolving symlinks and macOS `/tmp` `<->`
  `/private/tmp` aliases), while `write_file(*)`, `command(*)`, `read_url(*)`,
  `execute_url(*)`, `download_url(*)`, secret-shaped globs (`.env*`, `**/.env*`,
  `*.pem`, `**/*.pem`, `*.key`, `**/*.key`), `<work>`, `<own>`, and every
  non-checkout sibling under `<state>` (including sibling `plan-*` directories
  and `plan-*/git`) stay explicitly denied.
- **Unified post-route shared-checkout hydration:** `hydrator.AgyMCPRunner`
  runs orchestrator-side under `proc.CleanEnv` with `--sandbox` (when enabled),
  strict `--json-schema`, `task.DefaultHydratorModel` (`gemini-helium-high`),
  and a live mid-turn token ceiling (`hydrator.limits.max_tokens`, default
  `500,000`, enforced via `OnProgress` child-context cancellation that fails
  soft into `Bundle.Warnings`). When wired into `planner.Agy` (`serve --shared-user`),
  `Agy.Hydrate` runs post-route inside the single read-only planning checkout
  (leaving `Route` completely hydration-free on ticket intake + `REPO-FILES`),
  sharing the checkout path, `BaseSHA`/`CloneURL`, and tracked `REPO-FILES`
  index so native blob lookups and MCP queries are codebase-aware; `planner.Agy`
  verifies `HEAD` and `repo.Changed` via `checkReadOnly` immediately after
  hydration before staging the final merged bundle once for triage/planning. Prompts wrap scrubbed cached tool descriptions
  (`TOOL-DESCRIPTIONS`), ticket metadata (`TICKET`), bounded `secretscan`- and
  `URLUserinfo`-scrubbed `NATIVE-CONTEXT` (including a compact 1-line prior-MCP
  index), optional bounded `DISCUSSION`, tracked `REPO-FILES`, and
  `UNRESOLVED-LINKS` in separate fresh
  randomized untrusted-data fences alongside the validated exact `server/tool`
  allowlist and trusted repository names. Every globally enabled read-only MCP
  tool handles both verbatim `UNRESOLVED-LINKS` and scoped technical queries
  (supporting `1 search/discovery call + 1-2 targeted detail fetches` within the
  same allowlisted server) while continuing to forbid `search_web` and
  second-hop crawling of untrusted URLs found inside MCP responses, instructing
  PII and credential redaction, verifying active allowlisted `server/tool`
  attribution and verbatim `UNRESOLVED-LINKS` matching for any returned `url`,
  scrubbing every title, reference, body, and soft-failure warning via
  [secretscan](/modules/secretscan.md) and `ctxbundle.URLUserinfo`, and gating
  re-runs on a SHA-256 `Bundle.MCPFingerprint` over ticket metadata, target and
  candidate repos, formatted discussion, non-MCP native items and non-overflow
  attachments,
  `UnresolvedLinks`, configured `limits.MaxTokens`, and enabled tools
  (persisted on both uncapped and `"capped"` passes when attachment staging
  succeeded, so raising `max_tokens` invalidates and retries cleanly).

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
  orchestrator is re-verified; installing the worker and agy's permissions
  where it can't write them narrows the rest.
- **What `agent-runner` can read.** Its own sign-ins, to agy and CodeRabbit,
  are within reach of the code its checks run (the worker denies `mcp(*)` and
  runs no MCP tools, so `agent-runner` needs no MCP keys, though any extra
  files placed in its home remain readable to checks). So is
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
