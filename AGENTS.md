# agy-sdlc

A repo-agnostic framework that turns a ticket into a pull request. Antigravity
(`agy`) makes the change on a Mac, the target repo's own checks and a
CodeRabbit review verify it, it is published in the owner's name through a
GitHub App and marked as the agent's work, and review threads on the pull
request become fix rounds. A change with no review to cover it, since its
repo turns CodeRabbit off or the review failed, goes up as a draft for the
owner. Two Go binaries:
- `cmd/agy-orchestrator` finds tickets and drives the work. It holds the
  owner's GitHub login, and runs agent code only on a single-user Mac, where
  `serve --shared-user` runs the tasks itself.
- `cmd/agy-worker` runs the agent as a program of its own, for a second
  user: `run` and `serve`, plus `publish` and `resolve` by hand.

## Knowledge — start here

**The framework's knowledge lives in the [`/okf`](okf/index.md) bundle**, in
the Open Knowledge Format v0.2: markdown concepts with YAML frontmatter,
cross-linked. Start at [`okf/index.md`](okf/index.md) and follow links; read
only the concepts a task needs. Before touching the agent, the checks, git or
anything that reaches GitHub, read [Security](okf/standards/security.md).

**Where the build stands,** what is built, in review and next, and what
waits on the owner, is in [`ROADMAP.md`](ROADMAP.md). Concepts track no
status, so it lives outside the bundle.

Read a concept as a claim to verify, not as scripture. The conformance tests
check structure and can't check truth. If a concept is wrong, correct it in
the same commit and log a **Correction**
([OKF format](okf/standards/okf-format.md)).

Everything below holds even when the bundle is never opened. This file is
loaded on its own; the bundle isn't.

## The gate

```sh
make ci                                 # runs static/build/OKF checks in parallel, then cover and race:
gofmt -s -l .                           # must print nothing
go vet ./... && GOOS=linux go vet ./...  # each system's files; GOOS=darwin on Linux
go mod tidy -diff && go mod verify
go test -coverprofile=/tmp/agy-cover.out ./... # Makefile cover uses mktemp; architecture/lint rules + page in Chrome
go run ./tools/covercheck /tmp/agy-cover.out coverage.json && rm -f /tmp/agy-cover.out # no package's coverage under its floor
AGY_BROWSER_TESTS=0 go test -race $(go list ./... | grep -v '/internal/check/')
go -C scripts/okf test ./...            # OKF validator unit tests
go -C scripts/okf run .                 # OKF v0.2 bundle conformance (--diff-base HEAD^1 in PR CI)
```

The page's browser test needs Chrome, which CI has and requires with
`AGY_BROWSER_TESTS=1`; elsewhere a missing Chrome skips it. Because `go test`
binds local loopback (`127.0.0.1` `httptest` servers), Unix domain sockets,
`sandbox-exec` and headless Chrome, always run `make ci` and `go test` outside
the Antigravity terminal sandbox (`BypassSandbox: true`). A floor only
rises: a change that adds tests raises them with `make cover-update`
(`go run ./tools/covercheck -update`), on the system whose floors it raises.

CI runs these on every pull request (`.github/workflows/pr.yml`) and push to
`main` (`.github/workflows/main.yml`), fanning out `go / static`, `go / cover`,
and `go / race` into `go (make ci)` alongside `okf` (`scripts/okf` with
`--diff-base HEAD^1` on pull requests)
([CI](okf/tooling/ci-gates.md)). Run them before proposing a change.

## Must obey

- **Target repos never change.** Nothing about the framework, its loop or its
  agent goes into a repo it works on. Everything it knows about a repo comes
  from the GitHub App installation and optional per-repo settings in
  `~/.agy-sdlc/orchestrator.json`.
- **Untrusted text stays data.** Tickets, pull request text, review comments
  and the agent's output are fenced in prompts, never passed to a shell, and
  defused before anything is posted to GitHub. Start every process from an
  argv list.
- **The agent only edits.** It never holds a token or key, never runs git to
  change anything, and nothing it reports is trusted. The worker reads the
  tree. Agent code, the agent and the repo's checks, never runs as a user
  that can read the owner's GitHub login, except on a single-user machine
  with `--shared-user`: on `agy-worker run` and `serve`, or on
  `agy-orchestrator serve`, which then runs the tasks itself.
- **Secrets are never printed, logged or committed.** Credential findings
  name the rule, never the match. Mask `agy mcp list` output: it prints API
  keys.
- **Never merge or approve a pull request without the owner's go-ahead for
  that pull request.** Never force-push or overwrite a branch, and never
  weaken branch protection or required checks.
- **Standard library, plus ADK and genai in `internal/planner/models`
  and `internal/planner/planner` only.** The worker must never link
  them, and the architecture tests say so. The standalone validator in
  `scripts/okf` uses `gopkg.in/yaml.v3`; neither binary links it. Any other new
  module dependency needs the owner's agreement.
- **Pin GitHub Actions to full commit SHAs**, with the version in a comment.
- **`docs/agents/` stays out of git.** It holds the working brief and build
  log, and is excluded locally; never reference it from code or the bundle.
- **Knowledge moves with the change.** A change that alters how something
  works updates its concept and [`okf/log.md`](okf/log.md) in the same commit,
  and a step's pull request updates [`ROADMAP.md`](ROADMAP.md).

## Taking a step

A step is the first item under **Next** in [`ROADMAP.md`](ROADMAP.md),
unless the owner names another. Its pull request:
- **Opens as a draft, and stops there.** The owner merges it, or gives the
  go-ahead for that pull request.
- **Stays current by merging `main` in,** never by rebasing, since a pushed
  branch is never rewritten.
- **Runs a single CodeRabbit CLI review cleanly** before going ready
  ([Code review](okf/tooling/code-review.md)): once the gate passes, run one
  `--deep --fresh` local CLI pass, fix valid confirmed in-scope findings,
  re-run the gate (`AGY_BROWSER_TESTS=1 make ci` and `make docs-check-diff`)
  and credential scan, and present the diff and triage summary without looping
  additional local CLI reviews—letting the Ready pull request review confirm
  the fixes. Treat speculative `Question:` verification probes (`IsQuestion()`)
  as manual-review checklist items rather than blocking fixes, and note any
  owner-decision items in the pull request description (keeping the pull request
  a draft until the owner reviews and accepts them). An agent that can't run the
  CLI, as in a cloud session, says so in the pull request, which stays a draft
  until the review has run on the owner's Mac.
- **Moves its step on the roadmap** into **In review**, and the step before
  it into **Built** with its merge commit, if that isn't done yet.

## Conventions

**Go follows [Google's Go Style Guide](https://google.github.io/styleguide/go/),**
its Style Decisions and Best Practices. `internal/check/lintcheck` holds what a
parser can of it, and each finding names the guide's section; review holds
the rest. Where the module differs, as its flags' hyphens do,
[Go conventions](okf/standards/go-conventions.md) says so and why.

**Structure and file size:** aim for ~500 lines per cohesive non-test Go file
(up to ~750 lines is fine when cohesive; above ~750 lines, consider extracting
cohesive sibling files by responsibility when actively growing that area, and
keep data models separated from heavy orchestration and I/O—without unrelated
drive-by splits of untouched files). `internal/check/lintcheck` enforces a hard
1,000-line ceiling on non-test, non-generated Go source files
(`TestNoSourceFileExceedsMaxLines`). See **Structure, file size, and data
models** in [Go conventions](okf/standards/go-conventions.md).

Commit messages follow Conventional Commits (`feat:`, `fix:`, `ci:`, `docs:`)
with a body that explains why. Match the surrounding history.
