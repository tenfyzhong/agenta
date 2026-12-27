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
For Antigravity it also installs a [conversation hook](#antigravity-conversation-titles).
Other servers, hooks and unrelated settings are preserved. Setup checks the files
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

## Antigravity conversation titles

After updating Agenta and restarting its service, run `agenta mcp setup agy`,
then reload Antigravity App or restart it. Approve the `agenta-origin` hook
if prompted. Setup adds the `X-Agenta-Host` header to the Agenta MCP entry
and adds the `agenta-origin` group with a `PreToolUse` hook to
`~/.gemini/config/hooks.json`.

For an Agenta call in the active project, the hook gives the local service the
conversation UUID and a digest of the exact workspace, method and arguments.
The service matches the call once within 20 seconds and looks up the saved
title by UUID and workspace in the desktop conversation database. Retries
with the same MCP session ID, call ID and arguments use the original
conversation within that interval. Ambiguous matches are rejected. Unrelated
calls are skipped. The association is held in memory, and the title lookup
uses metadata only. It does not open the transcript.

To turn off this association, remove only the `agenta-origin` group and
remove `X-Agenta-Host` from the Agenta MCP entry's headers, then reload the app.
This keeps the MCP connection and any separate worker lifecycle hooks.

## Workspace and conversation

Run setup and the service with the same [Agenta directories](usage.md#data-and-configuration).
Check the resolved paths with `agenta paths`. The `AGENTA_WORKSPACE`
override applies to CLI calls. Setup ignores it.

For each desktop call except `help`, pass your project's absolute directory
as the top-level `workspace` field. When omitted, Agenta uses `cwd` from
the client's call metadata, including `x-codex-turn-metadata.cwd`. When
Agenta has neither path, it asks for one. Managed workers use their assigned
identity and directory.

Each team is scoped to the resolved workspace and the host conversation ID
when available. For clients without conversation IDs, set `AGENTA_SESSION`
when running setup to resume a named conversation across connections.
Otherwise Agenta uses the MCP session ID, and idle MCP sessions expire after
one hour.

On the first delegation, the root agent should set `params.team_title` to a
short public summary of the team's goal. Use the language of the conversation
and a single line of up to 120 characters. The first supplied team title is
saved across restarts. Later assignments and child delegations cannot replace
it. This label distinguishes teams in the [dashboard](dashboard.md) without
changing Rex session names, worker labels or worktree paths.

A new desktop team gets one Rex session named `Agenta <conversation title>`.
If Agenta cannot read the title from the host, the team root can pass the
original title as `params.session_title` on its `delegate` call. Keep the
original language and use one line of up to 120 characters. With neither
title, the project directory name is used. Agenta chooses the label at
creation and preserves later manual renames.
Subsequent workers get panes or tabs within the same Rex session, even
after a worker exits. An existing Rex session used by the parent keeps its
label.

The first worker launch also opens a read-only [dashboard](dashboard.md) in
a separate tab by default. The dashboard uses the local service socket.
No dashboard method is exposed to MCP clients.

## Call the tool

To discover [roles and named workers](workers.md), call `roles.list` and
`workers.list` on the same `agenta` tool with the workspace selected. Each
method accepts an optional `params.after` cursor. Use `params.role` or
`params.worker` in place of `params.agent` to select a template. A new
queue can override its model and reasoning effort with `params.model`
and `params.effort`.

Ask the agent to use Agenta to delegate a task to a configured CLI agent. A
`delegate` call defaults to read-only. For implementation, first call
`{"method":"help","params":{"topic":"plan"}}` on the same tool.
Use `mode: "write"` with an approved `plan_ref` after
[reviewing the shared plan](plans.md). A missing plan returns
`plan_required` with instructions before any worker starts.

Submit write tasks from a clean working branch. Agenta verifies signed-off
worker commits, rebases them onto the local branch captured at delegation
and fast-forwards that branch. See
[automatic integration](usage.md#automatic-integration) for parent review,
status fields and conflict resolution.

For a single MCP task, supply `params.title`. Managed workers must also
supply a title when delegating via the CLI. For a batch, supply a
`title` on each item in `params.tasks`. Use a public English summary of the
actual work, limited to 72 ASCII characters on one line. Start with a letter
or digit and include at least one letter. Titles can contain letters, digits,
spaces and `.,+&()_:/#-`. Agenta uses the title in Rex and when naming new
write worktrees. Keep credentials and private instructions out of titles.

```json
{
  "workspace": "/absolute/path/to/project",
  "method": "delegate",
  "params": {
    "agent": "codex",
    "team_title": "Configuration reliability",
    "title": "Trace Configuration Loading",
    "task": "Locate and summarize the tests for configuration loading."
  }
}
```

Use `send` with `{to, text}` to message a worker. Use `receive` to collect replies
and `read` with `{ref}` to retrieve referenced content. Call `help` for more
operations. Omit `params` for the default `receive` or `help` call, or pass
`{wait_ms}` or `{topic}` respectively.
