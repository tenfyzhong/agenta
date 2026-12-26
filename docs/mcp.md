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

Run setup from any directory. Each configured entry works across workspaces.

| Command | Action |
| --- | --- |
| `agenta mcp setup --dry-run` | Check the selected paths without starting a service, issuing tokens or writing files. |
| `agenta mcp setup` | Detect clients from installed commands, user config files and desktop app data. |
| `agenta mcp setup codex agy` | Configure only the named clients. |
| `agenta mcp setup all` | Configure all six, even if their config files do not exist yet. |

Setup replaces the `agenta` server entry in each selected client's settings.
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

Run the preview to check paths when using custom client directories. To
upgrade an existing workspace-bound setup, restart the service with the new
build, rerun setup and reload MCP settings in the clients.

## Credentials

Each configured client gets a global bearer token. Setup reuses a valid
global token for the same session setting and prints the endpoint and client
paths. The tokens stay in the client settings. The service stores only their
digests. Existing workspace-bound tokens keep their original scope.

Keep settings files private and out of source control, including dotfile
repositories. A global token can act as a parent in any workspace the
service account can access. Remove the `agenta` entry and reload the client
to disconnect it. Any copies of its token remain valid.

## Workspace and conversation

Run setup and the service with the same [Agenta directories](usage.md#data-and-configuration).
Check the resolved paths with `agenta paths`. The `AGENTA_WORKSPACE`
override applies to CLI calls. Setup ignores it.

For each desktop call except `help`, pass your project's absolute directory
as the top-level `workspace` field. When omitted, Agenta uses `cwd` from
the client's call metadata, including `x-codex-turn-metadata.cwd`. When
Agenta has neither path, it asks for one. Managed workers use their assigned
identity and directory.

Each team is scoped to the resolved workspace and the host thread ID. For
clients without thread IDs, set `AGENTA_SESSION` when running setup to
resume a named conversation across connections. Otherwise Agenta uses the
MCP session ID, and idle MCP sessions expire after one hour. A new desktop
team starts its first worker in a dedicated Rex session.

## Call the tool

Ask the agent to use Agenta to delegate a task to a configured CLI agent. A
`delegate` call defaults to read-only. For implementation, first call
`{"method":"help","params":{"topic":"plan"}}` on the same tool.
Use `mode: "write"` with an approved `plan_ref` after
[reviewing the shared plan](plans.md). A missing plan returns
`plan_required` with instructions before any worker starts.

```json
{
  "workspace": "/absolute/path/to/project",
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
