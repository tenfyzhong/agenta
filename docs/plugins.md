# Agenta plugins

Install a matching Agenta CLI on your PATH, then install its plugins.

```fish
agenta setup
agenta setup pi omp
agenta setup --dry-run all
```

With no client names, setup detects supported executables on PATH. Use
`all` or explicit client names to select integrations. The preview shows
the paths setup would use. Setup does not start the Agenta daemon.

In a checkout, `make plugin` builds the checked-out branch and uses that
binary to install its plugins. A clean branch with an upstream is updated
with `git pull --ff-only` before the build. A checkout with local changes
or no upstream uses its current files. Both modes reuse the checkout.
Use `make plugin HOSTS="pi omp"` to select clients.

The local marketplace and native plugin packages live under
`$XDG_CONFIG_HOME/agenta/plugins` or `~/.config/agenta/plugins`.
Keep this directory while any host uses the plugins. Restart the affected
clients after installing or updating. The host may ask you to review its
hook permissions. Rerun the same setup command to refresh its packages.

| Client | Installation | Integration |
| --- | --- | --- |
| Codex | `agenta setup codex` | Native Agenta plugin. Main sessions use native conversation identity and queue. Managed workers use scoped lifecycle hooks. |
| Claude Code | `agenta setup claude` | Native Agenta plugin and session identity hook. Managed workers use scoped lifecycle hooks. |
| Antigravity | `agenta setup agy` | Native Agenta plugin with scoped worker hooks. Main sessions use the wait command returned by dispatch. |
| Pi | `agenta setup pi` | Native Pi package with the skill and extension. |
| OMP | `agenta setup omp` | Native OMP marketplace plugin with the skill and extension. |
| OpenCode | `agenta setup opencode` | Local OpenCode TUI package in `cli.json`, with the skill in the native skill directory. |

For Pi and OMP you can also run the native plugin managers directly once
setup has prepared the local package. Adjust the path if you set
`XDG_CONFIG_HOME`.

```fish
pi install ~/.config/agenta/plugins/plugins/agenta
pi list

omp plugin marketplace add ~/.config/agenta/plugins
omp plugin install agenta@agenta
omp plugin list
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
