---
type: Package
title: layout
description: Separate work and state directory roots for tasks, covering path containment checks without symlink or case evasion and per-task output layout.
tags: [layout, paths, containment, platform]
resource: internal/platform/layout
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: agent:antigravity, at: 2026-11-20T17:25:00Z }
---

# layout

`internal/platform/layout` defines the separate work and state directory roots
and containment checks shared across the worker and orchestrator planes without
creating a cross-layer dependency on [run package](/modules/run.md).

## API

- `New(work, state)` creates both roots and resolves them to real absolute
  paths. It refuses any arrangement where one is inside the other, as `Overlap`
  judges it, and fails closed on any error.
- `Within(path, dir)` and `Overlap(a, b)` go by what paths name, not how they are
  spelled. Each ancestor of the path, as written and with links resolved, is
  matched against the directory by identity, so no link, mount, firmlink or
  difference of case on a case-insensitive disk hides one inside the other, and
  `/` holds everything. A path that doesn't exist yet is judged by its nearest
  ancestor that does. The orchestrator uses them to keep what it trusts out of
  the work root ([Security](/standards/security.md)).
- `Layout.For(id)` returns `Paths` with a task's checkout (`Checkout`), its own
  state directory (`State`), and the git (`GitDir`) and output (`Out`)
  directories in it, with lowercased task names. Once a run's result is
  written, `run` removes its checkout and git directory unless
  `Layout.KeepCheckout` says to leave them.
- Shared private permission modes (`DirMode` `0o700`, `FileMode` `0o600`,
  `PrivatePermMask` `0o077`) and on-disk state directory/file names
  (`HomeDirName` `".agy-sdlc"`, `LocksDir` `"locks"`, `TableDir` `"table"`,
  `LogsDir` `"logs"`, `PlansDir` `"plans"`, `ResultFile` `"result.json"`,
  `TempFilePattern` `".tmp-*"`) are centralized as exported constants so every
  layer shares them without duplicating literals.
