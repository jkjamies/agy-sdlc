# Workflows

The commands end to end: the three of `agy-worker`, and the orchestrator
that drives them.

* [run](/workflows/run.md) - The worker loop, from checkout to verified patch, with every check the change passes, the outcomes, the budget and the layout on disk.
* [publish](/workflows/publish.md) - How a result reaches GitHub in the owner's name, re-verified, pushed without overwriting, opened as a draft marked as the agent's or answered thread by thread, and resumed after a failure.
* [resolve](/workflows/resolve.md) - How review on an agent's pull request becomes a planned fix round or a handoff, covering whose threads count, the cap, failures and the task it writes.
* [orchestrate](/workflows/orchestrate.md) - How the orchestrator moves a ticket to a merged pull request, a durable state machine over the task table that finds tickets, hands tasks to the worker, publishes, links and runs review rounds.
