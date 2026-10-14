# agy-sdlc

A framework that connects ticket sources (GitHub Issues and Jira) to GitHub
repos.
- **When it runs:** for a ticket assigned to its owner and labeled `AGY`.
- **What it does:** [Antigravity](https://antigravity.google) (`agy`) makes the
  change on a Mac, and the repo's own checks and a CodeRabbit review verify it.
- **What it delivers:** a pull request authored by a GitHub App. It opens as
  a draft, asks CodeRabbit to review it, and goes ready for the owner's
  review once CodeRabbit has had its say. Review threads on it become fix
  rounds, up to a cap, and then go to a person. Each run has a budget of
  tokens, CodeRabbit reviews and time, and each ticket a cap on the tokens
  and reviews of all its runs.

Target repos stay unchanged. Everything the framework knows about a repo lives
here, in `config/repos/`.

| Part | Job | Read |
| --- | --- | --- |
| Worker | `agy` edits; the worker runs the checks and the review, and feeds failures back | [run](okf/workflows/run.md) |
| Publisher | Opens the pull request as the GitHub App, or pushes a fix and answers its threads | [publish](okf/workflows/publish.md) |
| Resolver | Turns review threads into fix rounds, up to a cap, then hands off to `needs-human`; takes a draft out of draft once CodeRabbit has had its say | [resolve](okf/workflows/resolve.md) |
| Orchestrator | Polls GitHub Issues and Jira, hands tasks to the worker, publishes, links the ticket, and runs review rounds | [orchestrate](okf/workflows/orchestrate.md) |

## Quick start

```sh
go build -o bin/ ./cmd/...

./bin/agy-orchestrator serve        # finds tickets and drives the work; holds the App key
./bin/agy-worker serve --shared-user   # runs the agent; today as the owner, later as agent-runner

# or one step at a time, by hand:
./bin/agy-worker run --task examples/tasks/kodalitywasm-sitemap-lastmod.json
./bin/agy-worker publish --task examples/tasks/kodalitywasm-sitemap-lastmod.json
./bin/agy-worker resolve --repo kodalitywasm --pr 51    # plans a fix round
```

`run` and `serve` refuse to start as a user that can read the GitHub App's
key. On a single-user pilot, pass `--shared-user` to accept that risk. With
the worker as its own user, it reaches the orchestrator through a socket:
`serve --worker-socket` on one side, `serve --connect` on the other.
[Machine setup](okf/tooling/machine-setup.md) covers what the machine needs:
agy's permissions, CodeRabbit, the GitHub App and its key.

## Knowledge

The framework's knowledge, for people and agents alike, lives in the
[`okf/`](okf/index.md) bundle, in the Open Knowledge Format v0.2.
[`AGENTS.md`](AGENTS.md) is the entry point for coding agents. Start with
[what this is](okf/orientation/what-this-is.md) and
[security](okf/standards/security.md). Where the build stands is in
[`ROADMAP.md`](ROADMAP.md).

```text
cmd/agy-orchestrator/  tick, serve, list, retry, approve
cmd/agy-worker/        run, publish, resolve, serve
internal/              the packages, one concept each in okf/modules/
config/repos/     one JSON file per target repo
examples/tasks/   hand-written tasks
okf/              the knowledge bundle
```
