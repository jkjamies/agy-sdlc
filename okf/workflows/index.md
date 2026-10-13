# Workflows

The three commands of `agy-worker`, end to end.

* [run](run.md) - The worker loop, from checkout to verified patch, with every check the change passes, the outcomes, the budget and the layout on disk.
* [publish](publish.md) - How a result reaches GitHub as the App, re-verified, pushed without overwriting, opened as a pull request or answered thread by thread, and resumed after a failure.
* [resolve](resolve.md) - How review on an agent's pull request becomes a planned fix round or a handoff, covering whose threads count, the cap, failures and the task it writes.
