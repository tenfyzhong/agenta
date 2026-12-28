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

### Shell completions

Homebrew installs completions for Bash, Zsh and Fish. With
[Homebrew shell completion](https://docs.brew.sh/Shell-Completion) enabled,
open a new shell and press Tab after `agenta call plan.` or
`agenta setup `. Completion works while the service is stopped.

To load completions manually for the current session, run the command
for your shell.

| Shell | Command |
| --- | --- |
| Bash | `source <(agenta completion bash)` |
| Zsh (after `compinit`) | `source <(agenta completion zsh)` |
| Fish | `agenta completion fish \| source` |

## Configure clients

Run setup once from any directory. It saves the global Agenta MCP entry and
its bearer token in each selected client's user settings, and installs root
wake-up extensions for Pi, OMP and OpenCode. Preview the paths
with `agenta setup --dry-run` and keep those files out of version control.
Selecting Antigravity also installs [managed worker hooks](docs/native.md).
Use `agenta setup --remove-agy-hooks` to remove that hook group.

If you previously configured Agenta in the project, remove the old `agenta`
entry from files such as `.codex/config.toml` or `.agents/mcp_config.json`.
Project settings can override the new connection.

```sh
agenta setup
```

Agenta detects Codex, Claude Code, Antigravity, OpenCode, Pi and OMP.
Codex and Antigravity desktop apps share their CLI settings. The same
configuration works across projects. Agenta selects the workspace when the
client calls the tool.

To configure only selected clients, specify their names.

```sh
agenta setup codex claude agy
```

The default MCP URL is `http://127.0.0.1:2200/mcp`. To change the port,
set `mcp_port` in `~/.config/agenta/config.toml` (or
`$XDG_CONFIG_HOME/agenta/config.toml` if set). This example uses port 3200.

```toml
mcp_port = 3200
```

Then restart the service and rerun setup to update the clients.

```sh
brew services restart tenfyzhong/tap/agenta
agenta setup
```

See the [MCP guide](docs/mcp.md) for upgrades, credentials and workspace
selection.

## Quick start

Open Rex and reload the MCP servers in your app. Check that the `agenta`
tool is available. For Antigravity setup, see the [MCP guide](docs/mcp.md#one-command-setup).

Try a read-only task in chat. Replace Codex with any configured CLI (`codex`,
`claude`, `agy`, `opencode`, `pi`, or `omp`), role or worker; you do not need
to mention Agenta in the prompt.

> Ask Codex how this project loads its configuration. Pass the current
> project's absolute path as `workspace` and title the task
> "Trace Configuration Loading". Report the relevant files and tests
> without changing anything.

Look for `Agenta <team title>` in Rex. The first tab, **Agenta Dashboard**,
shows team progress. The following tabs and panes show workers labeled by
their tasks. Select a task in the dashboard and press Enter to visit its worker,
or press `g` to see what it is waiting for. Run `agenta dashboard` to find an
active team. In the team picker, press `h` to show or hide past teams,
`/` to search and `l`, `o` or Enter to open the selected team. Use `j` and
`k` to move, `gg` to jump to the top and `G` to jump to the bottom.
Press `P` to browse implementation plans and `R` to browse published
results. Press Enter to preview a document or `p` for a read-only editor.
See the [dashboard guide](docs/dashboard.md) for shortcuts and JSON output.

After a task reaches `done`, an idle worker exits automatically. Rex closes
its pane and removes an empty worker tab. The dashboard keeps the results.
For a follow-up, ask your main agent to reuse the queue.

> Reuse the Codex queue to check which configuration errors lack test coverage.

For code changes, start on a clean working branch and review the plan first.
Use [Markdown task files](docs/plans.md) for long plans. A parent can
`collect` by batch, inspect full reports and `ack` each processed result
after the workers exit.

> Use Agenta to draft a plan for the missing tests. Wait for my approval,
> then ask Codex to implement the plan in a separate Git worktree.

Agenta verifies the worker's signed-off commit, rebases it onto the local
working branch and fast-forwards that branch. If the rebase conflicts,
the root agent resolves it in a separate worktree before Agenta
continues. See [automatic integration](docs/usage.md#automatic-integration).

## Reuse a worker configuration

Add a named worker and a role to `~/.config/agenta/config.toml`. Leave
`model` unset to keep your CLI's default model.

```toml
[workers.codex-dev]
agent = "codex"
effort = "high"

[roles.backend]
workers = ["codex-dev"]
description = "API and storage changes"
```

> Use Agenta to list this project's roles and ask the backend role to
> review the login API. Title the task "Review Login API".

The [example team](examples/team) includes six roles with Markdown
instructions. See [Roles and workers](docs/workers.md) for model selection,
project overrides and queue reuse.

[Usage guide](docs/usage.md) · [Contributing](CONTRIBUTING.md)
