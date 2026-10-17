# Modules

The Go packages under `internal/`, and the CLI that wires them together.

* [task](task.md) - The run contract between whoever plans work and the worker, covering the task file, its validation, the resolve block, and the result the worker writes back.
* [repoconfig](repoconfig.md) - What the framework knows about each target repo, in ~/.agy-sdlc/repos by default, covering setup, checks, reviewers, instruction files, protected paths and how they match.
* [run package](run.md) - The loop behind agy-worker run, covering Execute, the layout of work and state roots, the injectable effects, and the brief and feedback prompts.
* [agy](agy.md) - Running Antigravity's CLI headless and deciding whether a run can be trusted, covering the envelope, the report schemas and denied tools.
* [coderabbit](coderabbit.md) - Running the CodeRabbit CLI in agent mode and reading its NDJSON stream, covering when a review counts as complete and which findings block.
* [gitx](gitx.md) - The git operations the worker performs itself, against a git directory the agent can't write, with every way config could run a program switched off, and the copy of each repo kept between runs, held to the commit the remote names.
* [proc](proc.md) - Process groups and scrubbed environments for every program the framework starts.
* [seatbelt](seatbelt.md) - Running a repo's setup and checks inside macOS's Seatbelt sandbox, so they can't read the owner's secrets themselves, when its repo config asks, and what that doesn't stop.
* [ghname](ghname.md) - What can be a name on GitHub, a login a user's or a managed user's, checked with nothing of GitHub's API, so a run links no GitHub client.
* [githubapp](githubapp.md) - The REST and GraphQL client every call to GitHub goes through, acting as the owner with their login, and why the App never acts as itself.
* [githubauth](githubauth.md) - Logging the owner in to GitHub through the App with the device flow, covering the login file, renewal under a lock, and why no App secret is involved.
* [publish package](publish.md) - Push, open, label, reply, escalate and unlabel in the owner's name, the marks that show the work is the agent's, and the text helpers that keep quoted text inert on GitHub.
* [resolve package](resolve.md) - Fetching a pull request's review state and deciding whether it starts a fix round, waits, or goes to a person.
* [secretscan](secretscan.md) - The credential rules, how a credential counts as added, and why only rule names are ever reported.
* [buildinfo](buildinfo.md) - The version line both binaries print, from the version a release stamps in and the commit the build recorded.
* [usage](usage.md) - What the work used, summed from the task table's records, over the last 7 and 30 days by model and by repo, and over all time from each record's total, for the page and the usage command.
* [lock](lock.md) - The locks that keep one run per task or pull request and one agent per machine.
* [tickets](tickets.md) - The ticket sources, GitHub Issues as the owner through the App and Jira Cloud through an API token, covering what qualifies, how tickets are read, and how the framework reports back on them.
* [store](store.md) - The orchestrator's task table, with one record per ticket from intake to merge, every state change kept with its reason, and the states a record moves through.
* [queue](queue.md) - The hand-off between the orchestrator and the worker, a directory where claiming a task is an atomic rename, results come back the same way, and a restart loses nothing.
* [worker](worker.md) - The loop that runs tasks from the queue one at a time, each as run runs it, shared by agy-worker serve and by agy-orchestrator serve --shared-user, covering its locks, its reports and how it stops.
* [flow](flow.md) - What the commands do on GitHub, as functions the CLI and the orchestrator share, covering Publish, PlanRound and a pull request's state.
* [app](app.md) - The GitHub App people log in through and the person the framework works for, covering the App config, the owner's session, the commits' author, and the guard that keeps the owner's login from agent-written code.
* [doctor](doctor.md) - The checks that a machine is ready to run the framework, each saying how to fix what isn't, covering programs, folders, agy's permissions, and what the orchestrator's doctor command adds of its own.
* [page](page.md) - The orchestrator's page on this machine, covering what it shows of the work and the queue, the owner's actions on it, setup, how it looks and works by keyboard and screen reader, how only this machine and only its link open it, and why an action waits for the pass running.
* [launchd](launchd.md) - Keeping the orchestrator running on a Mac as the owner's launchd agent, covering the job's property list, what it passes and what it never does, and the launchctl commands start and stop run.
* [notify](notify.md) - Telling the owner on their Mac when the agent's work needs them, with a notification that opens the pull request when clicked, and no text from a ticket reaching a notifier's options.
* [intake](intake.md) - The webhook endpoint for hosting GitHub and Jira can reach, covering signature checks, deduplication by delivery, which events start a pass, and why an event's body is never trusted.
* [models](models.md) - The models the orchestrator's agents run on, through ADK's model interface, covering Ollama on this machine through a small adapter, Gemini through genai, and how a provider is chosen.
* [triage](triage.md) - The orchestrator's two judgement steps as ADK agents, covering triage of whether and at what risk a ticket is workable, plans for the change, and why the ticket never reaches an instruction.
* [CLI](cli.md) - The agy-worker binary, covering its commands, shared flags, the credential guard, schemas and exit codes.
