# Modules

The Go packages under `internal/`, and the CLI that wires them together.

* [task](/modules/task.md) - The run contract between whoever plans work and the worker, covering the task file, its validation, the resolve block, and the result the worker writes back.
* [repoconfig](/modules/repoconfig.md) - What the framework knows about each target repo, inferred from the GitHub App installation and optional per-repo settings in orchestrator.json, covering setup, checks, reviewers, instruction files, protected paths and how they match.
* [run package](/modules/run.md) - The coordinator behind agy-worker run, wiring workspace setup, agent turns, peer validator verification, live progress, and verified patch packaging behind Execute.
* [workspace](/modules/workspace.md) - Checkout setup, checkpoint loading and seed application, 3-way merge preparation, repo setup execution, and bounded read-only diff and log staging for worker runs.
* [turn](/modules/turn.md) - Agent prompt assembly, headless agy turn execution, in-round continuation and soft-denial recovery, and per-conversation token-delta tracking.
* [validator](/modules/validator.md) - Post-turn verification in explicit order covering protected and review-held os.Root snapshots, conflict-marker and repository checks, symlink and credential guards, and risk-tiered single-pass CodeRabbit CLI review triage.
* [layout](/modules/layout.md) - Separate work and state directory roots for tasks, covering path containment checks without symlink or case evasion and per-task output layout.
* [agy](/modules/agy.md) - Running Antigravity's CLI headless and deciding whether a run can be trusted, covering the envelope, the report schemas and denied tools.
* [coderabbit](/modules/coderabbit.md) - Running the CodeRabbit CLI in agent mode and reading its NDJSON stream, covering when a review counts as complete and which findings block.
* [gitx](/modules/gitx.md) - The git operations the worker performs itself, against a git directory the agent can't write, with every way config could run a program switched off, and the copy of each repo kept between runs, held to the commit the remote names.
* [proc](/modules/proc.md) - Process groups and scrubbed environments for every program the framework starts.
* [seatbelt](/modules/seatbelt.md) - Running a repo's setup and checks inside macOS's Seatbelt sandbox, so they can't read the owner's secrets themselves, when its repo config asks, and what that doesn't stop.
* [ghname](/modules/ghname.md) - What can be a name on GitHub, a login a user's or a managed user's, checked with nothing of GitHub's API, so a run links no GitHub client.
* [githubapp](/modules/githubapp.md) - The REST and GraphQL client every call to GitHub goes through, acting as the owner with their login, and why the App never acts as itself.
* [githubauth](/modules/githubauth.md) - Logging the owner in to GitHub through the App with the device flow, covering the login file, renewal under a lock, and why no App secret is involved.
* [publish package](/modules/publish.md) - Push, open, label, reply, escalate and unlabel in the owner's name, the marks that show the work is the agent's, and the text helpers that keep quoted text inert on GitHub.
* [resolve package](/modules/resolve.md) - Fetching a pull request's review state, CI checks, and Actions logs, deciding two-step promotion, base syncs, and fix rounds, and collecting deduplicated CodeRabbit PR telemetry.
* [secretscan](/modules/secretscan.md) - The credential rules, how a credential counts as added, and why only rule names are ever reported.
* [buildinfo](/modules/buildinfo.md) - The version line both binaries print, from the version a release stamps in and the commit the build recorded.
* [usage](/modules/usage.md) - What the work used, ticket and record outcomes, and pull request outcomes, summed from the task table's records, over the last 7 and 30 days and all time by model, by repo and by stage, plus record outcomes and deduplicated pull request totals and activity, for the page and the usage command.
* [lock](/modules/lock.md) - The locks that keep one run per task or pull request, bounded isolated agent slots, and serialized repo-copy fetches.
* [tickets](/modules/tickets.md) - The ticket sources, GitHub Issues as the owner through the App and Jira Cloud through an API token, covering what qualifies, how tickets are read, and how the framework reports back on them.
* [store](/modules/store.md) - The orchestrator's task table, with one record per ticket from intake to merge, every state change kept with its reason, and the states a record moves through.
* [queue](/modules/queue.md) - The hand-off between the orchestrator and the worker, a directory where claiming a task is an atomic rename, results come back the same way, and a restart loses nothing.
* [worker](/modules/worker.md) - The loop that runs tasks from the queue across bounded isolated slots, each as run runs it, shared by agy-worker serve and by agy-orchestrator serve --shared-user, covering its locks, its reports and how it stops.
* [flow](/modules/flow.md) - Shared GitHub publishing, round planning, PR adoption/observation, and output/pass reading and pruning used by both the CLI and the orchestrator.
* [app](/modules/app.md) - The GitHub App people log in through and the person the framework works for, covering the App config, the owner's session, the commits' author, and the guard that keeps the owner's login from agent-written code.
* [doctor](/modules/doctor.md) - The checks that a machine is ready to run the framework, each saying how to fix what isn't, covering programs, folders, agy's permissions, and what the orchestrator's doctor command adds of its own.
* [page](/modules/page.md) - The orchestrator's loopback Web UI, covering the Work board, Archive, Usage, live modular workflow diagram and run details, Setup parity, keyboard/screen-reader accessibility, and ephemeral-key security.
* [launchd](/modules/launchd.md) - Keeping the orchestrator running on a Mac as the owner's launchd agent, covering the job's property list, what it passes and what it never does, and the launchctl commands start and stop run.
* [notify](/modules/notify.md) - Telling the owner via macOS notifications (terminal-notifier/osascript) and Microsoft Teams Workflows Adaptive Card threads, with credential redaction and untrusted text kept out of notifier options.
* [intake](/modules/intake.md) - The webhook endpoint for hosting GitHub and Jira can reach, covering signature checks, deduplication by delivery, which events start a pass, and why an event's body is never trusted.
* [models](/modules/models.md) - The models the orchestrator's agents run on, through ADK's model interface, covering Ollama on this machine through a small adapter, Gemini through genai, and how a provider is chosen.
* [planner](/modules/planner.md) - The orchestrator's routing, triage, and planning steps, run through headless agy in a fresh read-only checkout of the updated repo or as ADK agents, covering triage of whether and at what risk a ticket is workable, plans for the change, and why the ticket never reaches an instruction.
* [ctxbundle](/modules/ctxbundle.md) - Serializable native and MCP context-hydrator contract shared across orchestrator, planner, and worker, covering attachment/token limits, HAR scrubbing, URLUserinfo redaction, URL extraction, inline shedding, and prompt formatting.
* [uiverify](/modules/uiverify.md) - Backend-neutral contracts for upfront behavioral UI verification plans, shared MCP driver configuration, structured verdicts, artifact manifests, and Maestro YAML safety checks.
* [verifier](/modules/verifier.md) - Peer UI verification layer comprising the reusable flow-agnostic MCP driver and simulator/recording harness (internal/verifier/driver) and the blind post-edit UI verifier (internal/verifier/verifier).
* [hydrator](/modules/hydrator.md) - Orchestrator-driven unified post-route context hydrator and canonical cache store, combining Layer 1 deterministic native hydration (attachments, HAR scrubbing, cross-source GitHub refs, 0400 staging) with Layer 2 opt-in read-only MCP discovery and headless hydration.
* [CLI](/modules/cli.md) - The agy-worker and agy-orchestrator binaries, covering commands, shared flags, the credential guard, live CLI request IPC, schemas, and exit codes.
