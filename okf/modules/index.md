# Modules

The Go packages under `internal/`, and the CLI that wires them together.

* [task](/modules/task.md) - The run contract between whoever plans work and the worker, covering the task file, its validation, the resolve block, and the result the worker writes back.
* [repoconfig](/modules/repoconfig.md) - What the framework knows about each target repo, inferred from the GitHub App installation and optional per-repo settings in orchestrator.json, covering setup, checks, reviewers, instruction files, protected paths and how they match.
* [run package](/modules/run.md) - The coordinator behind agy-worker run, wiring workspace setup, agent turns, peer validator verification, live progress, and verified patch packaging behind Execute.
* [workspace](/modules/workspace.md) - Checkout setup, checkpoint loading and seed application, 3-way merge preparation, repo setup execution, and bounded read-only diff and log staging for worker runs.
* [turn](/modules/turn.md) - Agent prompt assembly, backend-neutral agentrt turn execution, in-round continuation and soft-denial recovery, and per-conversation token-delta tracking.
* [validator](/modules/validator.md) - Post-turn verification in explicit order covering protected and review-held os.Root snapshots, conflict-marker and repository checks, symlink and credential guards, and CodeRabbit CLI review triage with circuit breaking.
* [layout](/modules/layout.md) - Separate work and state directory roots for tasks, covering path containment checks without symlink or case evasion and per-task output layout.
* [agentrt](/modules/agentrt.md) - The backend-neutral agent-turn contract, report schemas, trust checks, and worker factory interfaces shared by coding-agent runtimes.
* [agy](/modules/agy.md) - Running Antigravity's CLI headless as an agentrt adapter, covering stream-json parsing, session-scoped --settings isolation, denied tools, and worker factory wiring.
* [adk](/modules/adk.md) - Running Go ADK v2 coding turns over Gemini Developer API and Vertex AI with os.Root-confined tools, exact-argv check execution, structured submit_report completion, and in-memory session lifecycle.
* [coderabbit](/modules/coderabbit.md) - Running the CodeRabbit CLI in agent mode and reading its NDJSON stream, covering when a review counts as complete and which findings block.
* [gitx](/modules/gitx.md) - The git operations the worker performs itself, against a git directory the agent can't write, with every way config could run a program switched off, and the copy of each repo kept between runs, held to the commit the remote names.
* [proc](/modules/proc.md) - Process groups and scrubbed environments for every program the framework starts.
* [seatbelt](/modules/seatbelt.md) - Running a repo's setup and checks inside macOS's Seatbelt sandbox, so they can't read the owner's secrets themselves, when its repo config asks, and what that doesn't stop.
* [ghname](/modules/ghname.md) - What can be a name on GitHub, a login a user's or a managed user's, checked with nothing of GitHub's API, so a run links no GitHub client.
* [githubapp](/modules/githubapp.md) - The REST and GraphQL client every call to GitHub goes through, acting as the owner with their login, and why the App never acts as itself.
* [githubauth](/modules/githubauth.md) - Logging the owner in to GitHub through the App with the device flow, covering the login file, renewal under a lock, and why no App secret is involved.
* [publish package](/modules/publish.md) - Push, open, label, reply, escalate and unlabel in the owner's name, the marks that show the work is the agent's, and the text helpers that keep quoted text inert on GitHub.
* [resolve package](/modules/resolve.md) - Fetching a pull request's review state and deciding whether it starts a fix round, waits, or goes to a person.
* [secretscan](/modules/secretscan.md) - The credential rules, how a credential counts as added, and why only rule names are ever reported.
* [buildinfo](/modules/buildinfo.md) - The version line both binaries print, from the version a release stamps in and the commit the build recorded.
* [usage](/modules/usage.md) - What the work used, ticket and record outcomes, and pull request outcomes, summed from the task table's records, over the last 7 and 30 days and all time by model, by repo and by stage, plus record outcomes and deduplicated pull request totals and activity, for the page and the usage command.
* [lock](/modules/lock.md) - The locks that keep one run per task or pull request, bounded isolated agent slots, and serialized repo-copy fetches.
* [tickets](/modules/tickets.md) - The ticket sources, GitHub Issues as the owner through the App and Jira Cloud through an API token, covering what qualifies, how tickets are read, and how the framework reports back on them.
* [store](/modules/store.md) - The orchestrator's task table, with one record per ticket from intake to merge, every state change kept with its reason, and the states a record moves through.
* [queue](/modules/queue.md) - The hand-off between the orchestrator and the worker, a directory where claiming a task is an atomic rename, results come back the same way, and a restart loses nothing.
* [worker](/modules/worker.md) - The loop that runs tasks from the queue across bounded isolated slots, each as run runs it, shared by agy-worker serve and by orchestrator serve --shared-user, covering its locks, its reports and how it stops.
* [flow](/modules/flow.md) - What the commands do on GitHub, as functions the CLI and the orchestrator share, covering Publish, PlanRound and a pull request's state.
* [app](/modules/app.md) - The GitHub App people log in through and the person the framework works for, covering the App config, the owner's session, the commits' author, and the guard that keeps the owner's login from agent-written code.
* [doctor](/modules/doctor.md) - The checks that a machine is ready to run the framework, each saying how to fix what isn't, covering programs, folders, agy's permissions, and what the orchestrator's doctor command adds of its own.
* [page](/modules/page.md) - The orchestrator's page on this machine, covering what it shows of the work and the queue, the owner's actions on it, setup, how it looks and works by keyboard and screen reader, how only this machine and only its link open it, and why an action waits for the pass running.
* [launchd](/modules/launchd.md) - Keeping the orchestrator running on a Mac as the owner's launchd agent, covering the job's property list, what it passes and what it never does, and the launchctl commands start and stop run.
* [notify](/modules/notify.md) - Telling the owner on their Mac when the agent's work needs them, with a notification that opens the pull request when clicked, and no text from a ticket reaching a notifier's options.
* [intake](/modules/intake.md) - The webhook endpoint for hosting GitHub and Jira can reach, covering signature checks, deduplication by delivery, which events start a pass, and why an event's body is never trusted.
* [models](/modules/models.md) - The models the framework's ADK agents run on, through ADK's model interface, covering Gemini Developer API and Vertex AI through genai, private secret-file loading, model listing, and ADK defaults.
* [planner](/modules/planner.md) - The orchestrator's routing, triage, and planning steps, run through headless agy in a fresh read-only checkout of the updated repo or as ADK agents, covering triage of whether and at what risk a ticket is workable, plans for the change, and why the ticket never reaches an instruction.
* [ctxbundle](/modules/ctxbundle.md) - Serializable native context-hydrator contract shared across orchestrator, planner, and worker, covering attachment size limits, HAR credential scrubbing, attachment allowlisting, URL extraction, inline bounding, and prompt formatting.
* [hydrator](/modules/hydrator.md) - Orchestrator-driven deterministic native context hydrator and canonical cache store, downloading bounded Jira and GitHub attachments through normalized inputs, scrubbing HAR captures and secrets, spilling oversized items, and staging read-only bundles.
* [CLI](/modules/cli.md) - The agy-worker and adk-worker binaries and shared workercli helpers, covering their commands, flags, credential guard, runtime wiring, and exit codes.
