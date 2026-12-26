# Use Agenta from a desktop agent

Run `agenta mcp` as a local stdio MCP server. Use the absolute path to the installed
binary in desktop configuration. It exposes one tool named `agenta`.

## Codex App

Add an entry to `~/.codex/config.toml`, or use `.codex/config.toml` in a trusted
project. Codex App and Codex CLI share this configuration. Reload the MCP server
or restart the app after editing it. [Codex MCP configuration](https://learn.chatgpt.com/docs/extend/mcp?surface=cli#configure-with-configtoml)

```toml
[mcp_servers.agenta]
command = "/absolute/path/to/agenta"
args = ["mcp"]
env = { AGENTA_WORKSPACE = "/absolute/path/to/project" }
```

## Antigravity App

Open **Settings → Customizations → Installed MCP Servers** and open the MCP
config file. Add the `agenta` entry under `mcpServers` in
`~/.gemini/config/mcp_config.json`, or use `.agents/mcp_config.json` for a trusted
workspace. Restart the server from the MCP Servers panel.
[Antigravity MCP configuration](https://antigravity.google/docs/mcp/)

```json
{
  "mcpServers": {
    "agenta": {
      "command": "/absolute/path/to/agenta",
      "args": ["mcp"],
      "env": {
        "AGENTA_WORKSPACE": "/absolute/path/to/project"
      }
    }
  }
}
```

## Workspace and conversation

- When using custom [Agenta directories](../README.md#data-and-configuration), pass the same absolute `XDG_DATA_HOME`, `XDG_CONFIG_HOME` or `AGENTA_HOME` values to desktop hosts and CLI processes. Check the resolved paths with `agenta paths`.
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
