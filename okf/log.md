# Bundle Update Log

## 2026-10-13

* **Update**: [publish](/workflows/publish.md) and the
  [publish package](/modules/publish.md). A record is done only when every
  step for its task is, so a crash after the push no longer strands the pull
  request or the threads. Requesting review became a step of its own that a
  retry repeats, and a retry adopts a pull request a crashed attempt opened.
  Found by the CodeRabbit CLI review of the Step 2 pull request.
* **Initialization**: the bundle, in Open Knowledge Format v0.2. It covers the
  worker, the publisher and the resolver, the security model they share, the
  Go conventions, CI and the machine setup, with the repo-root `AGENTS.md` as
  its entry point and conformance tests in `internal/okfcheck`. The concepts
  were written from the code by Claude Code and wait for a person's
  verification.
