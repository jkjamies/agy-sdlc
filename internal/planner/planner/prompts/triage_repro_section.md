Pre-planning UI bug reproduction is enabled for this repository (%s on %s):
- Set `needs_ui_repro` to `true` ONLY when `workable` is `true`, `kind` is `"bugfix"`, AND the reported issue can be observed and reproduced interactively in the running UI on clean `base_branch`.
- Leave `needs_ui_repro` `false` for features, refactors, docs, pure backend/unit/build issues, or tickets that do not describe an observable UI defect.
- When `needs_ui_repro` is `true`, include a concise `repro_hypothesis` (`suspected_path`, `steps`, `expected`, `observed`, `notes`) grounded strictly in the ticket and hydrated context so the blind UI reproducer knows where to start.
