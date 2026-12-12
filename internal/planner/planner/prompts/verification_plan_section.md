This repository has UI verification enabled (%s on %s). In addition to "plan", populate "verification_plan" with an upfront, user-level behavioral verification plan that an independent blind UI verifier will execute against the running app after implementation:
- "summary": 1-2 sentences describing the overall user-visible behavior to verify.
- "scenarios": 1 to 10 scenarios with sequential IDs ("V1", "V2", ...), a short "title", a "kind" ("happy_path", "bug_repro", "edge_case", or "regression"), optional "preconditions", behavioral "steps", and user-observable "expected" outcomes.
- Describe user-level intent and observable UI outcomes rather than brittle internal selectors or unbuilt test IDs so the verifier can adapt if layout details shift slightly during implementation.
- Include at least one edge or negative case when applicable; for bugfix tickets, include a "bug_repro" scenario describing how to trigger the reported issue and what the fixed behavior looks like.
- If any user-visible requirement, error message, empty state, or navigation outcome is genuinely ambiguous, add it to "questions" (with a recommended default) so the owner agrees before implementation starts.
- On replans when PRIOR-VERIFICATION is provided, return the complete updated "verification_plan" incorporating the owner's answers and any ticket changes.
