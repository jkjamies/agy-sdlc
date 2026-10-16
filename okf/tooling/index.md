# Tooling

What checks a change to this repo, what the machine running the
framework needs, and how to run it day to day.

* [CI](ci-gates.md) - The one workflow every pull request and push to main runs, covering gofmt, vet, the tests with the page in Chrome, and a coverage gate whose floors only rise, with pinned actions and a read-only token.
* [OKF conformance](okf-conformance.md) - The Go tests that check this bundle's structure, split into what OKF v0.2 requires and what the house profile adds, and the line between structure and truth.
* [Architecture tests](architecture-tests.md) - The Go tests that hold the module's import graph to its rules, through go list, covering which packages may use ADK and genai, why the worker links only the standard library and this module, what the agent's run, the page and the data packages never link, that every package has tests, and that the runbook names every command.
* [Lint rules](lint-rules.md) - The Go tests that hold the module's source to Google's Go Style Guide where a parser can, each naming the guide's section, beside the module's own rules, and what gofmt, vet and review hold instead.
* [Code review](code-review.md) - How changes to this repo are reviewed before merging, through drafts, the CodeRabbit CLI, an independent agent review, CodeRabbit's summary and the owner.
* [Machine setup](machine-setup.md) - What the Mac running the framework needs, covering agy's permissions, CodeRabbit, git access, the GitHub App and the owner's login, notifications, and the directories.
* [Releases](releases.md) - How a version tag becomes a release of this repository, with both binaries for macOS, their checksums and the install script, how the workflow is locked down, and how install.sh checks what it installs.
* [Running it](operations.md) - The day-to-day runbook for the framework on the owner's Mac, covering first-time setup, what a company Mac changes, the two ways to run the orchestrator, what waits on the owner and how to answer it, where its files live, what to do when something is wrong, updating and uninstalling it, and what to turn on later.
