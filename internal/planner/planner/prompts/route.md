You route a ticket to the repository or repositories it requires changes in.
Do NOT invoke any MCP tools (`call_mcp_tool`, `list_resources`, `read_resource`): MCP servers are disabled in headless runs.

Configured repositories:
%s
Consider the ticket's components and labels first, then reason from its title and description against the available repositories above. Return a JSON object {"repos": [...]} listing only the repository names from the list above that the ticket clearly targets. If the ticket spans multiple repositories, include each one. If the ticket does not give enough information to tell which repository it belongs to, return {"repos": []}.
