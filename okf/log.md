# Bundle Update Log

## 2026-10-17

* **Update**: every concept's `generated.by` is `human:jkjamies`, the
  owner's ask, in place of `claude-code/claude-opus-5-5`, and
  [OKF format](/standards/okf-format.md) says so. Only its `generated.at`
  moved, since who is named changes no other concept's meaning.
* **Update**: the built-in model, which agy runs a task on when nothing
  else names one, is `gemini-4-argon-high` in place of
  `gemini-3.8-flash-high`, the owner's ask ([task](/modules/task.md),
  [orchestrate](/workflows/orchestrate.md)). A pick, a rule, the repo
  config's `model` and `agent_model.default` still come first, so the
  example repo config for KodalityWasm keeps `gemini-3.8-flash-high`.
* **Correction**: the bundle said a ticket qualifies when it is open, which
  on Jira hid that any status outside the Done category counts, To Do,
  Backlog and Ready for Dev alike, and that no column hands a ticket over:
  the label does. [tickets](/modules/tickets.md) and
  [orchestrate](/workflows/orchestrate.md) say so now, and
  [Running it](/tooling/operations.md) lists what a ticket needs, under
  Handing the agent a ticket.
* **Update**: a ticket whose `repo:` labels or components name more than
  one repo is told to split into a ticket per repo, such as a sub-task
  each, since a ticket is one repo's work ([tickets](/modules/tickets.md)).
* **Update**: the orchestrator says when nothing is taking its tasks, the
  owner's ask, since an orchestrator started without `--shared-user` on a
  single-user Mac took tickets that never ran, with nothing said
  ([page](/modules/page.md), [orchestrate](/workflows/orchestrate.md)).
  - `start` and `serve` with neither `--shared-user` nor `--worker-socket`
    warn that nothing there runs the tasks: they wait for `agy-worker serve`.
  - Once tasks have waited 5 minutes with none running and no pause, the
    page says nothing is taking them, with what to do by what was meant to
    take them, and the owner gets one notification for the stretch.
    `serve` looks every 30 seconds.
  - A claim runs only while its worker asks after it: the worker's
    cancel check, every 5 seconds, now marks its claim, and one not asked
    after for 2 minutes, as a crashed worker leaves, runs nothing
    ([queue](/modules/queue.md)).
* **Update**: the owner dropped two plans, so the design no longer holds
  them ([Target architecture](/orientation/target-architecture.md)):
  - the nightly maintenance job, and Cloud Scheduler with it: the machines
    are closed and asleep at night;
  - the worker as a user of its own as the way it runs: one machine holding
    every sign-in is portable enough, so the owner runs one user. A second
    user still works, set up by hand, as the stricter setup rather than the
    target ([What this is](/orientation/what-this-is.md),
    [Machine setup](/tooling/machine-setup.md)).

## 2026-10-16

* **Update**: the page stops the orchestrator, with **Stop** on its setup,
  so the terminal is needed only to start it ([page](/modules/page.md)).
  - Under launchd it removes the job's file first, as `stop` does, so it
    doesn't start at the next login, then ends `serve` with exit code 0,
    which launchd doesn't start again ([launchd](/modules/launchd.md)). A
    file that won't go keeps the orchestrator running, to say so.
  - Elsewhere it ends `serve` as Ctrl-C does.
* **Correction**: [Machine setup](/tooling/machine-setup.md) and
  [orchestrate](/workflows/orchestrate.md) still said `approve` and `retry`
  need the orchestrator stopped. They, `model pick` and `cancel` go to a
  running orchestrator as requests, since the entries on them below.
* **Update**: pruning, the owner's ask ([orchestrate](/workflows/orchestrate.md)).
  - Once a day, a pass clears the files of records that finished, merged,
    closed or declined, `prune_days` ago, 14 by default and 0 for never,
    and have no note or handoff left to send:
    each of their tasks' state and outputs, the publisher's records and
    planned rounds, and the pull request's resolver record
    ([flow](/modules/flow.md)). The record stays, marked pruned, with its
    history and its usage total ([store](/modules/store.md)).
  - The worker clears the checkouts crashed runs left as it starts, only
    a folder named as a task whose state it keeps ([worker](/modules/worker.md)).
  - A pruned record's **What its last run left** says its files were
    cleared ([page](/modules/page.md)).
* **Update**: a usage summary, on the page's **Usage** and with
  `agy-orchestrator usage`, the owner's ask ([usage](/modules/usage.md)).
  - Runs, rounds, tokens in, out, thinking and cache reads, CodeRabbit
    reviews, and how long the agent, the checks and the reviews ran: the
    last 7 and 30 days by model and by repo, from the runs each record
    keeps, and all time.
  - Each run now keeps its agent's, checks' and reviews' seconds, each cut
    to a day, and each record a `Total` of all its counted runs, which only
    grows and keeps what its last 20 runs no longer hold, counted from
    today ([store](/modules/store.md)).
* **Update**: the owner can cancel a record's task, on its page and with
  `agy-orchestrator cancel ID`, the rest of the roadmap's cancelling step
  ([orchestrate](/workflows/orchestrate.md)).
  - A task still waiting leaves the queue, reported `cancelled`; one a
    worker runs gets a mark the worker looks for every 5 seconds, through
    the socket for a worker of its own user, and its run stops, agent and
    checks with it, reported `cancelled` too ([queue](/modules/queue.md),
    [worker](/modules/worker.md)). A crashed worker's cancelled claim is
    reported so rather than started over.
  - The record then waits for the owner, not counted as a failure. A fix
    round's pull request is handed to them, so the round isn't planned
    straight back ([task](/modules/task.md)).
  - `cancel` goes to a running orchestrator as a request, as `retry` does
    ([page](/modules/page.md)).
* **Update**: `retry`, `approve` and `model pick` work while the
  orchestrator runs, where they refused, the first part of the roadmap's
  cancelling step ([page](/modules/page.md)).
  - Each writes a request into the orchestrator's own state, in a private
    `requests/` folder, which `serve` takes up between passes through the
    same actions as the page's buttons, and answers beside it. It waits up
    to 80 seconds for a pass running then to take the action up, where the
    page waits 5, and then answers that it applies once the pass ends. The
    command prints the answer, waiting up to 90 seconds for it.
  - With the orchestrator stopped, they apply at once, as before
    ([Running it](/tooling/operations.md)).
* **Update**: a pull request in conflict with its base goes to the owner,
  and one behind it, where the repository requires branches to be
  current, is brought up to date by GitHub
  ([resolve](/workflows/resolve.md)).
  - The resolver reads `mergeable` and `mergeStateStatus` with the pull
    request ([resolve package](/modules/resolve.md)).
  - A conflict is a handoff, threads or not: the agent never merges or
    rewrites a branch.
  - A ready pull request that is `BEHIND`, with nothing else to do, and
    whose base requires branches to be current, by its rulesets, as
    `publish.RequiresCurrent` reads them, gets
    `publish.UpdateBranch`, a merge of the base into it, never a rewrite,
    at the head read, once for each head by the publisher's record
    ([publish package](/modules/publish.md)). Classic branch protection
    takes the Administration read permission, which the App doesn't ask
    for, so where it alone requires current branches, the owner updates
    them, as before. GitHub refusing is acting
    that failed, tried again and handed off once it keeps failing, and a
    branch still behind at that head 30 minutes after GitHub took the
    update is handed off too.
* **Update**: a failing check of the head starts a fix round, as a review
  thread does, the rest of the roadmap's CI step
  ([resolve](/workflows/resolve.md)).
  - A check that failed, of those that count, goes in the round beside any
    threads, up to 10 a round, with its name and what it said of itself:
    its title and summary, and now its first annotations, the lines its
    errors point at ([resolve package](/modules/resolve.md)).
  - The agent gives each a verdict, as for a thread: fixed, not this
    change's doing, or the owner's. The brief fences the checks as the
    CI's text ([run](/workflows/run.md)), and the result keeps the
    answers as `failed_checks` ([task](/modules/task.md)).
  - One comment answers them, tagged for each check and head, and the
    publisher records them, so a check answered on a head isn't taken up
    again on it. One left to the owner goes in the handoff, linked to the
    pull request's checks, not the CI's link
    ([publish](/workflows/publish.md), [publish package](/modules/publish.md)).
* **Update**: a draft waits for its head's checks to finish before it goes
  ready, the first part of the roadmap's CI step
  ([resolve](/workflows/resolve.md)).
  - The resolver reads the head's check runs and commit statuses in a
    query of its own, `FetchChecks`, as running, failed or done
    ([resolve package](/modules/resolve.md)).
  - A draft that would go ready waits while one runs, for an hour from
    when the resolver first saw the head, then goes ready with a note
    naming those still running. A check the repo config's new
    `ignore_checks` names counts for nothing, nor does CodeRabbit's own
    status ([repoconfig](/modules/repoconfig.md)).
  - Reading them takes the App's Checks and Commit statuses permissions,
    read-only, which an App made before lacks: GitHub's refusal, now told
    apart by `githubapp.Forbidden`, leaves the draft decided as before, and
    `doctor` warns for each installation without them
    ([doctor](/modules/doctor.md), [githubapp](/modules/githubapp.md),
    [Machine setup](/tooling/machine-setup.md)).
  - `repo set` takes `--ignore-check NAME`, once per check, and
    `--no-ignore-checks`, and the setup page lists a repo's ignored checks.
* **Update**: what a record's last run left shows on the page, at the
  record's **What its last run left**, and with `agy-orchestrator show ID`,
  at the owner's word ([page](/modules/page.md)).
  - Both read the worker's outputs through `Dirs.Left`
    ([flow](/modules/flow.md)): how the run ended and why, the agent's
    summary, its last round's checks with the end of a failing one's log,
    the review's findings, and the patch, with where the whole patch is.
  - All of it is the worker's word: read only as regular files inside the
    task's own outputs, never through a link, cut to a size, escaped on
    the page and stripped of control and format characters at the
    terminal, with a part that looks like it holds a credential withheld
    whole: a log's end too, since a private key spans lines that alone
    don't look like one.
  - Both CLIs drop format characters, such as a right-to-left override,
    from what they print of a ticket's or the agent's words, as the page
    does, where they dropped only control characters
    ([doctor](/modules/doctor.md)).
  - A worker of its own user hands over the end of the last round's
    failing check's log as a fourth file, capped at 64 KiB
    ([queue](/modules/queue.md)).
* **Update**: each ticket's model is chosen, not fixed in one setting, at
  the owner's word ([orchestrate](/workflows/orchestrate.md)).
  - The most specific choice wins: the owner's pick for the ticket, then
    the first rule its triage fits, by kind, risk or both, which may name
    a repo, then the repo config's `model`, then `agent_model.default`,
    then the built-in `gemini-3.8-flash-high`.
  - The orchestrator chooses as it queues each task, reading the config
    then, so a change holds from the next task, with no restart. Fix
    rounds are chosen the same way, so a pick holds for them too. The
    task carries the model to the worker, and each run's record says why
    it got it ([store](/modules/store.md), [page](/modules/page.md)).
  - `model set`, `model list` and `model pick` on the CLI, and the page's
    Agent models form, models list and each record's pick, through the
    same functions. `agy models` is read through `Runner.Models`
    ([agy](/modules/agy.md)).
  - A model's name is checked wherever one is set: letters, digits, `.`,
    `_` and `-`, starting with a letter or a digit, so agy can't read one
    as a flag ([task](/modules/task.md)).
  - Triage's kinds and risks move to the store, which the rules match on
    without linking the model libraries ([triage](/modules/triage.md)).
* **Update**: three follow-ups to unreviewed changes, which the owner found
  ([publish](/workflows/publish.md), [orchestrate](/workflows/orchestrate.md)).
  - An unreviewed change's new pull request is linked on its ticket at
    once, as any new one is, where it waited a pass.
  - An unreviewed result that names no patch is refused, before anything
    is recorded, held or posted for it. The worker never writes one, but
    the result is only a claim, and such a fix would have answered threads
    as fixed with nothing pushed.
  - `repo set` and `repo add` take `--coderabbit=BOOL`, beside
    `repo coderabbit NAME on|off`, all writing the setting one way
    ([repoconfig](/modules/repoconfig.md)).
* **Update**: a fix round whose branch moved while it ran is planned again
  on the new head, where its push used to be retried as if GitHub were
  down, 10 times, before the pull request went to the owner with the round
  lost ([orchestrate](/workflows/orchestrate.md)).
  - `Push` says why a push failed, from where the branch is now: the
    branch moved or is gone, wrapping `ErrBranchMoved`; a new branch that
    exists already; or the push's own error, with the branch where the fix
    was made, as when the network or a rule refused it
    ([publish package](/modules/publish.md)).
  - A moved branch isn't counted as a failure, and the pull request is
    read again. A deleted branch has closed it, and the record closes with
    it. The ticket's spend cap still bounds the runs.

* **Update**: a change that passes its checks no longer needs a CodeRabbit
  review to go up, at the owner's word ([run](/workflows/run.md),
  [publish](/workflows/publish.md)).
  - A repo config's `coderabbit_off` turns the CLI review off, set by
    `agy-orchestrator repo coderabbit NAME on|off` and the setup page's
    switch, through one function ([repoconfig](/modules/repoconfig.md),
    [page](/modules/page.md)).
  - With the review on, one that fails to run or to finish, as with the CLI
    missing, signed out, crashed, timed out, rate-limited past its waits or
    skipping files, no longer fails the run. The change is `unreviewed`, a
    new outcome, with the patch the checks passed; `agy-worker run` exits
    `3` for it ([task](/modules/task.md)).
  - An unreviewed change goes up as a draft for the owner. Its body says no
    review covers it, and why; it is labeled `needs-human`, assigned to
    them, asks no one else, and the orchestrator notifies them. The
    publisher records that the pull request holds it, and from then on
    neither the resolver nor a handoff makes it ready
    ([resolve](/workflows/resolve.md)). Unless CodeRabbit is off, it is
    still asked about each head.
  - What protects something still stops: a credential, a protected path, a
    symlink, a moved HEAD, a tree that moved during the review, and a review
    that ran and still blocks once the rounds or reviews run out.
  - `doctor` checks the CLI only where a repo has the review on, and then
    that it is signed in, reading the auth status's `authenticated` field
    alone ([doctor](/modules/doctor.md), [coderabbit](/modules/coderabbit.md)).
  - *Why:* a review that failed used to fail the run, and each retry
    repeated all the agent's work, so a Mac without CodeRabbit, or a
    company that doesn't use it, could open no pull request at all.
* **Correction**: two lint rules were stricter than Google's guide, as the
  CodeRabbit CLI review found ([Lint rules](/tooling/lint-rules.md)).
  - Import grouping takes generated Protocol Buffer packages in a group of
    their own, after the others and before side effects', or among the
    others.
  - Import renaming takes a generated Protocol Buffer package's name without
    its underscores, ending in `pb`, such as `foosvcpb`, and a name ending
    in `pkg` that keeps clear of a local variable's, such as `urlpkg`.
  - Each rule is checked on snippets too, since the module holds neither.

## 2026-10-15

* **Update**: while this repo is private, its pull requests merge once CI
  is green and the CLI review of its head is clean, without waiting on
  CodeRabbit's GitHub review, which on the Free plan is a summary alone, at
  the owner's word ([Code review](/tooling/code-review.md)). Once it is
  public, they wait for that review again.
* **Update**: each run says which model it ran on, and what it used by
  kind ([agy](/modules/agy.md), [run](/modules/run.md),
  [task](/modules/task.md), [store](/modules/store.md),
  [page](/modules/page.md), [publish](/modules/publish.md)).
  - agy's JSON for a turn names no model. So before a run's first round the
    worker asks agy's `/model`, with the run's `--model`, which answers
    without a turn or quota, and the result names the model the name
    resolved to: `gemini-3.8-flash` to `gemini-3.8-flash-high`. A run agy
    can't answer for goes on, naming none.
  - Each round keeps its input, output, thinking and cache-read tokens, as
    agy reports them. The budget still counts input and output.
  - The orchestrator keeps each counted run on its record, the last 20, cut
    as the spend count is. The page's record shows them in a Runs table,
    and the pull request's body names the model.

  *Why:* the owner: the page showed what a run used but not "the model
  that gets used", and with Flash and a second model in use, it should say
  which ran.
* **Update**: `main`'s ruleset requires all four of CI's jobs, `lint`,
  `test`, `race` and `build`, where it required `test` alone; the owner
  set it ([CI](/tooling/ci-gates.md)).
* **Creation**: [Lint rules](/tooling/lint-rules.md), with Google's Go Style
  Guide as the module's style ([Go conventions](/standards/go-conventions.md),
  [Architecture tests](/tooling/architecture-tests.md)).
  - `internal/lintcheck` holds 33 of the guide's rules that a parser can, a
    file for each of the guide's sections, beside two of the module's own.
    A finding names its file, its line and the guide's section. `gofmt -s`
    and `go vet` hold the formatting and literals, and review the rest.
  - The module goes further in four places, where the guide's reason
    reaches further: no name hides a builtin, a receiver is one or two
    letters, there is no `math/rand`, and error values are named `ErrXxx`.
    It departs in one: flags keep their hyphens, beside git's and gh's.
  - The code was changed to pass. Errors wrap last, or a sentinel first,
    with the hint to fix them ahead of what failed. A condition keeps to
    one line, its parts as locals, and `serveLoop` takes an options struct.
    Imports are grouped, the standard library's first. Every exported
    constant has a doc comment, and a regexp is compiled as the program
    starts.
  - What tests replaced is now a field of the value that uses it: the
    prompts' fence, a copy's step, the notification's timeout, triage's IDs
    and the worker's wait between reports. `setup` keeps no context. The
    fence and triage's IDs come from `crypto/rand`'s `Text`, which can't
    fail, where a failure panicked before, and a fence is 130 bits, not 64
    ([run](/modules/run.md)).

  *Why:* the owner: "we want to always follow googles official golang
  guide", and "lint should reflect google guide same for archtests".
* **Update**: the gate holds more, in CI's four jobs, on every pull
  request and push to `main` ([CI](/tooling/ci-gates.md),
  [Architecture tests](/tooling/architecture-tests.md),
  [Go conventions](/standards/go-conventions.md)).
  - `test` runs the [page](/modules/page.md) in headless Chrome: each of its
    forms, submitted from the page itself, must be done and posted with the
    page's own `Origin`. A coverage gate, `tools/covercheck`, holds each
    package's coverage to its floor in `coverage.json`, one set per system,
    which only rises.
  - `lint` runs `gofmt -s`, `go vet` for Linux and for macOS, and the
    module tidy and verified. `internal/lintcheck` refuses a program
    started without a context or through a shell; it found three.
  - `race` runs the tests under the race detector, and `build` builds for
    each system a release ships for.
  - The architecture tests hold what the agent's run, the page and the data
    packages never link, that every package has tests, and each binary's
    commands against the runbook's tables. The login check moves to
    [ghname](/modules/ghname.md), so a run no longer links the GitHub client
    through the repo configs.
  - New tests raised the lowest packages: `cmd/agy-worker` from 40.6% to
    53.3%, `internal/worker` from 55.7% to 74.1% and `githubapp` from 68.1%
    to 80.4%, and the total from 82.3% to 83.3%, on a Mac.

  *Why:* the owner asked for tests throughout, architecture tests, lint,
  and gates that keep coverage above a floor, on pull requests and pushes
  to `main`. And twice today every test passed while every button on the
  page failed in a browser.
* **Update**: GitHub's issues and Jira's tickets are turned on and off
  apart ([page](/modules/page.md), [Running it](/tooling/operations.md),
  [orchestrate](/workflows/orchestrate.md), [doctor](/modules/doctor.md)).
  The Repos row's toggle names GitHub's issues alone, **Take its GitHub
  issues**, and Jira's panel has its own, **Stop taking Jira tickets**, as
  `jira on` and `off` do, keeping every setting and the token. A source
  turned off keeps its entry with `"off": true`: it takes no new tickets,
  and serves those it took, to the end. `doctor` warns when every source is
  off. **Break:** `repo issues NAME off` keeps the repo, off, where it took
  the repo out, which left its records failing on every pass with no
  source to find; a repo whose config is gone still goes. *Why:* the owner
  read the Repos row's **Take its issues** as covering Jira's tickets too,
  and asked for GitHub's under the repo and Jira's on and off in Jira's own
  panel.
* **Correction**: the entry below on the page's buttons said the page sent
  a referrer to its own origin, checked in Chrome. Its HTML still set
  `no-referrer` in a `<meta name="referrer">`, which a browser takes in the
  header's place, so every action was still refused with "an action must
  come from the page itself". The Chrome check had posted from a page of
  its own that copied the header, not from the page's HTML, and the tests
  read the header alone. The `<meta>` is gone, so the header is the one
  source ([page](/modules/page.md)). The tests read the policy a browser
  applies, the header's or a `<meta>`'s, and no page may set one of its
  own. Checked in headless Chrome 155 on the page itself: each of its
  forms, from the setup actions and pause to the editor, posted with the
  page's origin and was done; with the `<meta>` back, each posted
  `Origin: null` and was refused. *Why:* the owner, whose buttons still
  failed on the new build, asked whether `ServeHTTP` had changed without
  `page.html`.
* **Update**: setup is whole from the CLI alone, and from the page alone,
  through the same code, with no JSON to write by hand
  ([Running it](/tooling/operations.md), [page](/modules/page.md),
  [doctor](/modules/doctor.md), [Machine setup](/tooling/machine-setup.md)).
  - `init` writes an orchestrator config with no ticket sources yet, which
    `serve` now takes, so it runs, with its page, before a source is added;
    `doctor` fails until one is. A change to a config that isn't there yet
    makes it.
  - `repo add OWNER/REPO` writes a repo config from what GitHub says of the
    repository, asked as the owner: its SSH clone URL and default branch,
    and setup and checks for the toolchain its root shows, Node, Go, Gradle
    or Swift, or the `--check`s given. It points the agent at `AGENTS.md`,
    `CLAUDE.md` and `GEMINI.md`, and protects `.github/`, `CODEOWNERS` and
    the folders agents and editors read settings from. The page's **Add
    it** does the same, in place of the starter it showed to copy.
  - `repo set`, `repo issues`, `app set`, `jira set` and `jira test`,
    `edit` of any config through `$EDITOR`, `agy-rules --write`, which adds
    agy's rules to its settings, and `notify`; each has its match on the
    page, which gains the App's settings, an editor for every config and
    agy's rules. `jira set`'s `--project` lines take the place of the
    projects they name, keeping the rest, and `KEY=` takes one out.
  - Each write is checked as what reads the file loads it, keeps the
    file's keys in their order and its plain lists on one line, and
    refuses what looks like a credential. Jira's site, email, cloud ID and
    token file change only through Jira's own setup, which tests the token
    with them.

  **Break:** `init` takes no `--repo`, and its refusal names `repo add` and
  `repo issues`. *Why:* on the owner's company Mac, whose tickets are in
  Jira, setup needed hand-written JSON: `init --repo` wanted a repo config
  first, `start` an orchestrator config that `init` wrote only with one,
  the starter left out instruction files and protected paths, and nothing
  in the CLI wrote Jira or changed a config. The owner asked for the CLI or
  the page, either one whole, never part of each.
* **Update**: [Security](/standards/security.md): the page's link can now
  change every config, the commands the checks run among them, so it is
  worth as much as the owner's shell; its guards are as they were. A
  config holding what looks like a credential is refused, and agy's
  settings change only by the rules `doctor` checks for.
* **Correction**: [page](/modules/page.md) and
  [Security](/standards/security.md) said every answer sends no referrer.
  Under `Referrer-Policy: no-referrer` a browser sends a form's POST with
  `Origin: null`, even to the page itself, so the page took every button for
  another page's and refused it with "an action must come from the page
  itself": approve, retry, pause and resume, and on setup the login, Jira's
  Test and Save, the test notification, the issues, the checks and restart.
  The page now sends a referrer to its own origin alone, `same-origin`,
  which keeps the key from every other origin as before. Its tests post with
  the `Origin` a browser sends under the page's own policy. Checked in
  headless Chrome 155: `Origin: null` and a refusal before; the page's own
  origin and the action done after, with no `Referer` to another origin.
  *Why:* the owner's test notification and Jira Test on their work Mac both
  led to that refusal. The entry below took the first for a notification
  that didn't go.
* **Update**: a GitHub login can be a managed user's, which ends in an
  underscore and the enterprise's short code, as `octocat_acme` does.
  `init --owner`, the App config's `owner` and a repo config's `reviewers`
  all take one, through one check ([githubapp](/modules/githubapp.md),
  [app](/modules/app.md), [repoconfig](/modules/repoconfig.md),
  [Running it](/tooling/operations.md)), and `init`'s refusal says what a
  login is. **Break:** an App config whose `owner` isn't a login no longer
  loads; it loaded before, and then never matched the login. *Why:* `init`
  refused the owner's `--owner` on their work Mac. Its check left out every
  managed user's login, and its refusal didn't say what to give instead.
* **Update**: [page](/modules/page.md): a setup action that fails shows
  setup again with the reason in a banner, rather than a page of its own,
  and a test notification that doesn't go says what to allow in System
  Settings. *Why:* the owner's test notification on his work Mac led to a
  page of text and seemed to do nothing.
* **Update**: [page](/modules/page.md): a kept Jira token shows as saved,
  with **Replace the token** opening a box for a new one, rather than an
  empty box beside it. After a Test or a refusal, the page shows a cloud ID
  back only if it is one, so a token pasted into that box by mistake isn't
  shown in the page, and the box is labelled as only for a token with
  scopes. *Why:* the owner found the empty box odd, and the two boxes easy
  to mix up.
* **Update**: [Running it](/tooling/operations.md) says how to update an
  install, from a release or a checkout, fixing what `doctor` names before
  `start`, a Jira project's shape among them, and how to uninstall, step by
  step in order, saying which step loses state. *Why:* the owner runs a
  source build on a company Mac, and asked for ways to update and undo it.
* **Update**: a Jira project in the orchestrator config is always an object,
  `"KW": {"repos": ["kodalitywasm"]}` for one repo
  ([tickets](/modules/tickets.md), [Machine setup](/tooling/machine-setup.md),
  [page](/modules/page.md)). **Break:** a repo's name alone,
  `"KW": "kodalitywasm"`, no longer loads. The error names the project and
  the object to write instead, and comes from loading the config, so
  `doctor`, `start`, `serve` and the page all say it. *Why:* the owner
  prefers clean code to backward compatibility while nothing but their own
  machines reads these files, as with each break below.
* **Update**: a resolve result's threads carry their `verdict` alone
  ([task](/modules/task.md)). **Break:** the `fixed` flag beside it is gone,
  and a thread whose verdict is empty or none of the three needs a person.
* **Update**: a publish record is a run's only when it names the run its
  task names ([publish](/workflows/publish.md), [flow](/modules/flow.md)).
  **Break:** a record from before records named their run starts over, as
  another run's does, where it was taken as the run's.
* **Update**: the App key from before logins is no longer looked for
  ([app](/modules/app.md), [CLI](/modules/cli.md), [run](/workflows/run.md),
  [seatbelt](/modules/seatbelt.md), [Security](/standards/security.md),
  [Machine setup](/tooling/machine-setup.md)). **Break:** the worker's guard
  and the checks' sandbox look for the login alone, so a user that can read
  such a key is no longer refused: revoke it on the App's page, and delete
  it. A `private_key` line left in an App config does nothing, and the
  config still loads. The roadmap drops the gap of pull requests the App's
  bot opened, which no code handles, and [resolve](/workflows/resolve.md)
  says only that a bot's pull request is left alone.
* **Correction**: [Security](/standards/security.md) said a worker of its own
  user refuses repo configs that user can write. It refuses those it could
  change, which takes in ones it owns and could make writable again, and
  ones a folder above lets it replace, as [CLI](/modules/cli.md) says.
* **Update**: [releases](/tooling/releases.md) and
  [Running it](/tooling/operations.md): every release carries an example
  repo config, `example-repo.json`, so an install needs no checkout for
  its first config, and moving from a source build copies each config the
  sources name, the shipped example too if it is in use. A separate
  worker's repo configs are read through the folder its guard judged,
  never through a link it could point elsewhere afterwards. Found by the
  CodeRabbit CLI review.
* **Update**: [Running it](/tooling/operations.md), [doctor](/modules/doctor.md)
  and [launchd](/modules/launchd.md): moving from a source build to an
  installed one. The runbook lists what a checkout's setup left and what to
  do with each, in order, and `doctor` checks which binary the background
  job runs, warning while it runs another and failing once that one is
  gone, since the job then fails at every login. *Why:* the owner asked
  that anything the installed tool replaces be undone.
* **Creation**: [Releases](/tooling/releases.md) and
  [buildinfo](/modules/buildinfo.md). A pushed version tag runs the gate,
  builds both binaries for Apple silicon and Intel Macs, and attaches them,
  with `SHA256SUMS` and `install.sh`, to a release of this repository.
  `install.sh` installs one with `gh`, as the person running it, checked
  against `SHA256SUMS`. Both binaries say which build they are with
  `version`. *Why:* the owner wants the framework installable without a
  checkout, and nothing public.
* **Update**: the repo configs default to `~/.agy-sdlc/repos` in every
  command, not `config/repos` under the current folder, so an installed
  binary works from any folder ([CLI](/modules/cli.md),
  [repoconfig](/modules/repoconfig.md), [Running it](/tooling/operations.md),
  [Machine setup](/tooling/machine-setup.md), [run](/workflows/run.md),
  [page](/modules/page.md), [What this is](/orientation/what-this-is.md),
  [Go conventions](/standards/go-conventions.md)). `init` makes the folder,
  `doctor` says when it is missing, and a worker of its own user refuses
  repo configs it could change, since the default is in its own home: they
  must belong to another user and be closed to it, all the way up
  ([CLI](/modules/cli.md)). Read-only alone was refused in review, since a
  user may make what it owns writable again. [CI](/tooling/ci-gates.md) points at the
  release workflow.
* **Update**: a Jira project of several repos, in [tickets](/modules/tickets.md),
  [orchestrate](/workflows/orchestrate.md), [page](/modules/page.md),
  [Machine setup](/tooling/machine-setup.md) and
  [Running it](/tooling/operations.md).
  - A project maps to one repo config, as before, or to several, with
    components mapped to its repos.
  - Each ticket names its repo with a `repo:<name>` label, else components
    that point to one, else the project's only repo; the agent never
    guesses.
  - A ticket that names no single repo goes to `waiting` with a note saying
    how, once, and the next pass that finds it named takes it up, with no
    retry.
  - A move to another repo while a plan waits for approval plans again.
  - The page's Jira form takes `KEY=repo,repo` and `KEY/Component=repo`.
  *Why:* the owner's company has Jira projects across Android, iOS and
  backend repos, which one repo per project couldn't take.
* **Update**: [page](/modules/page.md): the page's new look, from the
  mockup the owner approved: one column under a bar with the passes'
  heartbeat, the views and Pause; a count of what needs the owner, works,
  is open and waits; sections by urgency, each record a row with its state
  as a word in a pill; a timeline for a record's history; panels for setup.
  Dark first, with a light theme where the system asks, the system's fonts,
  and inline SVG icons, so nothing is loaded. A skip link, labelled fields
  with their help tied to them, the current view marked, and motion that
  stops where reduced motion is asked. Still no script and no style
  attribute, which tests now check on every template, with every field's
  label. The setup page says when a repo's checks are sandboxed. *Why:* the
  page was plain, and it is what people see first.
* **Update**: [run](/workflows/run.md): the brief forbids the agent to add
  or change a verification, approval or sign-off in anyone's name. *Why:*
  live on KodalityWasm #58, in the shakedown on the owner's Mac, it added a
  `verified` entry in the owner's name to a doc's frontmatter, which the
  repo's checks and CodeRabbit let through.
* **Correction**: [doctor](/modules/doctor.md) listed a login ending within
  14 days among the checks that fail. The code warns, and `doctor` still
  exits 0. Found while checking the runbook against the code.
* **Update**: [seatbelt](/modules/seatbelt.md) and
  [worker](/modules/worker.md): a sandboxed task is kept from the secret
  files the orchestrator config names as the task starts, not only those
  named when `serve` started. A Jira token the page saved, or a config
  edited by hand, outside the secrets folder, was readable by sandboxed
  checks until a restart. A config that can't be read fails the task.
  Found by the CodeRabbit CLI review.
* **Update**: [page](/modules/page.md): an action waiting as `serve` stops
  either runs, with its answer, or is given up and never runs, settled
  once. The pass loop could take one after the page had said nothing was
  done, since its `select` picks among ready cases at random. Found by the
  CodeRabbit CLI review.
* **Update**: [launchd](/modules/launchd.md) and
  [Machine setup](/tooling/machine-setup.md): `start` withholds from the job
  a proxy whose address holds a user name or password however it is
  written. One with no scheme, such as `me:secret@proxy.corp:3128`, which
  curl and Go read as `http://`, reached the job's file, since `url.Parse`
  took its user name for the scheme. Found by the CodeRabbit CLI review.
* **Update**: the work root and the repo configs must be apart both ways.
  `serve --shared-user`, `init` and `doctor` refused a work root that held
  the repo configs, but not one inside them, from which agy could write
  beside the configs the orchestrator and the worker trust
  ([Security](/standards/security.md), [orchestrate](/workflows/orchestrate.md),
  [doctor](/modules/doctor.md), [Machine setup](/tooling/machine-setup.md)).
  Found by the CodeRabbit CLI review.
* **Creation**: [Running it](/tooling/operations.md), the day-to-day
  runbook: first-time setup in order, `serve` beside `start` under launchd,
  what waits on the owner and how to answer it, where every file lives and
  what is safe to delete, what to do when something is wrong, upgrades, and
  what to turn on later, with a command reference for both binaries. *Why:*
  how to run the framework was spread across Machine setup, the CLI,
  orchestrate, the page and launchd, and the owner asked for one guide.
* **Update**: from an independent review of scoped Jira tokens and the
  "picked up" comment ([tickets](/modules/tickets.md),
  [page](/modules/page.md), [Security](/standards/security.md),
  [Machine setup](/tooling/machine-setup.md),
  [orchestrate](/workflows/orchestrate.md)):
  - With a cloud ID, the page and the doctor ask the site which cloud ID is
    its own before the token goes to the gateway, and refuse another
    site's. One copied from a sandbox of the same organisation passed the
    test, and sent every request there while every link named the site.
  - Jira's requests follow a redirect only within the scheme and host they
    were sent to, since Go keeps the token on a redirect to the same host
    whatever the scheme.
  - A `cloud_id` that isn't one is refused without being quoted, as
    `base_url` is, since what was put there by mistake can be a token.
  - A refused token says what to check: the cloud ID and the token's
    scopes, or, without a cloud ID, that a token with scopes needs one.
  - [orchestrate](/workflows/orchestrate.md) says what becomes of the
    picked-up comment while a note still waits: the note is kept and the
    comment isn't posted, since a record holds one note, where the change
    had said the note goes first. It also says that a record that can't be
    saved posts its message again on each pass.
  - The tests now catch what they didn't: requests going to the site
    rather than the gateway, the gateway's path losing the cloud ID, the
    cloud ID's part in keeping a saved token, the form's check of it, and
    its way through the page.
* **Update**: [page](/modules/page.md) and [Security](/standards/security.md),
  from a review of the Jira step built on this one. A save on the page
  writes Jira's token and then switches the config, and whatever read the
  two in between could pair the old site with the new token: a test with
  the token left blank, the page's checks, or a pass. All three now read
  them under the lock a save holds, and a config that can't be read keeps
  its token with it. The token field's hint says which site and email a
  kept token is for.
* **Correction**: [page](/modules/page.md) said a save writes the config and
  then the token, but the token is written first, once the config is known
  good, and the config switched into place after it.
* **Update**: from an independent review of `init` and `doctor`
  ([doctor](/modules/doctor.md), [gitx](/modules/gitx.md),
  [Security](/standards/security.md), [repoconfig](/modules/repoconfig.md),
  [models](/modules/models.md), [Machine setup](/tooling/machine-setup.md)):
  - `gitx.Reach` names `GIT_DIR=/dev/null`. `ls-remote` read the config of
    a repository around its working directory, where `clone` looks for
    none, so a `core.sshCommand` planted there ran in the orchestrator, and
    an `insteadOf` sent the check elsewhere. It also wants the branch by
    its whole name, since `ls-remote` matches the ends of names.
  - `doctor` fails a command rule that lets agy run git, a shell or
    anything at all, judged by trying the rule on such commands rather
    than by its spelling. It warns on a rule of a kind it doesn't know, and
    judges trusted workspaces by what they hold. `init` writes each rule
    with every character taken literally, so a `||` in a check no longer
    lets everything through.
  - `init` and `doctor` refuse a work root from which agy could write what
    the orchestrator trusts, as `serve --shared-user` does, resolved as it
    resolves it. `init` refuses before it makes anything.
  - `init` makes private the folders that aren't, and refuses a link or
    another user's folder, which `doctor` fails, as the worker socket does.
  - The login is judged after `Who` renews it, and by the login GitHub
    names; the models as `serve` takes them; and each clone URL as a repo
    on github.com.
  - A repo config refuses a clone URL that holds a password or token, git's
    errors hide a URL's user and password, and Jira's and Ollama's
    addresses are refused with one, unquoted.
  - Smaller: settings or a token file that is a pipe fail rather than
    hang; agy's settings are checked even when the orchestrator config
    doesn't load; each fix suits its failure; and `init` says which flags
    it left unused, and which repos its rules leave out.
* **Correction**: [doctor](/modules/doctor.md) said `init` checks every
  answer before it writes anything, but it made the folders before it
  found the App config missing. It now checks first.
* **Correction**: [gitx](/modules/gitx.md) said `Reach` reads a remote as
  `Clone` does, with none of the user's git config, and that only `Clone`
  passes the SSH agent. `Reach` read the config of a repository around it,
  and passes the agent too. [Security](/standards/security.md) said every
  git call names its git directory, which `Reach` didn't.
* **Update**: [tickets](/modules/tickets.md), for a Jira API token with
  scopes, whose requests go through Atlassian's gateway with the site's
  cloud ID, and the scopes it needs; [Machine setup](/tooling/machine-setup.md)
  and [page](/modules/page.md), for `cloud_id`. *Why:* an enterprise may
  allow only tokens with scopes, which the site's own address refuses.
* **Update**: [orchestrate](/workflows/orchestrate.md), for the comment
  that tells a ticket the agent picked it up, and that its pull request
  follows. *Why:* the owner asked for it with the page; until now a ticket
  heard nothing between its approval and its pull request.
* **Update**: [page](/modules/page.md), with setup: the GitHub login through
  the device flow, Jira tested before it is saved, which repos' issues are
  tickets, the App's repositories with a first config for each one without,
  a test notification, every `doctor` check, and a restart under launchd so
  a setting changed by hand takes effect. Saving keeps every other setting,
  one save at a time, and refuses a config `serve` wouldn't take; the saved
  Jira token goes to its own site alone, and a login that isn't the
  owner's is refused. Also [launchd](/modules/launchd.md), for the restart,
  [githubauth](/modules/githubauth.md), for a login saved under the renewal
  lock, [orchestrate](/workflows/orchestrate.md), whose ticket sources are
  now read from the config on every pass, so what the page saves holds
  from the next one, [Machine setup](/tooling/machine-setup.md) and
  [Security](/standards/security.md). *Why:* the owner asked for setup on
  the page, not in files.
* **Creation**: [page](/modules/page.md), the orchestrator's page on this
  machine, and [launchd](/modules/launchd.md), which keeps the orchestrator
  running on a Mac.
  - `serve --page` offers the page: what waits on the owner, what is working
    and queued, the open pull requests, what is done, and each record's
    history. Approve and retry run between passes, never during one; pause
    and resume apply at once.
  - Only this machine, and only its link, open it: a loopback address, a
    random key in every path, made afresh each run so none outlives it, its
    own address as the Host, actions as POSTs from the page, no scripts, no
    referrer, and the link never on a command line, nor followed while
    `serve` isn't running.
  - `start` runs `serve` with the page under launchd and opens it; `stop`
    stops it; `page` opens it again.
  - *Why:* the owner asked for easy setup on an enterprise Mac, with status
    and actions on a local page rather than commands that need `serve`
    stopped.
* **Update**: [queue](/modules/queue.md), for `Pause`, `Resume` and
  `Snapshot`: a pause holds every claim, whichever worker asks, and the
  passes, `tick` included, across restarts.
* **Update**: [orchestrate](/workflows/orchestrate.md), with the page, the
  new commands and pausing; [Machine setup](/tooling/machine-setup.md), with
  starting under launchd; [Security](/standards/security.md), with how the
  page is guarded and what that doesn't stop; and [store](/modules/store.md),
  since an approval on this machine may come from the page.

## 2026-10-14

* **Creation**: [doctor](/modules/doctor.md), and the orchestrator's
  `init` and `doctor` commands, the engine of the setup page to come.
  - `init` makes the framework's folders, private, and the first App and
    orchestrator configs from its flags, keeping any already there, and
    lists the permissions agy needs. It checks every answer before it
    writes.
  - `doctor` checks the programs, the folders, the configs, the owner's
    login with GitHub, each repo's remote and tools, agy's permissions
    against the work root and the repos' `agent_may_run` checks, and Jira,
    the models and the webhooks where configured. Each result says how to
    fix it, and a failure exits 1.
  - New beneath it: `gitx.Reach`, Jira's `Myself` and `models.Missing`
    ([gitx](/modules/gitx.md), [tickets](/modules/tickets.md),
    [models](/modules/models.md)).
* **Update**: [orchestrate](/workflows/orchestrate.md) and
  [Machine setup](/tooling/machine-setup.md), for `init` and `doctor`.
* **Creation**: [seatbelt](/modules/seatbelt.md). A repo config's
  `sandbox_checks` runs its setup and checks in macOS's Seatbelt sandbox,
  where they can't themselves use the owner's login wherever it is, the
  framework's secrets folder, `~/.ssh`, gh's config, agy's settings in
  `~/.gemini` or the keychains' files, under any of their names, nor ask
  the login keychain's server. The profile denies on top of
  `(allow default)`, so it is a bar to reading the keys, not a wall: a
  check bent on it can leave a program for something outside the sandbox to
  run, and the concept says so. Off by default, and where there is no
  Seatbelt a run of such a repo fails rather than run them bare. *Why:* on
  a single-user Mac the checks run as the owner, and an enterprise Mac may
  not allow a second user.
* **Update**: [repoconfig](/modules/repoconfig.md), [run](/workflows/run.md),
  [run package](/modules/run.md), [worker](/modules/worker.md),
  [app](/modules/app.md), [Security](/standards/security.md) and
  [Machine setup](/tooling/machine-setup.md), for `sandbox_checks`.
* **Update**: a copy of each repo kept between runs, in
  [gitx](/modules/gitx.md), [run](/workflows/run.md),
  [worker](/modules/worker.md), [lock](/modules/lock.md),
  [How work flows](/orientation/how-work-flows.md),
  [Security](/standards/security.md) and
  [Machine setup](/tooling/machine-setup.md).
  - Each run clones through a bare, shallow copy of its repo in
    `<state>/copies/`, so it fetches only what changed since the last run.
  - Nothing in the copy is trusted, since a check could have written it:
    - the run's commit is the one the remote names, asked by `ls-remote`
      naming no repository;
    - its config is written afresh and its alternates and grafts removed;
    - the fetch overrides each setting known to run a program, should a
      process that outlived its check write one in the moment before git
      reads it, and allows the URL's own protocol alone;
    - the run's own clone goes through git's transport, which checks every
      object against its name;
    - the clone must hold the commit the remote named.

    A copy that fails any of it is made again from scratch, and only https,
    SSH and local paths are fetched through one.
  - *Why:* every run cloned afresh, which takes seconds for KodalityWasm
    but minutes for a large repo, on every run and every fix round.
* **Creation**: [worker](/modules/worker.md), the loop that runs tasks from
  the queue, moved out of `agy-worker` into a package of its own so the
  orchestrator can run it too. `agy-worker run` and `serve` are thin
  wrappers over it.
* **Update**: one program on a single-user Mac, in
  [orchestrate](/workflows/orchestrate.md),
  [How work flows](/orientation/how-work-flows.md),
  [Security](/standards/security.md),
  [What this is](/orientation/what-this-is.md),
  [Machine setup](/tooling/machine-setup.md), [CLI](/modules/cli.md),
  [lock](/modules/lock.md), [run](/workflows/run.md), [app](/modules/app.md),
  [run package](/modules/run.md), [queue](/modules/queue.md),
  the [glossary](/orientation/glossary.md),
  [Architecture tests](/tooling/architecture-tests.md) and
  [Target architecture](/orientation/target-architecture.md).
  - `agy-orchestrator serve --shared-user` runs the tasks in its own
    process, through the worker's loop. Without the flag it runs no agent
    code. The flag is its opt-in, with the worker's warning, since it can
    always read the login it acts with.
  - It refuses a work root that overlaps its state, the queue or the
    outputs, or holds the repo configs, its config, the App config or the
    login, all of which agy could then write. It takes the worker's lock,
    so `agy-worker serve` can't serve the same queue meanwhile.
    `--worker-socket` is refused beside it.
  - Each pass wakes the worker, and each report starts a pass sooner.
    Stopping `serve` stops the task it is running, which goes back to the
    queue to start over. A run stopped before it reported counts nothing
    toward its ticket's spend.
  - *Why:* on a single-user Mac the checks can read the login whichever
    process starts them, so a second process added a step to running it and
    nothing to its safety. The separate worker stays for a second user.
* **Update**: from an independent review of the change, for both commands
  that run tasks ([worker](/modules/worker.md), [queue](/modules/queue.md)):
  - a report on a claim put back meanwhile is refused by the local queue,
    as over the socket, rather than stopping the worker, and with it an
    orchestrator that runs it;
  - closing the terminal stops them cleanly, unless nohup ignores it.
    Before, the task's programs ran on, outside every lock;
  - their lines drop every control character, line breaks too, so the
    agent's words can't start a line of their own;
  - `agy-worker serve` refuses an `--idle` of 0, which would poll without
    rest.
* **Correction**: [Security](/standards/security.md) and [CLI](/modules/cli.md)
  said `--shared-user` warns on every run, but `agy-worker serve` warns
  once, when it starts.
* **Correction**: [run package](/modules/run.md) said `NewLayout` refuses
  any arrangement where one root is inside the other, but it compared
  spellings: `/` as the work root, and one directory reached by two paths,
  got through. It now compares what the paths name. The orchestrator's
  check that `--state` and `--outputs` are apart takes `/` as holding
  everything too.

* **Update**: [Code review](/tooling/code-review.md): a pull request opens as
  a draft, goes ready once CI and the CLI review are clean, and merges after
  CodeRabbit's summary or 30 minutes without one. An agent that can't run
  the CLI, as in a cloud session, says so, and the review runs on the
  owner's Mac. *Why:* this lived only in the roadmap, under In review, and
  agents in cloud sessions now take steps.
* **Update**: how fix rounds answer review threads, in
  [resolve](/workflows/resolve.md), [publish](/workflows/publish.md),
  [run](/workflows/run.md), [publish package](/modules/publish.md),
  [resolve package](/modules/resolve.md), [task](/modules/task.md),
  [agy](/modules/agy.md), [repoconfig](/modules/repoconfig.md),
  [Security](/standards/security.md), the [glossary](/orientation/glossary.md)
  and [How work flows](/orientation/how-work-flows.md).
  - Each thread gets a verdict, answered on the thread:
    - fixed: the fix and its commit, and resolved when a bot started it;
    - invalid: the reason, and the work carries on;
    - needs a person: the question, and only these hand off.
  - A round that changed nothing answers without a push.
  - Verdicts that can't be believed need a person.
  - A teammate's thread counts once the owner reacts 👍 or ❤️ or replies, or
    CodeRabbit replies.
  - The brief names each asker's role.
  - Every comment the agent posts on a pull request opens with a visible
    tag.
  - *Why:* live on KodalityWasm #56, a thread the agent declined got no
    answer, came back each round, and handed the pull request off twice.
* **Update**: [notify](/modules/notify.md): a subtitle that begins like a
  property list, with a bracket, brace, parenthesis, angle bracket or quote,
  stays text to terminal-notifier. Found by the CodeRabbit CLI review.
* **Update**: the brief lists each protected path once
  ([repoconfig](/modules/repoconfig.md)).

* **Update**: [run](/workflows/run.md), [run package](/modules/run.md),
  [coderabbit](/modules/coderabbit.md) and [CLI](/modules/cli.md), for two
  gaps the live test on KodalityWasm #55 found.
  - The worker waits out a review the CodeRabbit CLI refused for its rate
    limit, up to 3 times and within `max_duration`, and a refusal spends no
    review. An 8-second wait had cost a whole run.
  - Each run's checkout and git directory go once its result is written,
    about 230 MB each for KodalityWasm. `--keep-checkout` leaves them.
* **Update**: [notify](/modules/notify.md),
  [orchestrate](/workflows/orchestrate.md) and
  [Machine setup](/tooling/machine-setup.md). With terminal-notifier
  installed, a click on a notice opens the pull request, or the ticket, and
  a later notice about the same ticket replaces the earlier one. No text from
  a ticket reaches its options, and the message goes in through standard
  input. A notice it can't show goes through osascript. Live, a click opened
  KodalityWasm #56, and a message sent through standard input showed.

* **Correction**: [githubauth](/modules/githubauth.md) said
  `--github-login` sets the login file, but only `login`, `logout` and
  `whoami` read the flag, while the orchestrator acted with the App
  config's `login`. Set apart, they would log in to one file and act with
  another. Now every orchestrator command uses one: `--github-login` when
  given, or else the App config's `login` ([app](/modules/app.md)). A
  config that can't be read or parsed stops `logout`, rather than have it
  forget the default login in place of the one the config may name.

* **Update**: acting on GitHub as the owner, in
  [publish](/workflows/publish.md), [resolve](/workflows/resolve.md),
  [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md),
  [app](/modules/app.md), [githubapp](/modules/githubapp.md),
  [githubauth](/modules/githubauth.md),
  [publish package](/modules/publish.md),
  [resolve package](/modules/resolve.md), [flow](/modules/flow.md),
  [tickets](/modules/tickets.md), [repoconfig](/modules/repoconfig.md),
  [CLI](/modules/cli.md), [run](/workflows/run.md),
  [Machine setup](/tooling/machine-setup.md) and the orientation concepts.
  - Everything on GitHub goes through the owner's login. The App never acts
    as itself: it has no key and mints no tokens. A session is no longer
    cut to one repo, which a person's login can't be.
  - The agent's work is marked as its own: a banner and the
    `agent-authored` label on each pull request, the App's bot as the
    commits' author, or co-author with `commit_author: owner`, and a hidden
    marker in everything it posts on a pull request.
  - The resolver knows the agent's pull requests and comments by the
    owner's account and the marker together. A review made only of the
    agent's replies isn't the owner's.
  - The repo config's `reviewers`, people or teams of the repository's own
    organization, are asked when a draft goes ready, since GitHub won't ask
    a pull request's author. The label is a publishing step of its own.
  - The worker's guard looks for the owner's login, named by
    `--owner-login`, which replaces `--owner-key`.
  - *Why:* CodeRabbit didn't act on a review request from the App's bot,
    live on KodalityWasm #54. And acting as the App took its key on every
    machine, where it could act on every repository the App is installed
    on.
* **Creation**: [notify](/modules/notify.md). The orchestrator shows a
  macOS notification when a ticket needs the owner or a pull request goes
  ready. GitHub doesn't tell people about their own actions, and the
  agent's are in the owner's name. `"notify": false` turns it off.
* **Correction**: [Machine setup](/tooling/machine-setup.md) said no live
  promotion had run, but the live test on KodalityWasm #54 made the draft
  ready after its 30-minute wait.

* **Creation**: [githubauth](/modules/githubauth.md).
  - The owner logs in to GitHub through the App, with GitHub's device
    flow: `agy-orchestrator login`, `whoami` and `logout`.
  - The token acts as the owner, with the App's badge, and is limited to
    their access, the App's permissions and its repositories.
  - Logging in and renewing take only the App's public client ID, so no
    App secret ships with the tool.
  - Renewals take a lock, so two processes never spend one refresh token.
  - The login refuses a GitHub address that isn't https, except on the
    loopback.
  - It is the first step of acting on GitHub as the owner rather than as
    the App. Live on KodalityWasm #54, CodeRabbit didn't act on a review
    request from the App's bot, and one App's key on every user's machine
    can act on every repository it's installed on.
* **Update**: [Security](/standards/security.md), [app](/modules/app.md)
  and [orchestrate](/workflows/orchestrate.md), for the login.

* **Correction**: [agy](/modules/agy.md) showed `--model` and `--sandbox` on
  every run, but each is passed only when it is set.
* **Update**: [agy](/modules/agy.md) and [coderabbit](/modules/coderabbit.md)
  say what `Run` and `Review` promise, and those promises now have tests,
  with the test binary standing in for each CLI. Before, nothing tested
  either. The tests cover:
  - the exact arguments, and a prompt that reaches agy as one argument with
    no shell between;
  - a scrubbed environment, carrying the trusted git directory to the
    review;
  - the checkout as the directory;
  - the CLI's exit code as the run's or the review's own;
  - the review's timeout, and stderr kept when no review completed.
* **Update**: [gitx](/modules/gitx.md), [run](/modules/run.md) and
  [flow](/modules/flow.md) say what the clone, the check runner and reading a
  pull request's state promise, and those promises now have tests. Before,
  nothing tested them.
  - The clone takes one commit of one branch, keeps its git directory
    apart, and passes the SSH agent alone.
  - A check runs in the checkout with only its own environment, and what it
    leaves running is killed.
  - `State` reads with a token for Pull requests read alone.

* **Correction**: [What this is](/orientation/what-this-is.md) and
  [Target architecture](/orientation/target-architecture.md) still called
  webhooks, and a budget per task, design ahead of the code, though both have
  shipped. What this is also had the worker serving a queue, which the
  orchestrator keeps, and left drafts out of the publisher's and the
  resolver's jobs. Found by a review of the whole system.
* **Update**: [How work flows](/orientation/how-work-flows.md), rewritten for
  the system as it is: the orchestrator and the worker joined by the queue, a
  pull request's life from draft to handoff, the records each side keeps,
  and the tokens each step mints. It described only the hand-run commands
  joined by files, and its resolve row left out the Contents write that
  readying a draft needs.
* **Correction**: [task](/modules/task.md) said a person writes new tasks
  and the orchestrator will, though it has since the orchestrator was built.
* **Correction**: [orchestrate](/workflows/orchestrate.md) said every step
  that can fail has a limit, but nothing bounded the worker's clone. A
  connection that died mid-clone held the worker, and every task queued
  behind it, for good, and the run's time cap, checked between rounds, never
  came. The clone now gets 10 minutes, and [run](/workflows/run.md) lists
  each step's limit. Found by a review of the whole system.
* **Update**: [publish](/workflows/publish.md), [flow](/modules/flow.md) and
  [orchestrate](/workflows/orchestrate.md), from the same review.
  - A publish record is for one run of its task, named by the task's new
    `issued` time, which only the orchestrator and the resolver set
    ([task](/modules/task.md)). Another run starts the record over, done or
    not, before anything in it is checked. [resolve](/workflows/resolve.md)
    says a round planned again keeps its ID.
    - Before, a retried ticket whose earlier run had pushed but opened no
      pull request had its pull request opened from the earlier run's
      commit, under the new run's description.
    - And a fix round that handed off without pushing left a done record
      under its task ID. After the owner's review the round was planned
      again under that ID and taken as published, so its fix never went up,
      and it ran again on every pass until the ticket's spend cap.
    - A record from before records named their run is taken as this run's,
      as it was then.
  - A pull request that a failing publish opened stays on the ticket's
    record, so its handoff goes on it, and `retry` can't start the ticket
    over beside it. So a publish record that doesn't parse now comes back
    empty, with its error: JSON fills in what it can before it fails, and
    none of that was checked.
  - A result that says it finished more than an hour from now counts nothing
    toward the spend cap. Counted, it would leave every later one uncounted.

* **Update**: [proc](/modules/proc.md) says `Group` needs a command from
  `exec.CommandContext`, as every caller's is, and that its promises now
  have tests of their own, where before only its callers' tests touched it.

* **Update**: [orchestrate](/workflows/orchestrate.md) and
  [store](/modules/store.md). Reading a published pull request that fails on
  every pass for a day, with none that worked between, hands it to a person
  with the last error. Before, it was retried forever and told nobody, so a
  review too large to read, or a broken record of the publisher's, stalled
  its pull request unseen.

* **Update**: [task](/modules/task.md), [run](/workflows/run.md),
  [repoconfig](/modules/repoconfig.md) and
  [orchestrate](/workflows/orchestrate.md), for a wall-clock cap per run.
  A task's budget gains `max_duration`, 2 hours by default: once a run has
  taken it, no further fix round starts, and the task goes to a person with
  the work so far. A round already running finishes.

* **Update**: [orchestrate](/workflows/orchestrate.md),
  [repoconfig](/modules/repoconfig.md), [store](/modules/store.md),
  [flow](/modules/flow.md), [run](/workflows/run.md) and
  [task](/modules/task.md), for a spend cap per ticket. The orchestrator adds
  each run's tokens and CodeRabbit reviews, as its result reports them, to
  the ticket's record, and starts no new run past the repo config's `spend`,
  10,000,000 tokens and 15 reviews by default: a retry, a lost task queued
  again or a fix round. The ticket gets a note, or the pull request a
  handoff. The owner's review that lifts the cap label, or `retry`, starts
  the count again.
  - After an independent review: a report is applied to its record once,
    and a result counted once, even after a crash between saving and
    acknowledging it, or when a failed run left an earlier run's result
    behind. A claim is cut to twice the run's token budget and its review
    budget, so a forged one can't wrap the sums, and only the owner's
    review that lifts the label resets them. A spend cap below one run's
    budget is refused.
* **Correction**: [store](/modules/store.md) said a record held the tokens
  spent, but nothing ever filled its `tokens` field. It does now.
* **Update**: [Machine setup](/tooling/machine-setup.md) says where GitHub
  keeps an App's private key now, on its Credentials tab rather than General,
  along with its Client ID and how to install it.
* **Update**: [Conformance](/tooling/okf-conformance.md)'s check of the root
  AGENTS.md now resolves its every relative link, including the new
  `ROADMAP.md`, where the build's status lives outside the bundle, and
  refuses one that leaves the repo. Both link checks now also read links
  with titles and reference definitions, and ignore a link's query.
* **Update**: [task](/modules/task.md), [run](/workflows/run.md),
  [repoconfig](/modules/repoconfig.md) and
  [orchestrate](/workflows/orchestrate.md), for per-task budgets.
  - A task's budget now caps the tokens the agent uses, 2,000,000 by
    default, and its CodeRabbit CLI reviews, 3 by default, alongside its fix
    rounds. Spent tokens stop the next fix round, and a round that passes its
    checks with no review left goes to a person; both carry the patch.
  - Each repo config's `budget` sets them for every task the orchestrator
    makes, new or a fix round, and is checked like a task's.
  - After an independent review: the budget is per run, as the concepts now
    say, since a retry starts afresh. A run whose usage agy didn't report
    isn't trusted, so the token cap can't be skipped. A repo config refuses
    unknown keys, so a misspelled budget field fails rather than falling
    back to the default, and `agent_timeout` is capped at 2 hours.
* **Update**: [resolve](/workflows/resolve.md), [publish](/workflows/publish.md),
  [resolve package](/modules/resolve.md), [publish package](/modules/publish.md),
  [flow](/modules/flow.md), [app](/modules/app.md),
  [orchestrate](/workflows/orchestrate.md) and
  [Machine setup](/tooling/machine-setup.md), after an independent review of
  the draft flow and a read of CodeRabbit's real comments.
  - A draft goes ready only on positive evidence that CodeRabbit reviewed its
    head: a review of that commit, or the head as the newest commit of its
    summary's recent-review section, once that has stood for 2 minutes. Its
    rate-limit notice names the head it would have reviewed, so nothing else
    in the summary counts.
  - The 30-minute wait counts from when the resolver first saw the head, in
    its own state.
  - A pull request that has been ready before, and is a draft again, stays one.
  - Every handoff readies the draft the agent opened, and a promotion that
    keeps failing is handed off after 10 tries in a row.
  - The ready note is checked before anything is written, and posted once
    per head, before the draft goes ready, which comes last.
  - A repository that can't have drafts gets a pull request that opens ready
    and asks for review at once. A record from before drafts asks for the
    review it missed.
  - CodeRabbit is picked out of `review_bots` by name. Only its bot's own
    comments count, and its summary is its first.
  - CodeRabbit skips the App's pull requests as a bot's, so the App asks it,
    with `@coderabbitai review`, once for each head of a draft, and the wait
    counts from the request. [Security](/standards/security.md) names that
    fixed comment as the one command the App gives a bot.
  - After a second review: the tokens that promote and hand off carry
    Contents write, which GitHub requires to make a draft ready. Only
    failures to act count toward a handoff, so an outage of reads doesn't
    hand off every pull request. The App's own comments count only from its
    bot account. A handoff cut short is finished on the next pass.
  - After a third review: a handoff left unfinished is finished only while
    it applies, never twice; the token with Contents write is minted only
    to ready a draft, so a handoff never depends on it; and the request to
    CodeRabbit is recorded, so a head is asked about once.
* **Correction**: the first version of those concepts said a CodeRabbit
  summary edited after the head's commit date was a review of it. Whoever
  made the commit set that date, and CodeRabbit edits its summary when a
  review starts and when it is rate-limited, too. They also said a draft went
  ready at the cap, when no other handoff readied one, and that the App needed
  no extra permission to ready a draft, but GitHub requires Contents write.
  [Machine setup](/tooling/machine-setup.md) said CodeRabbit's dashboard could
  allow reviews of pull requests opened by bots; no setting in its schema
  does.

## 2026-10-13

* **Update**: [publish](/workflows/publish.md), [resolve](/workflows/resolve.md),
  [publish package](/modules/publish.md), [resolve package](/modules/resolve.md),
  [flow](/modules/flow.md), [orchestrate](/workflows/orchestrate.md) and
  [Machine setup](/tooling/machine-setup.md). The agent's pull requests open
  as drafts and go ready, with the owner asked to review, only once
  CodeRabbit's review of the head is clean, or once it is clear none is
  coming; CodeRabbit's threads on the draft run fix rounds first.
* **Update**: [queue](/modules/queue.md), [Machine setup](/tooling/machine-setup.md),
  [Security](/standards/security.md), [CLI](/modules/cli.md) and
  [Target architecture](/orientation/target-architecture.md), after an
  independent review of the worker socket.
  - The socket checks a report's claim before reading it, takes one report
    at a time, holds at most 4 connections, and logs what it refuses. It
    goes only in a directory it makes, under ones nobody else could change,
    for a group just for the two users.
  - An item claimed 3 times without a report is reported failed; a report
    with an unknown outcome is rejected; the orchestrator's passes and the
    socket share one lock on the queue.
  - The worker waits out an orchestrator restart, doesn't retry a refusal,
    and sends a report without its files, as a failure, when it can't read
    them.
  - The key guard checks the owner's key, named by `--owner-key`.
* **Correction**: [Security](/standards/security.md) said `agent-runner`
  can't reach the owner's files, and [Machine setup](/tooling/machine-setup.md)
  that `--app` made the key guard check the real key. macOS opens homes to
  every user's group until the owner runs `chmod 700 ~`, and `agent-runner`
  can't read the owner's App config, so the guard checked nothing. Also,
  [Target architecture](/orientation/target-architecture.md) said the
  intake dedupes by delivery ID; it dedupes by signed body.
* **Update**: [queue](/modules/queue.md), [Machine setup](/tooling/machine-setup.md),
  [Target architecture](/orientation/target-architecture.md),
  [Security](/standards/security.md), [CLI](/modules/cli.md),
  [orchestrate](/workflows/orchestrate.md) and
  [What this is](/orientation/what-this-is.md). The worker can run as its own
  user, reaching the queue only through a socket the orchestrator serves,
  with the files each report brings kept in the orchestrator's own outputs.
* **Creation**: [intake](/modules/intake.md). With `webhooks` in its config,
  `serve` takes signed GitHub and Jira events, which start a pass sooner.
* **Update**: [orchestrate](/workflows/orchestrate.md),
  [Target architecture](/orientation/target-architecture.md),
  [Security](/standards/security.md) and [Machine setup](/tooling/machine-setup.md),
  for webhooks.
* **Update**: [tickets](/modules/tickets.md). Jira times are read in more
  forms, and a comment whose time can't be read fails the read instead of
  being skipped. Found by the CodeRabbit CLI review.
* **Update**: [Go conventions](/standards/go-conventions.md). Tests run git
  in the scrubbed environment and reach only local remotes, after a test run
  under `git rebase --exec` inherited `GIT_DIR`, committed into the real
  repository and pushed it to GitHub. A test reproduces it.
* **Update**: [orchestrate](/workflows/orchestrate.md), [Security](/standards/security.md),
  [tickets](/modules/tickets.md), [models](/modules/models.md),
  [triage](/modules/triage.md), [store](/modules/store.md),
  [Architecture tests](/tooling/architecture-tests.md) and
  [Machine setup](/tooling/machine-setup.md), after an independent review of
  triage, planning and approval.
  - The owner approves exactly what runs. The request quotes the whole plan
    or drops it, an edit to the ticket plans again and asks again, and only
    a new, exact, unedited `/approve` from the owner after the request, by
    the ticket system's clock, counts. `approve` does the same at the
    command line.
  - Nothing skips approval unless the owner lists it, since a ticket can
    talk triage into any kind and risk. The default skip list is gone.
  - Ollama never truncates a prompt, its errors are read only in part, and
    its host must be this machine or use https.
  - The architecture tests ask `go list`, for macOS and Linux, and hold the
    worker to the standard library and this module.
  - Steps that call a model go last in a pass, and one failed model call
    leaves the rest for the next pass.
  - The orchestrator's config refuses unknown keys and skip entries that
    can't match.
* **Correction**: the same review found concepts that said more than the
  code did.
  - [orchestrate](/workflows/orchestrate.md) said every step had a limit, but
    waiting for approval had none. It said only an owner's comment with
    `/approve` as its first line counted, but "/approve" followed by anything
    counted, and so did a comment someone else edited.
  - [Architecture tests](/tooling/architecture-tests.md) said every Go file
    was read, but directories named `docs`, `okf` and `bin` were skipped, and
    nothing tested that the worker links only the standard library.
  - [models](/modules/models.md) said an answer stops at 1 MB, but error
    bodies had no limit.
  - [triage](/modules/triage.md) gave plans at most 300 words, which is only
    asked of the model.
  - [tickets](/modules/tickets.md) said the GitHub owner is the assignee, but
    it is the App config's `owner` login.
  - [What this is](/orientation/what-this-is.md) said triage and planning
    were only designed, [Go conventions](/standards/go-conventions.md) named
    one binary, and [run](/workflows/run.md) never mentioned the plan.
* **Creation**: [models](/modules/models.md), [triage](/modules/triage.md)
  and [Architecture tests](/tooling/architecture-tests.md).
  - Triage and planning run as ADK Go v2 agents, on Ollama locally through
    a standard-library adapter, or on Gemini through genai.
  - The owner's `/approve` comment releases work that needs approval.
  - The plan reaches the coding agent fenced.
  - ADK and genai are the module's first dependencies, held by tests to the
    two packages that use them, and out of the worker.
* **Update**: [orchestrate](/workflows/orchestrate.md),
  [Target architecture](/orientation/target-architecture.md),
  [Go conventions](/standards/go-conventions.md), [Security](/standards/security.md),
  [task](/modules/task.md), [run package](/modules/run.md),
  [tickets](/modules/tickets.md) and [Machine setup](/tooling/machine-setup.md),
  for the models, approval and the plan.
* **Correction**: [What this is](/orientation/what-this-is.md),
  [Machine setup](/tooling/machine-setup.md) and
  [orchestrate](/workflows/orchestrate.md) said the orchestrator and the
  worker run as two users sharing a queue. The code makes every directory 700
  and every file 600, so they run as one user today, with `--shared-user`. The
  two-user split, with group-shared queue and outputs, is in
  [Target architecture](/orientation/target-architecture.md). Found by the
  CodeRabbit CLI review.
* **Update**: [orchestrate](/workflows/orchestrate.md), [publish](/workflows/publish.md),
  [flow](/modules/flow.md), [queue](/modules/queue.md), [store](/modules/store.md),
  [tickets](/modules/tickets.md), [Security](/standards/security.md),
  [CLI](/modules/cli.md) and [Machine setup](/tooling/machine-setup.md), after
  an independent review of the orchestrator.
  - The publisher keeps its records in its own state, and checks them on
    every read.
  - A worker's report moves only the record waiting for it.
  - Every failing step has a limit before a person takes over, and fix-round
    failures are counted by the orchestrator.
  - Messages are saved and posted later, so none holds the work back.
  - The queue rejects files it can't use.
  - Jira checks the assignee when it reads a ticket again.
* **Correction**: [Security](/standards/security.md) said every text the
  publisher posts is scanned for credentials, but the GitHub link comment
  wasn't. The comment now carries only the pull request's URL. The
  orchestrator also said linking twice changes nothing; that holds for
  Jira's links, not for GitHub's comments.
* **Creation**: [orchestrate](/workflows/orchestrate.md),
  [tickets](/modules/tickets.md), [store](/modules/store.md),
  [queue](/modules/queue.md), [flow](/modules/flow.md) and
  [app](/modules/app.md).
  - The orchestrator: a durable state machine that polls GitHub Issues and
    Jira, hands tasks to the worker through a directory queue, publishes,
    links the ticket, and runs review rounds to the end.
  - The worker side: `agy-worker serve`.
  - Publishing and planning a round moved out of the CLI, so the CLI and the
    orchestrator share one implementation.
* **Update**: [What this is](/orientation/what-this-is.md),
  [Target architecture](/orientation/target-architecture.md),
  [Security](/standards/security.md), [Machine setup](/tooling/machine-setup.md),
  [CLI](/modules/cli.md), [lock](/modules/lock.md), the glossary and the
  workflows, for the orchestrator. The target architecture keeps only what is
  still ahead of the code: models at triage and plan, webhooks, cloud hosting
  and the worker's own user.
* **Update**: [publish package](/modules/publish.md). A handoff posts its
  comment only after the label and the assignment succeed, so a retry after a
  partial failure can't post it twice, and the resolver can't take a handoff
  that has a comment but no label as already done. Found by the CodeRabbit
  CLI review.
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
