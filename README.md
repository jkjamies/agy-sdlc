# agy-sdlc

A framework that connects ticket sources (GitHub Issues and Jira) to GitHub repos.
- **When it runs:** for a ticket assigned to Jason and labeled `AGY`.
- **What it does:** it turns the ticket into work and has [Antigravity](https://antigravity.google) (`agy`) make the change. It verifies the change with the repo's own checks and a CodeRabbit review.
- **What it delivers:** a pull request. It then iterates on the reviews that pull request receives.

Target repos stay unchanged. Everything the framework knows about a repo lives
here, in `config/repos/`.

| Part | Job | Status |
| --- | --- | --- |
| Ticket source adapters | Find the work: GitHub Issues and Jira | Step 3 |
| Orchestrator (ADK) | Decide when to start and what the work is; track state and rounds | Step 3 |
| Worker | Do the work on a Mac: `agy` edits; the worker checks, reviews and iterates | Step 1 |
| **Publisher** | **Open the PR as a GitHub App, with the ticket key in the title** | **Step 2** |
| **Resolver** | **Turn review threads into fix rounds, up to a cap, then `needs-human`** | **Step 2** |

## The worker

```sh
go build -o bin/agy-worker ./cmd/agy-worker
./bin/agy-worker run --task examples/tasks/kodalitywasm-sitemap-lastmod.json
```

For each task (see `internal/task`), the worker:

1. Clones the repo at the base branch into `~/.agy-sdlc/work/<task-id>`, with
   the git directory under `~/.agy-sdlc/state/<task-id>/git`, outside anything
   the agent can write. It then runs the repo's setup and fingerprints every
   protected path on disk.
2. Runs `agy -p` headless with a brief. The brief points at the repo's own
   instruction files (`AGENTS.md`, `CLAUDE.md` or `GEMINI.md`) and fences the
   ticket text, using a random marker, as data rather than instructions.
3. Decides for itself whether the agent's run can be trusted. Headless `agy`
   can report `SUCCESS` after auto-denying a tool or without structured output,
   so the worker checks for both and reads the actual working tree. HEAD must
   not move, and no protected path may change, whether by git's view or by the
   on-disk fingerprints.
4. Runs the repo's checks with a scrubbed environment, then checks the
   protected paths again: the checks run code the agent may have changed.
   It scans the changed files for credentials, since the review is where the
   change first leaves the machine. Next it runs `coderabbit review --agent`,
   which is trusted only when it completed in full. Blocking findings or a failed check go back into the same
   `agy` conversation, at most `max_fix_rounds` times.
5. Checks the final patch's file list against the protected paths once more,
   then writes `result.json`, `change.patch` and the logs to
   `~/.agy-sdlc/state/<task-id>/out`.

Exit codes, for every command: `0` done (ready for a PR, published, or
nothing to do), `2` needs a person, `1` failed.

The agent only ever edits files. It never commits, pushes or runs CodeRabbit,
and the worker makes every decision about the change.

### What the machine needs

- `agy` signed in, with these rules in `~/.gemini/antigravity-cli/settings.json`:

  ```json
  { "permissions": { "allow": [
    "write_file(/Users/<you>/.agy-sdlc/work/)",
    "command(regex:^npm run okf$)"
  ] } }
  ```

  - Headless runs can't write files without the `write_file` rule. It must
    cover the work root only: the git directories and outputs live under
    `~/.agy-sdlc/state`, which the agent must not be able to write.
  - The command rules must cover exactly the checks the repo config marks
    `agent_may_run`. A denied command can end the agent's turn with no output.
  - The agent doesn't need git. A `git diff` rule isn't read-only:
    `--output`, `--no-index` and `--ext-diff` all reach beyond the tree.
  - Keep checks that can't run inside agy's `--sandbox` off `agent_may_run`;
    the worker runs them itself. That includes KodalityWasm's Vite-based
    `check` and `build`, which need to write `node_modules/.vite`. When a
    sandboxed command fails, agy asks to re-run it outside the sandbox,
    headless mode denies that, and the turn ends.
  - Keep `~/.agy-sdlc` out of `trustedWorkspaces`.
- `coderabbit` signed in. Every review counts against the account's hourly CLI
  quota: 3 an hour on the Free plan. A task can use up to `max_fix_rounds + 1`
  reviews.
- `git` access to the target repo, plus the repo's own toolchain (Node 22 for
  KodalityWasm).
- For `publish` and `resolve`: the GitHub App's config and key, described
  under [The GitHub App](#the-github-app).

### What the checks can reach

The repo's checks run code the agent may have written. The worker gives them
a scrubbed environment with no SSH agent and no tokens, and points git at the
trusted directory. They still run as the worker's macOS user, though, and so
does `publish`, whose GitHub App key sits on that user's disk. A planted check
could read the key.

agy itself runs sandboxed with its network blocked, and the credential scan
stops a plain copy of the key from leaving through the patch or the review.
An encoded copy would get past it. So the worker belongs under its own user,
with no credentials worth taking, before it runs tickets written by other
people. The App key then stays with the user that publishes.

## Publishing and review rounds

```sh
./bin/agy-worker publish --task examples/tasks/kodalitywasm-sitemap-lastmod.json
./bin/agy-worker resolve --repo kodalitywasm --pr 51
```

`publish` turns a result the worker marked `ready_for_pr` into a pull request
authored by the GitHub App:

1. It mints an installation token limited to the one repo, which lasts an hour.
2. It fetches the base commit into a fresh directory, never the agent's
   checkout, and applies the patch there. It checks the protected paths again,
   and scans every changed file for credentials.
3. It commits as the App's bot user and pushes to `agy/<ticket key>`. The push
   only creates a branch: if `agy/<key>` already exists, it fails rather than
   overwrite it.
4. It opens the pull request with the ticket key first in the title, so Jira's
   GitHub integration links it, and requests the owner's review.
5. It writes `published.json`, which stops a second publish of the same task.

The pull request quotes text that people and the agent wrote: the ticket
title, the agent's summary, and CodeRabbit's findings. That text can't act on
GitHub:
- Mentions are broken, so they can't notify anyone or command a bot.
  `@coderabbitai ignore`, for example, would skip CodeRabbit's review.
- Quoted text goes in code blocks, where GitHub doesn't act on closing
  keywords or links.
- Square brackets never reach a commit message, so `[skip ci]` can't switch
  the checks off.

`resolve` runs one review round on an agent's pull request. It acts only on
open pull requests the App opened from an `agy/` branch in the same repo, on
threads that the owner or CodeRabbit started. A thread counts while it is
unresolved and the agent doesn't have the last word in it. Other people's
comments are ignored.

- **Unanswered threads:** the worker runs a resolve task on the pull request's
  branch, from its current head. If the change verifies, it is pushed as one
  commit with an `Agy-Round: N` trailer. The push lands only if the branch is
  still at the commit the agent worked from. Each fixed thread gets the reply
  `Fixed in <sha>.`, and nothing else: CodeRabbit learns from replies, and
  people teach it, not agents.
- **Threads the agent disagrees with:** the pull request is labeled
  `needs-human` and assigned to the owner. A comment quotes the agent's
  reasons.
- **The cap:** after `max_rounds` fix rounds (3) since the owner's last
  review, the pull request is labeled and assigned the same way, and nothing
  more runs on it. A new review from the owner starts the count again and
  takes the label off.

Rounds are counted from the `Agy-Round` trailers on the branch, so no state is
kept outside GitHub. Each run takes a lock per pull request, and only one
agent runs on the machine at a time.

### The GitHub App

Create it once, under your account's **Settings → Developer settings → GitHub
Apps**:

- **Repository permissions:** Contents, Issues and Pull requests set to
  **Read and write**. Everything else stays at no access, Workflows included,
  so the App can't change CI.
- **Webhook:** off until the orchestrator needs events.
- **Installation:** only the pilot repos.

Then save the key and the config. The config isn't secret; the key is.

```sh
mkdir -p ~/.agy-sdlc/secrets && chmod 700 ~/.agy-sdlc/secrets
mv ~/Downloads/<app>.*.private-key.pem ~/.agy-sdlc/secrets/github-app.pem
chmod 600 ~/.agy-sdlc/secrets/github-app.pem
```

`~/.agy-sdlc/github-app.json`:

```json
{
  "client_id": "Iv23li...",
  "private_key": "~/.agy-sdlc/secrets/github-app.pem",
  "owner": "<your login>",
  "review_bots": ["coderabbitai[bot]"]
}
```

`max_rounds` (3) and `cap_label` (`needs-human`) are optional. The worker
refuses a key file that other users can read.

## Layout

```text
cmd/agy-worker/        the CLI: run, publish, resolve
internal/task/         the run contract: Task in, Result out
internal/repoconfig/   per-repo config: setup, checks, instruction files, protected paths
internal/agy/          headless agy runs and when to trust them
internal/coderabbit/   the CodeRabbit agent-mode NDJSON stream and when to trust it
internal/gitx/         the git operations the worker does itself, against a git directory the agent can't write
internal/proc/         process groups and scrubbed environments for everything the worker starts
internal/run/          the loop
internal/githubapp/    GitHub App sign-in: short-lived tokens for one repo
internal/publish/      push, open the PR, reply, hand off; and the text they post
internal/resolve/      whether a pull request's threads start a fix round
internal/secretscan/   credentials a change adds
internal/lock/         one run per task or pull request, one agent per machine
config/repos/          one JSON file per target repo
examples/tasks/        hand-written tasks for trying the worker
```
