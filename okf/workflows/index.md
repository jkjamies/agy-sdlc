# Workflows

The four end-to-end workflows that connect ticket intake to merged pull
requests across the orchestrator/worker trust boundary:

```mermaid
flowchart LR
    O["orchestrate<br/>intake · hydrate · plan · approve"]
    Q[("queue /<br/>Unix socket")]
    R["run (worker)<br/>checkout · agy · checks · 0/1-pass CLI review"]
    P["publish<br/>re-verify · lease push · Draft PR / replies"]
    S["resolve<br/>Draft→Ready→Step 2 handoff · threads/CI/syncs"]

    O -->|task| Q --> R -->|result + patch| Q --> O
    O --> P -->|PR / push| S -->|fix round task| Q
```

* [run](/workflows/run.md) - The worker loop, from slot checkout, checkpoint resume, and 3-way base merges to verified patch, covering two-tier path guards, risk-tiered 0/1-pass CLI review, budgets, and disk layout.
* [publish](/workflows/publish.md) - How a result reaches GitHub in the owner's name, independently re-verified (including 2-parent merges, two-tier protected/review-held paths, symlinks, and credentials), pushed with a lease, opened as a draft or branch-only commit, answered thread by thread, and resumed safely after failures.
* [resolve](/workflows/resolve.md) - How pull requests advance through two-step Draft→Ready→Reviewer Handoff promotion and turn review threads, failing CI checks, top-level owner comments, and base-branch syncs into planned fix rounds or handoffs.
* [orchestrate](/workflows/orchestrate.md) - How the orchestrator moves tickets, scheduled prompts, and adopted pull requests through async ModelPool planning, unified hydration, approval, worker execution, publishing, and review rounds.
