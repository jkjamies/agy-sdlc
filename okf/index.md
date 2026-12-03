---
okf_version: "0.2"
bundle: agy-sdlc
---

# agy-sdlc — knowledge bundle

The canonical knowledge for `agy-sdlc`: a repo-agnostic framework that turns a
ticket into a pull request. Antigravity (`agy`) makes the change on a Mac, the
target repo's own checks and a CodeRabbit review verify it, a GitHub App
publishes it, and review threads on the pull request become fix rounds. A
change no review covers, with CodeRabbit off or failing, goes up as a draft
for the owner. New here? Start with [what this is](/orientation/what-this-is.md).

# Orientation

* [orientation](/orientation/index.md) - What the framework is, how a ticket becomes a pull request and review becomes fix rounds, the architecture it is built toward, and the vocabulary.

# Standards

* [standards](/standards/index.md) - The rules every change obeys: the security model, the Go conventions, and this bundle's format.

Changing anything that touches the agent, the checks, git or GitHub?
[Security](/standards/security.md) is the one to read first.

# Workflows

* [workflows](/workflows/index.md) - The three commands end to end: run makes and verifies a change, publish puts it on GitHub, resolve plans a fix round from review.

# Modules

* [modules](/modules/index.md) - The Go packages the commands are built from: the run contract, the agent runtime contract, repo configs, the agy, adk, models, and CodeRabbit adapters, git, processes, the GitHub App, credential scanning, locks and the CLI.

# Tooling

* [tooling](/tooling/index.md) - CI, the bundle's conformance tests, how changes to this repo are reviewed, what the machine needs, and how to run it day to day.
