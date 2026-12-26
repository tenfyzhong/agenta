# Use Agenta from a desktop agent

Agenta exposes one tool named `agenta` over stdio. Start with the
[project configuration examples](../README.md#configure-mcp). These settings
apply to a trusted workspace. To enable the server across projects, use
the corresponding global file and omit `AGENTA_WORKSPACE` if your host starts
the server in each project's directory.

## Codex App

Use the [Codex configuration example](../README.md#codex-app-or-cli)
in `~/.codex/config.toml` for a global server. Reload the MCP server or
restart Codex after editing the file.

## Antigravity App

Merge the [Antigravity configuration example](../README.md#antigravity-app-or-cli)
into `~/.gemini/config/mcp_config.json` for a global server. Restart the
server from the MCP Servers panel.

## Workspace and conversation

- When using custom [Agenta directories](usage.md#data-and-configuration), pass the same absolute `XDG_DATA_HOME`, `XDG_CONFIG_HOME` or `AGENTA_HOME` values to desktop hosts and CLI processes. Check the resolved paths with `agenta paths`.
- Set `AGENTA_WORKSPACE` when the desktop host might start MCP outside the intended project directory. When it is unset, Agenta uses the MCP process's working directory.
- Agenta scopes operations to the host thread when MCP supplies a thread ID. Otherwise, it uses `AGENTA_SESSION` if configured. If neither is available, it creates a fresh root for each stdio server process.
- A host without thread IDs can reuse one MCP process across several conversations. To isolate those conversations, configure a separate MCP server entry for each conversation and give each entry a distinct `AGENTA_SESSION` value. Reuse a value only for conversations meant to share an Agenta session.

## Call the tool

Ask the agent to use Agenta to delegate a task to a configured CLI agent. A
`delegate` call defaults to read-only. For implementation, first call
`{"method":"help","params":{"topic":"plan"}}` on the same tool.
Use `mode: "write"` with an approved `plan_ref` after
[reviewing the shared plan](plans.md). A missing plan returns
`plan_required` with instructions before any worker starts.

```json
{
  "method": "delegate",
  "params": {
    "agent": "codex",
    "task": "Locate and summarize the tests for configuration loading."
  }
}
```

Use `send` with `{to, text}` to message a worker. Use `receive` to collect replies
and `read` with `{ref}` to retrieve referenced content. Call `help` for more
operations. Omit `params` for the default `receive` or `help` call, or pass
`{wait_ms}` or `{topic}` respectively.
