# Tooling

What checks a change to this repo, and what the machine running the
framework needs.

* [CI](ci-gates.md) - The one workflow every pull request and push to main runs, covering gofmt, vet and test with pinned actions and a read-only token.
* [OKF conformance](okf-conformance.md) - The Go tests that check this bundle's structure, split into what OKF v0.2 requires and what the house profile adds, and the line between structure and truth.
* [Architecture tests](architecture-tests.md) - The Go tests that hold the module's import graph to its rules, through go list, covering which packages may use ADK and genai, why the worker links only the standard library and this module, and that no package imports a command.
* [Code review](code-review.md) - How changes to this repo are reviewed before merging, through drafts, the CodeRabbit CLI, an independent agent review, CodeRabbit's summary and the owner.
* [Machine setup](machine-setup.md) - What the Mac running the framework needs, covering agy's permissions, CodeRabbit, git access, the GitHub App and the owner's login, notifications, and the directories.
