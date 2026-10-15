---
type: Platform-Package
title: gitx
description: The git operations the worker performs itself, against a git directory the agent can't write, with every way config could run a program switched off, and the copy of each repo kept between runs, held to the commit the remote names.
tags: [git, hardening, worker]
resource: https://github.com/jkjamies/agy-sdlc/tree/main/internal/gitx
sensitivity: internal
bundle: agy-sdlc
status: stable
generated: { by: claude-code/claude-opus-5-5, at: 2026-10-15T14:16:00Z }
---

# gitx

The agent never writes to git. It leaves its change in the working tree, and
the worker reads and packages it with `internal/gitx`.

## Why the git directory is elsewhere

The agent can write anything in the work tree, including a `.git` file or
directory, and the worker's git runs outside agy's sandbox. A planted
`.git/config` with `core.fsmonitor` or `diff.external` would run a program the
next time the worker ran `git status`. So:

- `Clone` makes a shallow clone of one branch with `--separate-git-dir`,
  putting the git directory under the state root, which the agent can't write.
- Every command names `--git-dir` and `--work-tree` explicitly, so whatever
  the work tree's `.git` now says is never read. `Reach`, which reads a
  remote with no checkout, names `GIT_DIR=/dev/null`: `ls-remote` would
  otherwise read the config of a repository around its working directory,
  where `clone` doesn't look for one.
- Every command passes `-c core.fsmonitor=false -c core.hooksPath=/dev/null`,
  and runs with `GIT_CONFIG_NOSYSTEM=1` and `GIT_CONFIG_GLOBAL=/dev/null`.
- Diffs pass `--no-ext-diff --no-textconv --no-color` and fixed `a/` and `b/`
  prefixes, so neither config nor attributes change their output.

`Repo.Env()` gives a child process, such as a check or the CodeRabbit CLI,
the same trusted directory and settings through its environment.

## Operations

| Function | Does |
|---|---|
| `Clone(ctx, url, branch, repo)` | the shallow clone. It and `Reach` alone pass the SSH agent through, to reach the remote: `SSH_AUTH_SOCK` and `SSH_AGENT_PID`, and nothing else. A test clones a local repository and holds it to one commit of one branch, with the git directory apart |
| `Reach(ctx, url, branch)` | that `url` can be read, and has `branch`, read as `Clone` reads it: with the SSH agent alone, no git config, and a branch of exactly that name. `ls-remote` matches the ends of names, so `refs/x/refs/heads/main` would answer for `main`, and a pattern for any branch. A missing branch is `ErrNoBranch`. The doctor's check of each repo's remote ([doctor](/modules/doctor.md)) |
| `Redacted(url)` | `url` with any user and password hidden, for a message. A failed command's error names its arguments this way, as git hides them in what it says itself |
| `HeadSHA(ctx)` | the commit HEAD points at, in the trusted directory |
| `Changed(ctx, base)` | every path that differs from `base`, whether committed, staged or not, plus untracked files that aren't ignored. Renames show as a deletion and an addition, so both paths are checked |
| `Patch(ctx, base)` | stages everything and returns a binary diff against `base`, with its file list |
| `Blob(ctx, rev, path)` | a file's content at `rev`, or nothing when no file is there. It uses literal pathspecs, so a name like `:/x` is a name rather than pathspec magic |

Ignored files appear in none of these, which is why the worker also
fingerprints protected paths on disk ([run package](/modules/run.md)).

## The copy kept of each repo

`Copies.Clone(ctx, url, branch, repo)` is what the worker clones with
([worker](/modules/worker.md)). It does what `Clone` does, one commit of one
branch into the run's own git directory, through a copy of the repository
kept between runs, so a run fetches only what changed since the last one.

- **Where:** each copy is a bare, shallow repository in `<state>/copies/`,
  named for the repository and a hash of its URL, under the state root,
  out of agy's reach. Removing one is safe: the next run makes it again.
- **One run at a time** uses a copy, under its lock, `copy-<name>`
  ([lock](/modules/lock.md)).
- **Before each run:**
  1. The remote is asked which commit the branch is at, by `ls-remote`
     naming no repository, so nothing in the copy has a say in the answer.
     When the remote can't say, the run fails and the copy is kept.
  2. The copy is made if it is missing, or if what is there isn't a real
     directory holding a repository, such as a link, or one holding a link
     where git writes, in `objects/` or `refs/`.
  3. Its config is written afresh, and its alternates and grafts removed.
  4. One commit of the branch is fetched by URL into the branch's own ref,
     forced, with the SSH agent passed through as for `Clone`. It must
     bring the commit the remote named.
  5. The run's clone is made from the copy through a `file://` URL, so git
     copies each object through its transport, checking it against its
     name.
  6. The clone's `origin` is set back to the URL, for whatever asks the
     checkout where it came from, such as the CodeRabbit CLI.
  7. The clone's HEAD must be the commit the remote named.
- **Anything wrong makes the copy again:** when any step after the first
  fails, the copy is removed, the remote asked again, and every step runs
  once more from scratch, which is what a fresh clone does.
- **Over https, SSH or a path alone.** A URL over any other protocol, such
  as `git://` or a remote helper's `<name>::`, is refused: those can name a
  program to run, through git's proxy setting or the helper itself.
- **The fetch's own settings win.** Its command line sets the SSH command,
  askpass, the credential helpers and the upload-pack program, and git reads
  its command line after the config. `GIT_ALLOW_PROTOCOL` allows the URL's
  own protocol alone, whatever the config says.
- **Within the clone's ten minutes.** The remote's answer, the fetch and the
  local clone share the time a run gives its clone. A copy's first fetch
  brings one commit whole, as a fresh clone does, and later ones what
  changed. When the time runs out, nothing is tried again.

*Why nothing in the copy is trusted:* the repo's checks run as the same user
as the worker, so they could have written the copy between runs, and a
process that outlived its check could write it during one, in the moment
between its config being written and the fetch reading it. A config could
name a program for git to run, or redirect the fetch with `insteadOf`;
alternates could send git to other objects; an object could hold other
content than its name says; the branch could move. The answers:
- the commit comes from the remote's own answer, asked outside the copy;
- the fetch overrides each setting known to run a program;
- the transport checks each object;
- the clone must hold the commit the remote named.

Tests plant each of them, the late config and the moved branch too. The run
still gets a git directory of its own, as before, so nothing of the copy's
but checked objects reaches it.
