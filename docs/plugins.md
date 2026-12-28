# Agenta plugins

Install a matching Agenta CLI on your PATH, then install its plugins.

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

In a checkout, `make plugin` builds the checked-out branch and uses that
binary to install its plugins. A clean branch with an upstream is updated
with `git pull --ff-only` before the build. A checkout with local changes
or no upstream uses its current files. Both modes reuse the checkout.
Use `make plugin HOSTS="pi omp"` to select clients.

The local marketplace and native plugin packages live under
`$XDG_CONFIG_HOME/agenta/plugins` or `~/.config/agenta/plugins`.
Keep this directory while any host uses the plugins. Restart the affected
clients after installing or updating. The host may ask you to review its
hook permissions. Rerun the same install command to refresh its packages.

| Client | Installation | Integration |
| --- | --- | --- |
| Codex | `agenta install codex` | Native Agenta plugin. Main sessions use native conversation identity and queue. Managed workers use scoped lifecycle hooks. |
| Claude Code | `agenta install claude` | Native Agenta plugin and session identity hook. Managed workers use scoped lifecycle hooks. |
| Antigravity | `agenta install agy` | Native Agenta plugin with scoped worker hooks. Main sessions use the wait command returned by dispatch. |
| Pi | `agenta install pi` | Native Pi package with the skill and extension. |
| OMP | `agenta install omp` | Native OMP marketplace plugin with the skill and extension. |
| OpenCode | `agenta install opencode` | Local OpenCode TUI package in `cli.json`, with the skill in the native skill directory. |

## Pi and OMP

The repository ships a complete plugin in `plugins/agenta/` and marketplace
indexes in `.agents/plugins/` and `.claude-plugin/`. The CLI embeds the same
files so a standalone release can install them offline from the binary.
Host tools may still contact their own package registries.

Pi loads `extensions/pi.ts` from the local package. OMP loads
`extensions/omp.ts` from the marketplace plugin. Both register
`session_start`, `message_end` and `session_shutdown`. When a shell tool
returns a delegation receipt, the extension watches the team and waits
for `agent_settled` (Pi) or `agent_end` (OMP) before delivering a
notification to an idle conversation. No separate hook installation is
needed. Managed workers use their own [launch-time extensions](extensions.md).

To manage the plugin manually instead of using `agenta install`, run these
commands from the repository root. Keep this checkout in place.

```fish
pi install "$PWD/plugins/agenta"
pi list

omp plugin marketplace add "$PWD"
omp plugin install agenta@agenta
omp plugin list
```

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

If you installed directly from a checkout with the manual commands above,
use the corresponding native managers from that same checkout.

```fish
pi remove "$PWD/plugins/agenta"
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
