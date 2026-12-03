# Tooling

What checks a change to this repo, what the machine running the
framework needs, and how to run it day to day.

* [Agent skills](/tooling/skills.md) - Reusable agent procedures for decision grilling, verification, OKF updates, branch review, and system briefings, each citing this bundle for house rules rather than restating them.
* [CI](/tooling/ci-gates.md) - The local Makefile gate and the pull-request and main workflows that run it, covering gofmt, vet, the tests with the page in Chrome, a coverage gate whose floors only rise, and diff-aware OKF validation, with SHA-pinned actions and a read-only token.
* [OKF conformance](/tooling/okf-conformance.md) - The standalone scripts/okf validator that checks this bundle's structure, covering OKF v0.2 rules E1 to E8, diff-scoped verified.at freshness, and the line between structure and truth.
* [Architecture tests](/tooling/architecture-tests.md) - The Go tests that hold the module's import graph to its rules, through go list, covering symmetric platform/agent/hydrator/planner/worker/validator/publisher/orchestrator/check directory-prefix layer isolation and least-privilege GitHub adapter boundaries, which packages may use ADK and genai, why the worker links only the standard library and non-LLM packages, what the agent's run, hydrator, validator, page and data packages never link, that every package has tests, and that the runbook names every command.
* [Lint rules](/tooling/lint-rules.md) - The Go tests that hold the module's source to Google's Go Style Guide where a parser can, each naming the guide's section, beside the module's own rules, and what gofmt, vet and review hold instead.
* [Code review](/tooling/code-review.md) - How changes to this repo are reviewed before merging, through drafts, the CodeRabbit CLI, an independent agent review, CodeRabbit's summary and the owner.
* [Machine setup](/tooling/machine-setup.md) - What the Mac running the framework needs, covering agy's permissions, CodeRabbit, git access, the GitHub App and the owner's login, notifications, and the directories.
* [Releases](/tooling/releases.md) - How a version tag becomes a release of this repository, with both binaries for macOS, their checksums and the install script, how the workflow is locked down, and how install.sh checks what it installs.
* [Running it](/tooling/operations.md) - The day-to-day runbook for the framework on the owner's Mac, covering first-time setup, what a managed Mac changes, the two ways to run the orchestrator, what waits on the owner and how to answer it, where its files live, what to do when something is wrong, updating and uninstalling it, and what to turn on later.
