---
type: Platform-Package
title: doctor
description: The checks that a machine is ready to run the framework, each saying how to fix what isn't, covering programs, folders, agy's permissions, and what the orchestrator's doctor command adds of its own.
tags: [setup, checks, diagnostics]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/doctor
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T05:51:00Z }
---

# doctor

`internal/doctor` checks that a machine is ready to run the framework. Each
check reads files and asks where programs are, changes nothing, and comes
back as a `Result`: a name, `ok`, `warn` or `fail`, what it found, and for
anything but `ok`, how to fix it. `agy-orchestrator doctor` runs them with
checks of its own ([orchestrate](/workflows/orchestrate.md)), and exits 1
when any fails.

## The package's checks

- **`Program(name, fix, optional)`:** the program is on the path. A
  missing one fails, or only warns when it is optional, such as
  terminal-notifier.
- **`Private(path)`:** a framework folder is a directory only its owner can
  use. One that other users can reach warns, with `chmod 700`; one not yet
  made passes, since it is made private.
- **`AgyPermissions(settings, work, commands)`:** agy's settings, in
  `~/.gemini/antigravity-cli/settings.json`, give headless runs what the
  worker relies on, and nothing more ([Machine setup](/tooling/machine-setup.md)):
  - `write_file(<work root>/)` must be there, and no write rule may reach
    beyond the work root, where git directories and outputs live;
  - each check a repo config marks `agent_may_run` must have its
    `command(regex:^<command>$)` rule, since a denied command can end the
    agent's turn with no result;
  - a rule that runs git fails, and one for a command no repo config lists
    warns;
  - no trusted workspace may hold the framework's folder, or a target
    repo's own agy hooks would run.

## What the orchestrator's doctor adds

`agy-orchestrator doctor [--work DIR] [--agy-settings FILE]` checks, in
order:
1. git, agy and the CodeRabbit CLI, and on a Mac terminal-notifier;
2. the framework's folders;
3. the App config, and the owner's login: there, the owner's, taken by
   GitHub, renewed first if it is due, and not ending within 14 days;
4. the orchestrator config;
5. each repo config its sources name: that it loads, that its remote has
   its base branch, read as a clone reads it (`gitx.Reach`), and that the
   programs its setup and checks start are installed;
6. agy's permissions, against the work root and every repo's
   `agent_may_run` checks;
7. where configured: Jira's token file, and that Jira takes the token
   (`Myself`); the models, that Ollama has pulled them (`models.Missing`);
   and each webhook secret.

Each check that asks the network waits 30 seconds at most. Names and
details are printed without control characters, since some quote what a
remote or a config said.

`agy-orchestrator init` is the doctor's other half: it makes the folders,
private, writes the first App and orchestrator configs from its flags,
keeping any already there, and lists the permissions agy needs. It checks
every answer before it writes anything.
