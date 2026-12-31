# Agenta plugins

Put the Agenta CLI on your PATH. Run `agenta install` to install plugins
from [tenfyzhong/agenta on GitHub](https://github.com/tenfyzhong/agenta).
The native clients fetch the plugins from the main branch.

```fish
agenta install
agenta install pi omp
agenta install --dry-run all
```

With no client names, `agenta install` detects supported executables on PATH.
Use `all` or explicit client names to select integrations. A dry run shows
first-time installation commands and paths without running clients or writing files.

For each client, the installer prints the commands it ran and the paths to the
skill, extension or TUI entry point and hooks. For OpenCode it shows the
`cli.json` path and the `plugins[].package` entry. On repeat installs, the
report reflects updates or reused registrations. Failed clients are reported
separately and cause a nonzero exit. Installation does not start the daemon.

Run `make plugin` to build the installer locally and install plugins from
the branch with the same name on `tenfyzhong/agenta` on GitHub. Push the
branch first. Local edits and unpushed commits are excluded from the plugin.
The command leaves the checkout alone and stops before installing if HEAD
is detached or the remote branch cannot be resolved. Avoid `@`, `#`, `?`
and `%` in branch names because plugin sources use them as delimiters. Use
`make plugin HOSTS="pi omp"` to select clients.

Running the command on another branch switches the selected clients to that
branch. Run `agenta install` to return to `main`. For branches other than
`main`, OMP reads a generated catalog under `~/.config/agenta/omp-marketplace`
(or `$XDG_CONFIG_HOME/agenta/omp-marketplace`) and fetches `plugins/agenta`
directly from the specified Git ref. `agenta uninstall omp` removes this catalog.

Restart affected clients after installing or updating. A client may ask you
to review hook permissions. Rerun `agenta install` to refresh the plugins.
For [managed workers](native.md), Agenta injects `agenta hook codex` or
`agenta hook claude` at launch. The Claude Code plugin separately registers
`SessionStart` to identify the main session.

| Client | Installation | Integration |
| --- | --- | --- |
| Codex | `agenta install codex` | Native Agenta plugin. Main sessions use native conversation identity and queue. Agenta injects lifecycle hooks at worker launch. |
| Claude Code | `agenta install claude` | Native Agenta plugin and session identity hook. Agenta injects lifecycle hooks at worker launch. |
| Antigravity | `agenta install agy` | Native Agenta plugin with scoped worker hooks. Main sessions use the wait command returned by dispatch. |
| Pi | `agenta install pi` | Native Pi package with the skill and extension. |
| OMP | `agenta install omp` | Native OMP marketplace plugin with the skill and extension. |
| OpenCode | `agenta install opencode` | GitHub TUI package in `cli.json`, with the skill in the native skill directory. |

## Native GitHub sources

The installer uses each agent's native GitHub syntax. For a manual install,
choose the commands for your client.

```fish
# Codex
codex plugin marketplace add tenfyzhong/agenta --ref main
codex plugin add agenta@agenta

# Claude Code
claude plugin marketplace add tenfyzhong/agenta@main
claude plugin install agenta@agenta

# Antigravity
agy plugin install https://github.com/tenfyzhong/agenta/tree/main/plugins/agenta

# Pi
pi install git:github.com/tenfyzhong/agenta@main

# OMP
omp plugin marketplace add tenfyzhong/agenta
omp plugin install agenta@agenta --force
```

For OpenCode, `agenta install opencode` registers
`github:tenfyzhong/agenta#main::path:plugins/agenta` in the `plugins` array
in `cli.json` and installs the skill.

## Pi and OMP

Pi loads `extensions/pi.ts` from the repository package. OMP loads
`extensions/omp.ts` from the marketplace plugin. Both register
`session_start`, `message_end` and `session_shutdown`. When a shell tool
returns a delegation receipt, the extension watches the team and waits
for `agent_settled` (Pi) or `agent_end` (OMP) before delivering a
notification to an idle conversation. No separate hook installation is
needed. Managed workers use their own [launch-time extensions](extensions.md).

## Uninstall

```fish
agenta uninstall --dry-run
agenta uninstall pi omp
agenta uninstall
```

A targeted uninstall keeps the shared plugin directory for other clients.
With no arguments, Agenta checks the native clients available on PATH,
removes its OpenCode configuration and cleans up matching bundled files.
`agenta uninstall all` requires all native managers. Other plugins, edited
files, the Agenta executable, settings, plans and results are preserved.
Restart affected sessions to unload extensions already in memory.

To remove the GitHub packages manually in Pi or OMP, use their native commands.

```fish
pi remove git:github.com/tenfyzhong/agenta@main
omp plugin uninstall agenta@agenta --scope user
omp plugin marketplace remove agenta
```

## Remove legacy Agenta server registrations

Finish any active teams and close the clients that use the old service.
If you previously started the Homebrew service, stop it **before**
upgrading the formula.

```fish
brew services stop tenfyzhong/tap/agenta
```

Run the removal commands for the clients you configured.

```fish
codex mcp remove agenta
claude mcp remove --scope user agenta
agy mcp remove agenta
pi mcp remove agenta
# OMP default profile
env PI_CODING_AGENT_DIR="$HOME/.omp/agent" pi mcp remove agenta
```

The Antigravity desktop app can retain its own cached server list. Remove
the `agenta` entry in its MCP Servers screen and restart the app.

For a custom OMP profile, set the same override to that profile’s agent
directory. If Pi is unavailable, open `~/.omp/agent/mcp.json` or the corresponding file for your
profile. Remove only `agenta` from `mcpServers`. For OpenCode, open
`~/.config/opencode/opencode.jsonc` or `opencode.json`, including any
configured override. Remove only `agenta` from `mcp.servers`. If the
file was never created by the old setup, skip that editor command.

```fish
nvim ~/.config/opencode/opencode.jsonc
```

Remove obsolete `mcp_port` from Agenta's `config.toml` and remove
`AGENTA_MCP_PORT` from any shell configuration where you set it. These
settings belonged to the retired endpoint.
