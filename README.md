# Agenta

Agenta lets your MCP client delegate work to CLI agents in Rex.
You can watch each session, answer prompts and take over in the terminal.

## Install with Homebrew

On macOS or Linux, install [Homebrew](https://brew.sh/), Git and Rex.
Set up at least one worker CLI and sign in to it. Agenta supports Codex,
Claude Code, Antigravity CLI, Pi, OMP and OpenCode.

Once the [initial formula](https://github.com/tenfyzhong/homebrew-tap/pull/185)
is in the tap, install the latest build from `main` with Homebrew.

```sh
brew tap tenfyzhong/tap
brew install --HEAD tenfyzhong/tap/agenta
agenta version
command -v agenta
```

When the tap publishes a stable release, use
`brew install tenfyzhong/tap/agenta` for that version.

## Configure MCP

Register `agenta mcp` as a local stdio server in the app you delegate from.
In the example for your app, replace `/opt/homebrew/bin/agenta` with the
output of `command -v agenta` and set `AGENTA_WORKSPACE` to the absolute
path of your project. For global settings, see [MCP configuration](docs/mcp.md).

### Codex App or CLI

Add this entry to [Codex's configuration](https://learn.chatgpt.com/docs/extend/mcp?surface=cli#configure-with-configtoml)
in the trusted project's `.codex/config.toml`.

```toml
[mcp_servers.agenta]
command = "/opt/homebrew/bin/agenta"
args = ["mcp"]
env = { AGENTA_WORKSPACE = "/absolute/path/to/project" }
```

### Antigravity App or CLI

Add the `agenta` entry to `mcpServers` in the trusted project's
[`.agents/mcp_config.json`](https://antigravity.google/docs/mcp/).
Keep any other servers already in the file.

```json
{
  "mcpServers": {
    "agenta": {
      "command": "/opt/homebrew/bin/agenta",
      "args": ["mcp"],
      "env": {
        "AGENTA_WORKSPACE": "/absolute/path/to/project"
      }
    }
  }
}
```

## Quick start

Open Rex and reload the MCP servers in your app. Check that the `agenta`
tool is available. The first request starts the local service automatically.

Try a read-only task in chat. Replace Codex with the CLI you configured.

> Use Agenta to ask Codex how this project loads its configuration.
> Report the relevant files and tests without changing anything.

Continue in the same session.

> Ask the same Codex worker which configuration errors lack test coverage.

For code changes, review the plan first.

> Use Agenta to draft a plan for the missing tests. Wait for my approval,
> then ask Codex to implement the plan in a separate Git worktree.

[Usage guide](docs/usage.md) · [Contributing](CONTRIBUTING.md)
