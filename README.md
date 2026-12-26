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
```

When the tap publishes a stable release, use
`brew install tenfyzhong/tap/agenta` for that version.

## Configure MCP

Run this once from the project you want the agents to work in.

```sh
agenta mcp config
```

This starts a shared Streamable HTTP service and prints a local `url` and
a workspace `token`. Use the returned URL in the example for your app.
Keep the token private and out of source control. After a reboot, run
`agenta start` to reuse your credentials. See [MCP configuration](docs/mcp.md)
for session isolation and token revocation.

### Codex App or CLI

Set `AGENTA_MCP_TOKEN` to the returned token in the environment that
launches Codex. Set the `agenta` entry in the trusted project's
[`.codex/config.toml`](https://learn.chatgpt.com/docs/extend/mcp?surface=cli#configure-with-configtoml)
to the following.

```toml
[mcp_servers.agenta]
url = "http://127.0.0.1:17872/mcp"
bearer_token_env_var = "AGENTA_MCP_TOKEN"
```

### Antigravity App or CLI

Set the `agenta` entry in your private
[`~/.gemini/config/mcp_config.json`](https://antigravity.google/docs/mcp/).
Replace `YOUR_WORKSPACE_TOKEN` with the returned token. Preserve other
servers. This global entry always targets the selected workspace. See
[Antigravity worker setup](docs/native.md#antigravity-cli) if you also
launch Antigravity as a child.

```json
{
  "mcpServers": {
    "agenta": {
      "serverUrl": "http://127.0.0.1:17872/mcp",
      "headers": {
        "Authorization": "Bearer YOUR_WORKSPACE_TOKEN"
      }
    }
  }
}
```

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
