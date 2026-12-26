# Use Agenta from a desktop agent

Agenta exposes one tool named `agenta` over Streamable HTTP. All clients use
the same local service. Start with the [configuration examples](../README.md#configure-mcp).

## Start and stop

For a Homebrew installation, first stop any on-demand daemon with
`agenta stop`, then use [Homebrew services](https://docs.brew.sh/Manpage#services-subcommand)
under the same user account as your clients.

```sh
brew services start tenfyzhong/tap/agenta
brew services info tenfyzhong/tap/agenta
```

Use `brew services restart tenfyzhong/tap/agenta` after changing the port or
switching the installed build. Use `brew services stop tenfyzhong/tap/agenta`
to stop the managed service. A local CLI call can start Agenta on demand
again. For an unmanaged service, use `agenta start` and `agenta stop`, or
run `agenta serve` in the foreground. HTTP clients need a running service.

The default URL is `http://127.0.0.1:2200/mcp`. Keep the numeric loopback
address. Agenta validates the host and any supplied origin. Set `mcp_port`
to an integer from 1 through 65535 in [config.toml](usage.md#data-and-configuration).
The service environment variable `AGENTA_MCP_PORT` overrides that setting.
An environment value of `0` selects a temporary port for tests. Homebrew
services may have a different environment from your shell. Use the same
data and config directories in both. Restart the service first, then rerun
setup to apply its active endpoint to clients.

## One-command setup

Run these commands in the workspace you want the clients to use.

| Command | Action |
| --- | --- |
| `agenta mcp setup --dry-run` | Check the selected paths without starting a service, issuing tokens or writing files. |
| `agenta mcp setup` | Detect clients from installed commands, user config files and desktop app data. |
| `agenta mcp setup codex agy` | Configure only the named clients. |
| `agenta mcp setup all` | Configure all six, even if their config files do not exist yet. |

Setup replaces the `agenta` server entry in each selected user's settings.
Other servers and unrelated settings are preserved. Setup checks the files
before issuing credentials, refuses symlinks and malformed documents, and
replaces each changed file atomically with owner-only permissions. Close
clients that rewrite their own settings before running setup. If a write
fails, resolve the reported conflict and rerun setup. Reload MCP settings
or restart the clients when done.

| Client | Default user settings |
| --- | --- |
| `codex` (App and CLI) | `~/.codex/config.toml` |
| `claude` or `claude-code` | `~/.claude.json` |
| `agy` or `antigravity` (App and CLI) | `~/.gemini/config/mcp_config.json` |
| `opencode` (v2) | `~/.config/opencode/opencode.jsonc` when present, otherwise `opencode.json` |
| `pi` | `~/.pi/agent/mcp.json` |
| `omp` | `~/.omp/agent/mcp.json` |

User settings apply across projects. Running setup in a new directory
repoints the selected entries to that workspace. Run the preview to check
paths when using custom client directories. Keep the files private and
out of source control, including dotfile repositories. If your settings
are versioned, use an environment-based manual entry instead.

## Credentials

Setup issues separate credentials and reuses valid ones for the same
workspace and named session. It prints the workspace, endpoint and client
paths without printing the tokens. The service stores only token digests.
Anyone holding a token can act as a parent in that workspace.

To revoke all desktop tokens for a workspace, run `agenta mcp revoke` from
that directory. This also blocks further requests on existing connections.
Changing the target workspace in a client does not revoke earlier tokens.
To remove the integration, revoke access and remove the `agenta` entry
from the selected settings files. Rerun setup to grant access again.

## Manual setup

Run `agenta mcp config` to issue a new credential and print its `url` and
`token`. Use the returned URL and send the token as a Bearer credential.

### Codex App

Set `AGENTA_MCP_TOKEN` in the environment that launches Codex. A desktop
app can have a different environment from your terminal. Add this entry to
[Codex configuration](https://learn.chatgpt.com/docs/extend/mcp?surface=cli#configure-with-configtoml).

```toml
[mcp_servers.agenta]
url = "http://127.0.0.1:2200/mcp"
bearer_token_env_var = "AGENTA_MCP_TOKEN"
```

### Antigravity App

Merge this entry into your private [Antigravity settings](https://antigravity.google/docs/mcp/).
Replace `YOUR_WORKSPACE_TOKEN` and restart the server from the MCP Servers
panel. See [managed Antigravity workers](native.md#antigravity-cli).

```json
{
  "mcpServers": {
    "agenta": {
      "serverUrl": "http://127.0.0.1:2200/mcp",
      "headers": {
        "Authorization": "Bearer YOUR_WORKSPACE_TOKEN"
      }
    }
  }
}
```

## Workspace and conversation

- Run provisioning and the service with the same [Agenta directories](usage.md#data-and-configuration). Check the resolved paths with `agenta paths`.
- The token is bound to the canonical working directory at provisioning time. Set `AGENTA_WORKSPACE` when provisioning from another directory. Changing projects in the app does not change the token's scope.
- A new desktop team starts its first worker in a dedicated Rex session. You can close the terminal where you issued the token.
- A host thread ID takes precedence. For clients without thread IDs, set `AGENTA_SESSION` during provisioning to resume a named conversation across connections. Otherwise each MCP session starts a separate team. Idle sessions expire after one hour.
- If a client reuses one connection for multiple conversations without supplying thread IDs, give each conversation its own client entry and a distinct session name.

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
