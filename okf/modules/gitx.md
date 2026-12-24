---
type: Package
title: gitx
description: The git operations the worker performs itself, against a git directory the agent can't write, with every way config could run a program switched off, and the copy of each repo kept between runs, held to the commit the remote names.
tags: [git, hardening, worker]
resource: internal/platform/gitx
sensitivity: internal
bundle: agy-sdlc
status: draft
generated: { by: human:jkjamies, at: 2026-10-15T14:16:00Z }
verified: { by: human:jkjamies, at: 2026-11-10T22:00:00Z }
---

# gitx

The agent never writes to git. It leaves its change in the working tree, and
the worker reads and packages it with `internal/platform/gitx`, organized across
eight files: `gitx.go` (core repo ops, `TrackedFiles`, `PatchWithTree`, symlink
helpers), `copies.go` (hardened bare repo mirrors, `Copies.Blob`, and
`Copies.RepoMetadata`), `https.go`
(host-scoped HTTPS mirror fetch/deepen/reach, offline `file://` clones, and
shallow git bundle helpers), `ssh.go`,
`merge.go`, `merge_conflicts.go`, `merge_diffs.go`, and `merge_verify.go`.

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
  and runs with `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`, and
  `GIT_TERMINAL_PROMPT=0` (`copyEnv` also adds `GIT_NO_REPLACE_OBJECTS=1`,
  initializes bare copies with `--template=`, and fetches with
  `--no-tags --no-recurse-submodules`).
- Diffs pass `--no-ext-diff --no-textconv --no-color` and fixed `a/` and `b/`
  prefixes, so neither config nor attributes change their output.

`Repo.Env()` gives a child process, such as a check or the CodeRabbit CLI,
the same trusted directory and settings through its environment.

## Operations

| Function | Does |
|---|---|
| `Clone(ctx, url, branch, repo)` | the shallow clone. Remote operations (`Clone`, `Reach`, `Copies.Clone`, `EnsureCommit`, and `PrepareMerge*`) pass the SSH agent through (`SSH_AUTH_SOCK` and `SSH_AGENT_PID`, nothing else). A test clones a local repository and holds it to one commit of one branch, with the git directory apart |
| `Reach(ctx, url, branch)` / `ReachHTTPS(ctx, url, branch, auth)` | that `url` can be read, and has `branch`, read as `Clone` reads it (with the SSH agent alone for `Reach`, or with host-scoped `GIT_CONFIG_COUNT=1` `http.<origin>/.extraheader`, `GIT_ALLOW_PROTOCOL=https`, `http.followRedirects=false`, zero `SSH_AUTH_SOCK`, and error scrubbing for `ReachHTTPS`), no git config, and a branch of exactly that name. `ls-remote` matches the ends of names, so `refs/x/refs/heads/main` would answer for `main`, and a pattern for any branch. A missing branch is `ErrNoBranch`. The doctor's check of each repo's remote ([doctor](/modules/doctor.md)) |
| `Redacted(url)` | `url` with any user and password hidden, for a message. A failed command's error names its arguments this way, as git hides them in what it says itself |
| `HeadSHA(ctx)` | the commit HEAD points at, in the trusted directory |
| `Changed(ctx, base)` | every path that differs from `base`, whether committed, staged or not, plus untracked files that aren't ignored (and any ignored files introduced by the prepared merge). Renames show as a deletion and an addition, so both paths are checked |
| `TrackedFiles(ctx)` | sorted list of unique repository-relative tracked paths (`git ls-files -z`) from the index in `GitDir`, used by headless `planner.Agy` (`REPO-FILES`) to avoid filename guessing without enabling shell commands |
| `Patch(ctx, base)` / `PatchWithTree(ctx, base)` | stages everything (plus any ignored files introduced by the prepared merge) once, captures the staged index as a tree object (`git write-tree`), and diffs `base` against that normalized tree SHA to return a binary patch, its file list, and (for `PatchWithTree`) the captured tree SHA from that single snapshot |
| `Apply(ctx, patchFile)` | applies `patchFile` to `WorkTree` with `git apply --whitespace=nowarn` against the isolated `--git-dir` and `--work-tree` under `proc.CleanEnv` (resolving `patchFile` to an absolute path first), used when `run.Execute` seeds a resumed task from its saved `change.patch` ([run package](/modules/run.md)) |
| `InspectPatch(ctx, base, patchFile)` / `CommitPatch(ctx, base, patchFile)` | stages `patchFile` into a temporary `GIT_INDEX_FILE` rooted at `base` (`git read-tree` plus `git apply --cached --whitespace=nowarn`) and inspects the staged diff (`git diff --cached --raw --full-index -z --no-renames` plus `cat-file blob`) without touching `WorkTree`, the real index, or `HEAD`, exposing every patched path, mode and added content regardless of `.gitignore`; `CommitPatch` also writes the staged tree and a deterministic synthetic commit object parented at `base` so a saved checkpoint patch can be 3-way merged onto an advanced base branch ([run package](/modules/run.md)) |
| `Blob(ctx, rev, path)` | a file's content at `rev`, or nothing when no file is there. It uses literal pathspecs, so a name like `:/x` is a name rather than pathspec magic |
| `TargetBlobs(ctx, rev, paths)` | resolves paths at `rev` using batched (`gitArgBatch`) `--literal-pathspecs ls-tree -t -z --full-tree <rev> -- <paths...>` queries (`-t` emits tree entries even when recursing into descendant pathspecs in the same batch, filtering output to the requested paths), returning `map[string]TargetEntry` with 40-hex `BlobSHA` for regular files (`TargetBlob`, mode `100644`/`100755`) while distinguishing directories, symlinks (`120000`), and submodules (`160000`) (`TargetNonBlob`) from absent paths (`TargetAbsent`) |
| `EnsureCommit(ctx, url, baseRef, commitSHA, currentBaseSHA)` / `EnsureCommitOffline(ctx, bareDir, commitSHA, currentBaseSHA)` | fetches `baseRef` with progressive deepening (and a direct-commit fallback when `commitSHA` is not yet local) until `commitSHA` and `currentBaseSHA` share a complete merge base in `GitDir`; `EnsureCommitOffline` (and `Copies.EnsureCommitOffline`) fetches pinned `refs/agy/commits/<sha>` refs strictly offline from a local bare mirror over `file://` with `GIT_ALLOW_PROTOCOL=file` and no `SSH_AUTH_SOCK` ([run package](/modules/run.md)) |
| `PrepareMerge(...)` / `PrepareMergeWithHeld(...)` / `PrepareSeedMerge(...)` / `PrepareMergeOffline(...)` / `PrepareSeedMergeOffline(...)` | fetches `headRef` (`headSHA`) and `baseRef` (`baseSHA`) with progressive deepening until a complete merge base is reached (or, for the `*Offline` variants and `Copies.PrepareMergeOffline`/`PrepareSeedMergeOffline`, strictly offline over `file://` from the local bare mirror or unpacked bundle without `SSH_AUTH_SOCK`, continuing past shallow cuts reachable above `merge-base` or criss-cross multiple merge bases, and rejecting incomplete shallow history when `url` is empty or deepening leaves history incomplete), runs a non-committing 3-way merge in a scratch repository sharing `GitDir`'s objects and `shallow` boundary, maps moved-aside `~` file/directory conflict names back to their original paths and returns `ProtectedConflicts` before `WorkTree` is modified if any conflicted path matches `protectedFn`, and otherwise captures expected post-merge blobs of all hard-protected paths (`ProtectedBlobs`) and—for `PrepareMerge` and `PrepareMergeWithHeld`—clean conflict-free review-held paths (`HeldBlobs`, via `heldFn` or `Repo.HeldFn`, recording `"conflict"` sentinels in `HeldBlobs` for conflicted review-held paths so any conflict resolution on a review-held path is flagged for owner review), `CleanTreeSHA` (when conflict-free), `ConflictMarkerSizes` (`headSHA`'s index `conflict-marker-size` per conflicted path—the width `git merge` writes before incoming `.gitattributes` changes land), `ConflictSeparators` (per known text-conflict path that had conflict-introduced exact-width `=` separators in the prepared merge, recording the combined parent separator capacity across outside-conflict lines and both parents' conflicted hunks plus each conflict separator's neighboring lines and parent separator contexts without allocating strings sized by `conflict-marker-size`), and `MarkerlessConflicts` (initial post-merge and head-side blob state for conflicted paths without text conflict markers, such as binary conflicts), updates only `WorkTree` (leaving `GitDir`'s `HEAD` and index at the checkout's starting commit—`headSHA` for `PrepareMerge`, `baseSHA` for `PrepareSeedMerge`—preserving untracked setup artifacts, and recording ignored paths present in the prepared merge beyond that starting commit), and writes pre-chunked (`<= 40 KiB` and `<= 700` lines per chunk) unified diffs of Change B (`MergeBase..headSHA` or `MergeBase..seedCommitSHA`) and Change A (`MergeBase..baseSHA`, isolating single-file diffs `> 32 KiB`, withholding any file diff or chunk that matches a [secretscan](/modules/secretscan.md) credential rule behind a rule-only placeholder, and writing control-escaped `index.txt` on multi-chunk diffs) into `diffDir` ([run package](/modules/run.md)) |
| `VerifyProtectedMerge(ctx, base, prep, protectedFn)` / `VerifyHeldMerge(ctx, base, prep, heldFn)` | verifies hard-protected (`ProtectedBlobs`) or review-held (`HeldBlobs`) paths in `WorkTree` and any additional matching paths in `Changed(ctx, base)` (excluding paths already covered by `prep.ProtectedBlobs` so hard-protected precedence matches `PrepareMerge`, and expanding committed repo-internal symlink aliases recorded in `prep.Symlinks`; callers pass the pull request's `headSHA` as `base`) against the expected clean 3-way merge blobs recorded by `PrepareMerge` (treating non-regular special files as deviations without hashing them), so upstream `baseSHA` updates to protected or review-held paths pass through verbatim while hard-protected agent edits are refused and review-held agent edits or conflict resolutions are returned for `Result.ProtectedFiles` |
| `TreeSymlinks(ctx, revs...)` / `TreeSymlinksFold(...)` / `EscapingSymlinks(ctx, revs...)` / `EscapingIndexSymlinksFold(...)` / `ResolveRepoSymlinks(rawLinks)` / `AliasesForPath(realPath, mappings)` / `AliasesForPathBounded(...)` | reads committed `120000` symlink entries across `revs` or the merged index, rejects links that escape the repository root or exhaust the 40-hop limit, resolves repository-internal symlink chains (up to 40 hops, preserving exact resolution alongside optional case-folded lookup), and expands a real repository path into bounded alias paths (`MaxExpandedAliases`, `maxAliasDepth`; protected-path callers use `AliasesForPathBounded` and fail closed when `complete` is false) |
| `TreeSHA(ctx)` / `SymlinkTarget(ctx, rev, rel)` / `ConflictMarkers(ctx, headSHA, baseSHA, paths)` / `ConflictMarkersWithSeparators(ctx, headSHA, baseSHA, paths, sepBaselines)` / `UnresolvedConflicts(ctx, headSHA, baseSHA, prep, paths)` / `EscapePath(s)` | computes the current working tree's root tree hash in a temporary index (used before and after checks to detect an untouched clean 3-way merge), reads an existing symlink target at `rev`, locates any unresolved 3-way conflict markers (opening regular files nonblockingly under `os.Root` and verifying descriptor identity before reading, checking `headSHA`'s `ConflictMarkerSizes` width recorded by `PrepareMerge` alongside each path's current `conflict-marker-size` or `>= 7` width so incoming or post-merge `.gitattributes` changes cannot hide prepared markers, and—for known text-conflict paths in `prep.ConflictSeparators` or `sepBaselines`—flagging leftover conflict-introduced exact-width `=` separator lines via recorded `MarkerSize`, conflict-hunk context evidence, deduplicated `Parents` contexts, or excess above the combined parent capacity so leftover conflict separators are caught even after `<<<<<<<`/`>>>>>>>` are removed without false positives on valid Markdown resolutions retaining headings from both parents; `ConflictSeparator.HashedSnapshot`, `NewHashedConflictSeparator`, `ConflictSeparator.AdaptForBase` (recording updated upstream separator contexts in `Parents` and matching by heading line `Before` so added or 1-for-1 replacement headings increase `MaxParentLines` without inflating capacity for neighboring body-text edits), and `CombineConflictSeparators` (merging same-width baselines while preserving distinct marker widths as separate entries sorted by `MarkerSize`) support SHA-256-hashed checkpoint persistence, upstream base-change adaptation, and dual-conflict merging without storing raw source lines) not already literal in `headSHA` or `baseSHA`, flags any `MarkerlessConflicts` path still left at its post-merge or `headSHA` blob state (hashing regular files from the verified `os.Root` descriptor's bytes and reading symlinks via `os.Root.Readlink`), and escapes control characters in repository paths before single-line index or prompt formatting |
| `DiffTreePaths(ctx, fromTree, toTree)` | SHA-validates `fromTree` and `toTree`, returns `nil, nil` when equal, and runs `git diff --name-only -z --no-renames` with `diffArgs` to return sorted unique repository-relative paths that differ between two trees (used by [validator](/modules/validator.md)'s `needsMergeSetupRefresh`) |
| `TreeFiles(ctx, rev)` | validates `rev` (non-empty, does not start with `-`) and runs `git ls-tree -r -z <rev>`, returning sorted unique repository-relative regular file paths (mode `100644`/`100755` blobs, skipping symlinks and submodules) without reading the working tree (used by [flow](/modules/flow.md)'s `discoverPRTemplatesAtBase`) |
| `DiffStat(ctx, fromRev, toRev)` | validates both revisions (non-empty, do not start with `-`) and runs `git diff --stat --no-color --no-ext-diff --no-textconv <fromRev> <toRev> --` via the hardened git helper (used by [flow](/modules/flow.md)'s `collectDiffStat`) |
| `WriteReviewDiff(ctx, baseSHA, treeSHA, diffDir)` / `ReviewDiff` / `WriteChunkManifest(b, diffDir, chunks)` | unlinks any prior `review-*` files in `diffDir`, runs `git diff` with `diffArgs`, `-M`, `-C`, `baseSHA`, `treeSHA`, and `--`, parses 100% pure renames and copies (`rename to` / `copy to`) alongside hunk diffs, scrubs file paths and diff bodies through [secretscan](/modules/secretscan.md), writes `0400` chunk files (`review-NNN.diff`) and a multi-chunk `0400` `review-index.txt` surfacing escaped `rename from` / `copy from` origin lines (`rename from <src> -> <dst>`) alongside hunk headers, and formats read-only chunk manifests (`WriteChunkManifest`) shared by [turn](/modules/turn.md) and [validator](/modules/validator.md) |

Unrelated ignored files appear in none of the working-tree diff helpers
(`Changed`, `Patch`), which is why the worker also fingerprints protected paths
on disk and inspects resumed patches in a temporary index via `InspectPatch`
([run package](/modules/run.md)).

## The copy kept of each repo

`Copies.Clone(ctx, url, branch, repo)` is what the worker clones with
([worker](/modules/worker.md)). It does what `Clone` does, one commit of one
branch into the run's own git directory, through a copy of the repository
kept between runs, so a run fetches only what changed since the last one.

- **Where:** each copy is a bare, shallow repository in `<state>/copies/`,
  named for the repository and a hash of its URL, under the state root,
  out of agy's reach. Removing one is safe: the next run makes it again.
- **One run at a time** uses a copy, waiting on its lock, `copy-<name>`, via
  `lock.AcquireWait` ([lock](/modules/lock.md)), so concurrent worker slots and
  read-only triage/planning checkouts targeting the same repository serialize
  cleanly around the bare-mirror fetch and local clone instead of failing with
  `ErrBusy`.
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
- **Read-only local blob lookup (`Copies.Blob`):** takes a **non-blocking**
  `lock.Acquire` on `copy-<name>` (returning `(nil, false)` immediately if a
  clone/fetch holds the lock), validates a 7–64 hex commit/object name
  (`shortOrFullObjectName`), clean repo-relative path, and symlink-free copy
  layout (checking `Copies.Dir` with `os.Lstat`), and resolves
  `rev-parse --verify --end-of-options <rev>^{commit}` → `ls-tree -z --full-tree`
  → `cat-file blob <blobOID>` without touching the network or modifying the
  copy (callers apply byte bounds), serving as a zero-API fast path for native
  GitHub `blob/<sha>` permalink hydration ([hydrator](/modules/hydrator.md)).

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

## Orchestrator-side HTTPS mirrors and offline clones

For repositories configured with credential-free `https://` `clone_url`s
(the default for newly synced repositories), the orchestrator fetches and
deepens `copies/` over HTTPS using each repository's bound GitHub account
token, while `agy-worker` stays 100% token-free and SSH-free:

- **Host-scoped HTTPS auth (`HTTPSAuth`, `NewHTTPSAuth`, `IsHTTPSURL`,
  `HTTPSOrigin`):** plain stdlib value holding a canonical `https://` origin
  (or loopback `http://` in tests, rejecting userinfo and path/query/fragment)
  and a Basic `x-access-token` header value—keeping `gitx` free of `app`,
  `githubapp`, and `githubauth` imports. Every HTTPS git command verifies the
  target URL's origin matches `HTTPSAuth.Origin`, injects `GIT_CONFIG_COUNT=1`
  with `http.<origin>/.extraheader`, forces `GIT_ALLOW_PROTOCOL=https`
  (loopback `http` in tests), `-c http.followRedirects=false`,
  `-c http.lowSpeedLimit=1000`, `-c http.lowSpeedTime=60`, `-c core.askPass=`,
  and `-c credential.helper=`, passes zero `SSH_AUTH_SOCK`/`SSH_AGENT_PID`,
  bounds `ReachHTTPS`, `Copies.FetchHTTPS`, and `Copies.EnsureCommitsHTTPS`
  with finite context deadlines, and scrubs header/base64/token substrings from
  any error.
- **Mirror fetch, deepening, and SHA pinning (`Copies.FetchHTTPS`,
  `Copies.EnsureCommitsHTTPS`, `CopyName`, `ValidMirrorKey`):** fetches branch
  tips or deepens 2-parent merge bases (for `base_sync` and `Resume` seed
  merges) into `<state>/copies/<mirror_key>.git` and pins each required commit
  under `refs/agy/commits/<sha>` so concurrent fetches of a moving branch never
  overwrite a queued task's pinned commit.
- **Offline clones and merges (`Copies.CloneOffline`, `CloneOfflineFromDir`,
  `Copies.EnsureCommitOffline`, `Copies.PrepareMergeOffline`,
  `Copies.PrepareSeedMergeOffline`):** harden the bare mirror config (stripping
  alternates and grafts), fetch only pinned `refs/agy/commits/<sha>` refs over
  `file://` with `GIT_ALLOW_PROTOCOL=file` and no `SSH_AUTH_SOCK` (passing
  `--update-shallow` alongside `--unshallow` when fetching merge-base history
  from a shallow mirror), set the checkout's `origin` to the clean
  credential-free HTTPS URL, and verify `HEAD == pinnedSHA`.
- **Two-user shallow bundles (`Copies.CreateBundle`, `UnpackBundle`):**
  `CreateBundle` packs only the claimed task's pinned `refs/agy/commits/<sha>`
  refs and computes the minimal sorted subset of `<copy>/shallow` boundary SHAs
  reachable from those commits (never leaking unrelated branches' SHAs);
  `UnpackBundle` unpacks into a fresh hardened bare directory, writes those
  validated shallow boundaries to `shallow`, and restores only validated
  `refs/agy/commits/<sha>` refs for `CloneOfflineFromDir` and offline merges.
- **Read-only routing metadata (`Copies.RepoMetadata`):** reads tracked regular
  files (modes `100644`/`100755`, skipping symlinks and submodules) and bounded
  UTF-8 root identity snippets directly from a verified bare copy without
  fetching or creating a working tree, bounding its `copy-<name>` lock wait and
  git subprocess calls with a finite `15s` default deadline
  (`defaultMetadataTimeout`) so callers on cancellation-only contexts fail fast
  to the checkout fallback when a mirror lock is busy.
