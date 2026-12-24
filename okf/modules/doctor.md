---
type: Package
title: doctor
description: The checks that a machine is ready to run the framework, each saying how to fix what isn't, covering programs, folders, agy's permissions, and what the orchestrator's doctor command adds of its own.
tags: [setup, checks, diagnostics]
resource: internal/orchestrator/doctor
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-11-09T20:30:00Z }
verified: [{ by: human:jkjamies, at: 2026-11-10T22:00:00Z }, { by: agent:cursor, at: 2026-11-12T16:10:00Z }, { by: agent:antigravity, at: 2026-11-14T01:26:00Z }]
---

# doctor

`internal/orchestrator/doctor` checks that a machine is ready to run the framework. Each
check reads files and asks where programs are, changes nothing, and comes
back as a `Result`: a name, `ok`, `warn` or `fail`, what it found, and for
anything but `ok`, how to fix it. `agy-orchestrator doctor` runs them with
checks of its own ([orchestrate](/workflows/orchestrate.md)), and exits 1
when any fails.

## The package's checks

- **`Program(name, fix, optional)`:** the program is on the path. A
  missing one fails, or only warns when it is optional, such as
  terminal-notifier.
- **`Private(path)`:** a framework folder is a real directory of this
  user's that only they can use. A link, which sends what goes there
  elsewhere, or another user's folder fails; one that other users can reach
  warns, with `chmod 700`; one not yet made passes, since it is made
  private.
- **`AgyPermissions(settings, work, root, commands)`:** agy's settings, in
  `~/.gemini/antigravity-cli/settings.json`, give headless runs what the
  worker relies on, and nothing more ([Machine setup](/tooling/machine-setup.md)):
  - `write_file(<work root>/)` must be there, and no write rule may reach
    beyond the work root, where git directories and outputs live;
  - each check a repo config marks `agent_may_run` must have its rule,
    `CommandRule(argv)`: `command(regex:^<argv>$)`, every character taken
    literally, since a denied command can end the agent's turn with no
    result;
  - a command rule that lets agy run git, a shell, or anything at all
    fails. A regex rule is read as a search, as its anchors suggest agy
    reads it, and tried on commands no check is, such as `git status`,
    `/usr/bin/git push --force`, `env git push` and `sh -c id`, and on
    each check with git or a shell chained to it, in case agy hands the
    line to a shell. Any other command rule is read as a prefix, and an
    empty one or `*` as everything. A regex Go can't read, such as one
    with a lookahead, can't be judged, so it fails too. A rule for another
    command no repo config lists warns;
  - a rule of a kind doctor doesn't know, such as `run_shell_command(*)`,
    warns;
  - `mcp(*)` (`MCPDenyRule`) must be in `permissions.deny`, and no `mcp(...)`
    rule may appear in `permissions.allow`. *Why:* unconfigured MCP servers
    default to `ask` in `agy`, which aborts a headless `-p` turn with no
    output (`agy denied mcp`), while denying `mcp(*)` blocks user MCP
    credentials and returns an immediate tool refusal instead;
  - no trusted workspace may hold the framework's folder, `root`, or the
    work root, or be inside either, or a target repo's own agy hooks would
    run. Paths compare as spelled, with `~/` as the home folder and, on a
    Mac, without regard to case;
  - settings that aren't a regular file fail, rather than hang the read.
- **`Inside(path, dir)`:** whether a path, as spelled, is a folder or
  inside it, as a Mac's disks compare names.

## What the orchestrator's doctor adds

`agy-orchestrator doctor [--work DIR] [--agy-settings FILE]` checks, in
order:
1. git, agy and the CodeRabbit CLI, and on a Mac terminal-notifier, and
   the background job `start` installs: none, one that runs this binary,
   one that runs another, which warns, or one whose binary is gone, which
   fails, since it then fails at every login. The CodeRabbit CLI is checked
   only where a repo config resolves `EffectiveReviewProvider()` to
   `"coderabbit"` (skipping repos configured with `review_provider: "agy"`,
   `"off"`, or legacy `coderabbit_off`), and one that can't be read counts as on; then
   it must be on the path and signed in, by `coderabbit auth status
   --agent`, whose `authenticated` field alone is read, never the account
   it names. *Why:* a review that can't run leaves each change a draft for
   the owner, so a CLI that is missing or signed out fails here, where it
   shows, rather than quietly at every run;
   when at least one repository enables `ui_verify` ([uiverify](/modules/uiverify.md)),
   `doctor` dispatches prerequisite checks per enabled provider: for Maestro
   (`provider: "maestro"`), the Maestro CLI (`maestro`), Java 17+, and platform
   tools (`xcrun` on macOS for iOS or warning on Linux; `adb` for Android); for
   Playwright (`provider: "playwright"`), Node 18+ (`node --version`), `npx`,
   and a non-blocking `playwright`/`playwright-core` Node package check for
   deterministic `.pw.json` replay; and for every configured provider MCP server
   (`GlobalConfig.EffectiveMCPServerFor`), verifies the server name appears in
   `agy mcp list` without ever echoing raw `agy mcp list` output (recommending
   `--headless --caps=devtools` for Playwright MCP video recording support);
2. the work root, resolved as `serve` resolves it, links and all, and
   apart from all the orchestrator trusts, as `serve --shared-user` wants
   it: no overlap with the state, the worker's results or the queue; not
   holding the App and orchestrator configs, the login or agy's settings;
   and not the home folder or above it. Where the folders exist they are
   compared by what they name, and where they are yet to be made, as
   spelled;
3. the framework's folders: the configs', the login's, the state, the
   results, the queue and the work root. None may be the home folder,
   which holds more than the framework's files;
4. the App config, and the owner's login: there, the owner's, taken by
   GitHub as the owner's, and renewed first if it is due. A login ending
   within 14 days, judged after the renewal, is a warning, not a failure.
   With the login good, in `app` mode, the App's permissions on each
   installation it reaches: one that can't read checks and commit statuses
   warns, naming its account, since a draft there goes ready without waiting
   for its checks ([resolve](/workflows/resolve.md)), and one that has checks
   and commit statuses but lacks `actions` read warns that fix rounds only see
   check summaries instead of failed GitHub Actions job logs. So does an App
   with no installation the login reaches. In `token` mode, `App permissions`
   warns that permissions are not checked (noting that fine-grained tokens
   have no `Checks` permission, so GitHub Check Runs can go unread and drafts
   can go ready before CI finishes) and reminds the owner to verify Contents,
   Issues and Pull requests read-write, Actions and Commit statuses read-only,
   and Workflows no access on GitHub;
5. the orchestrator config, and that a ticket source (GitHub issues, Jira, or
   `schedules`) takes work: with none, `serve` runs and takes none, so it fails,
   with `repo issues NAME on` and `jira set` to fix it; with every one off, it
   warns, since that may be meant, with `repo issues NAME on` and `jira on`,
   and when Jira is enabled with empty `projects`, it separately warns that no
   new Jira tickets will be taken while already-taken tickets continue. When
   the config doesn't load, agy's permissions are still checked, against no checks;
6. each repo config its sources name (checked concurrently behind a bounded
   8-worker semaphore), read without inferring or saving checks:
   that it loads; that its clone URL names a repo on github.com, where tickets
   are found and published; that its remote has its base branch, read as a
   clone reads it (`gitx.Reach`, checked on every repo in `app` mode and on
   starred, configured or active ticket/schedule repos in `token` mode, warning
   when active Jira projects could route to unstarred synced shells whose
   remotes were skipped), with a fix that suits what failed;
   and that the programs its setup and checks start are on the path, where the
   worker finds them too;
7. agy's permissions, against the work root and every repo's
   `agent_may_run` checks;
8. where configured: Jira's token file, and that Jira takes the token
   (`Myself`); Microsoft Teams webhook file (`e.teamsCheck()`, verifying private
   permissions and `notify.CheckTeamsURL`); the models, as `serve` takes them
   (`models.Config.Validate`), and that Ollama has pulled them (`models.Missing`);
   and each webhook secret, with a fix that makes one private.

Each check that asks the network waits 30 seconds at most. Names and
details are printed without control or format characters, since some
quote what a remote or a config said, and a URL's user and password never
appear. It
changes nothing but the login, which it renews when that is due, as every
command that uses it does.

`agy-orchestrator init` is the doctor's other half. It checks every answer
before it writes anything: its flags, that an App config is there or can
be written, the work root, as above, and the folders, refusing a link,
another user's folder, or the home folder. Then it makes the folders, and
makes private those that aren't, saying which. It writes the first App
config from its flags, and an orchestrator config with no ticket sources,
keeping any already there and saying which flags that left unused, and
lists the rules agy needs, as `agy-rules` does: `write_file(<work root>/)`, the work root resolved, a
`CommandRule` for each check, and `mcp(*)` in `permissions.deny`, naming any repo whose config doesn't load.
