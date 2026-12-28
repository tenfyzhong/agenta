# Use Agenta from a desktop agent

Agenta exposes one tool named `agenta` over Streamable HTTP. All clients use
the same local service. Start with the [configuration examples](../README.md#configure-clients).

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
| `agenta setup --dry-run` | Check the selected paths without starting a service, issuing tokens or writing files. |
| `agenta setup` | Detect clients from installed commands, user config files and desktop app data. |
| `agenta setup codex agy` | Configure only the named clients. |
| `agenta setup all` | Configure all six, even if their config files do not exist yet. |

Setup replaces the `agenta` server entry in each selected client's settings and
installs root wake-up extensions for Pi (`extensions/agenta`), OMP
(`extensions/agenta`) and OpenCode (`plugins/agenta` registered in `cli.json`).
Antigravity setup adds scoped [worker hooks](native.md) for managed CLI sessions.
Other servers, plugins, hooks and unrelated settings are preserved. Setup checks the files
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

`agenta setup` does not edit Antigravity hook files. The [dashboard](dashboard.md#native-conversations)
can find the parent conversation from a saved delegation result. No setup
change is needed for clients that already use the local MCP endpoint.

`agenta setup agy` configures the MCP endpoint and includes
`X-Agenta-Host` to identify Antigravity. It also installs `agenta-worker`
in `~/.gemini/config/hooks.json`. Preview paths with `agenta setup --dry-run agy`
or remove just that group with `agenta setup --remove-agy-hooks`.

## Automatic resume after delegation

Delegated worker tasks often outlive a single `receive` poll. Agenta supports
automatic handoff to supported main agents. Use `receive` on wake, `collect`
with the batch ID to inspect durable reports and `ack` for each processed ref.

- **Codex (App and CLI)** and **OpenCode (server)**: When queued root events
  arrive (`task.result`, `task.review`, `task.rebase_conflict`,
  `task.integration_blocked`, `task.blocked`, `task.failed`, `decision.request`,
  or messages), the bus coalesces them and wakes the recorded root thread via
  `codex queue --thread <id> --resume` or `opencode api session.prompt`.
- **Pi**, **OMP**, and **OpenCode (standalone)**: The root extension installed
  by `agenta setup` watches delegated teams with `agenta wait --stream` and
  submits the wake prompt once the session is idle and the editor is empty.
- **Antigravity**, **Claude Code**, and fallback hosts: `delegate` returns
  `team`, `cursor`, `watch_command` (`agenta wait --team <id> --after <seq>`),
  and host-specific `next` instructions so the main agent can attach a
  background `agenta wait` (or `--stream` in Monitor) and resume on exit.
  Active `agenta wait` watchers automatically suppress duplicate server pushes.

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
when provided for routing. For clients without routing IDs, set `AGENTA_SESSION`
when running setup to resume a named conversation across connections.
Otherwise Agenta uses the MCP session ID, and idle MCP sessions expire after
one hour.

Host titles and native conversation IDs found later in local storage only
update the dashboard and status views. They cannot reassign a team or
change its Rex session name.

On the first delegation, the root agent should set `params.team_title` to a
short public summary of the team's goal. Use the language of the conversation
and a single line of up to 120 characters. The first supplied team title is
saved across restarts. Later assignments and child delegations cannot replace
it. This label identifies the team in the [dashboard](dashboard.md) and names
a new team's Rex session without changing worker worktree paths.

A new desktop team gets one Rex session named `Agenta <team title>`. When
`params.team_title` is omitted, Agenta falls back to the first task's public
title, then the conversation title (`params.session_title` or host metadata),
and finally the project directory name. Keep `params.session_title` in the
original language on one line of up to 120 characters. Agenta chooses the
session label at creation and preserves later manual renames.
Subsequent workers get panes or tabs within the same Rex session, even
after a worker exits. Each new worker tab uses the assigned task's title as
its Rex tab label, and reusing an online worker updates both its pane and tab
labels to the new task title. An existing Rex session used by the parent keeps
its label.

### Worker panes

Each tab holds up to four tiled panes, including the parent pane if it
shares the tab. The second pane opens to the right. The third opens below
the left pane, leaving the right column full height. The fourth opens below
the right pane to complete a 2×2 grid. The fifth starts a new tab without
taking focus.

An idle worker [exits automatically](usage.md#operations-and-boundaries)
after its task reaches `done`. Use `hold` to keep a worker available for
manual follow-up. Once it exits, delegate to its original `queue` to start
a new session.

The first worker launch also opens a read-only [dashboard](dashboard.md) in
the first tab by default, ahead of the worker tabs. The dashboard uses the
local service socket.
No dashboard method is exposed to MCP clients.

## Call the tool

To discover [roles and named workers](workers.md), call `roles.list` and
`workers.list` on the same `agenta` tool with the workspace selected. Each
method accepts an optional `params.after` cursor. Use `params.role` or
`params.worker` in place of `params.agent` to select a template. A new
queue can override its model and reasoning effort with `params.model`
and `params.effort`.

The MCP server advertises delegation instructions and the supported CLI agents
(`codex`, `claude`, `agy`, `opencode`, `pi`, `omp`) plus configured roles and
workers, so you can ask your main session to delegate to another agent directly
(for example, "Use agy to implement this plan") without naming Agenta. A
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
