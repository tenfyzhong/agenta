# Agenta

Agenta lets your MCP client delegate work to CLI agents in Rex.
You can watch each session, answer prompts and take over in the terminal.

## Install with Homebrew

On macOS or Linux, install [Homebrew](https://brew.sh/), Git and Rex.
Set up at least one worker CLI and sign in to it. Agenta supports Codex,
Claude Code, Antigravity CLI, Pi, OMP and OpenCode.

Install the latest build from `main` and start the service as your own user.

```sh
brew tap tenfyzhong/tap
brew install --HEAD tenfyzhong/tap/agenta
brew services start tenfyzhong/tap/agenta
```

If you previously started Agenta on demand, run `agenta stop` once before
starting the Homebrew service. Homebrew starts Agenta again at login.
Use `brew services stop tenfyzhong/tap/agenta` to stop it.

## Configure MCP

Run setup **from the project you want to delegate**. It saves bearer tokens
in your clients' user settings. Preview the paths with `agenta mcp setup --dry-run`
and keep those files out of version control.

If you previously configured Agenta in the project, remove the old `agenta`
entry from files such as `.codex/config.toml` or `.agents/mcp_config.json`.
Project settings can override the new connection.

```sh
agenta mcp setup
```

Agenta detects Codex, Claude Code, Antigravity, OpenCode, Pi and OMP.
It updates the `agenta` entry in each detected client's user settings.
Codex and Antigravity desktop apps share their CLI settings. Each entry
points to this project even when you open another directory in the app.
Run setup again from a different project to switch.

To configure only selected clients, specify their names.

```sh
agenta mcp setup codex claude agy
```

The default MCP URL is `http://127.0.0.1:2200/mcp`. To change the port,
set `mcp_port` in `~/.config/agenta/config.json`, preserving any existing
settings. For example, to use port 3200, set the following value.

```json
{
  "mcp_port": 3200
}
```

Then restart the service and update the clients from the same project.

```sh
brew services restart tenfyzhong/tap/agenta
agenta mcp setup
```

See [MCP configuration](docs/mcp.md)
for manual setup, credential revocation and workspace isolation.

## Quick start

Open Rex and reload the MCP servers in your app. Check that the `agenta`
tool is available.

Try a read-only task in chat. Replace Codex with the CLI you configured.

> Use Agenta to ask Codex how this project loads its configuration.
> Report the relevant files and tests without changing anything.

Continue in the same session.

> Ask the same Codex worker which configuration errors lack test coverage.

For code changes, review the plan first.

> Use Agenta to draft a plan for the missing tests. Wait for my approval,
> then ask Codex to implement the plan in a separate Git worktree.

[Usage guide](docs/usage.md) · [Contributing](CONTRIBUTING.md)
