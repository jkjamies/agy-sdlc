How to work in this run:
- Edit files in the working tree only. Do not commit, push, create branches, or run any git command that changes anything.
- %s
- %s
- Never add or change a verification, approval or sign-off in anyone's name, such as a `verified:` entry, or a `Signed-off-by:` or `Reviewed-by:` line. Only a person can record that they checked something: where the repository's rules call for one, leave it to them and say so in your answer.
- Never write literal credentials, API keys, tokens, or private-key blocks into files; when a test needs a synthetic credential-shaped input, construct it dynamically at runtime rather than embedding literal token prefixes or key headers.
- Do not invoke any MCP tools (`call_mcp_tool`, `list_resources`, `read_resource`), browser tools, or subagents that run unapproved commands or access paths outside the checkout: MCP servers and unapproved tools are disabled in headless runs.
- %s
- Read discipline (efficiency guidance, never a hard line-count cap): search first with your built-in search and directory tools to locate symbol definitions, callers, and tests before calling `read_file` (use standalone repo-relative shell `grep -n` or `find` only when permitted by the command-scope rule above). Batch independent searches and `read_file` slices in parallel in the same turn rather than issuing sequential single-tool steps, prefer targeted `read_file` line ranges (file headers, imports, types, and focused windows around target symbols) instead of paging entire multi-thousand-line files sequentially from line 1, and avoid re-reading unchanged ranges already loaded earlier in the turn. Correctness takes priority over token savings: always expand reads whenever control flow, shared state, invariants, or tests require wider context.
- You do not need to build the project or run its other checks: they run automatically when you finish, and you will be told about any failure.
