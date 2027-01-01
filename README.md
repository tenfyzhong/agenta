# Agenta

Agenta delegates tasks from your coding agent to native CLI sessions in Rex.
Watch progress, answer prompts and take over in the worker's terminal.

## Install with Homebrew

On macOS or Linux, install [Homebrew](https://brew.sh/), Git and Rex.
Set up at least one worker CLI and sign in to it. Agenta supports Codex,
Claude Code, Antigravity CLI, Pi, OMP and OpenCode.

Install the CLI with Homebrew, then install plugins from
[GitHub](https://github.com/tenfyzhong/agenta) for your agents.

```sh
brew tap tenfyzhong/tap
brew install tenfyzhong/tap/agenta
agenta install
```

Agenta starts its local daemon on demand and stops it after 30 minutes of
inactivity. After a CLI upgrade, the next command that needs the daemon
automatically replaces an older release. Run `agenta status` to check the
running version without restarting it.

### Shell completions

Homebrew installs completions for Bash, Zsh and Fish. With
[Homebrew shell completion](https://docs.brew.sh/Shell-Completion) enabled,
open a new shell and press Tab after `agenta call plan.` or
`agenta install `. Completion works while the daemon is stopped.

To load completions manually for the current session, run the command
for your shell.

| Shell | Command |
| --- | --- |
| Bash | `source <(agenta completion bash)` |
| Zsh (after `compinit`) | `source <(agenta completion zsh)` |
| Fish | `agenta completion fish \| source` |

## Agent plugins

The Agenta plugin gives your agent a short delegation skill and the
lifecycle integration its client needs. `agenta install` detects installed clients.
To select individual clients, name them in the command.

```sh
agenta install codex claude agy
agenta install all
```

The installer shows the native commands or configuration entries it used
and the paths to each client's skill, extensions and hooks.
Run `agenta install --dry-run` to preview a first-time installation.
Use `agenta uninstall pi omp`
to remove selected integrations, or `agenta uninstall` to remove the
detected plugins and shared package files. Both keep your tasks and CLI.

From a source checkout,
use `make plugin` to install the current branch's published plugin from GitHub. See the
[plugin guide](docs/plugins.md) for host-specific installation and reload steps.

## Quick start

Open your project and make sure your worker CLIs can run in Rex. Try a
read-only task in your main agent's chat. Replace Codex with any supported
CLI, role or worker.

> Ask Codex to trace how this project loads its configuration. Report the
> relevant files and tests without changing anything.

The Agenta skill directs the main agent to the CLI. It loads individual
help topics as needed. You can explore the same help from your shell with
`agenta help delegate`, `agenta help discuss` or `agenta help plan`.

Look for `Agenta <team title>` in Rex. The first tab, **Agenta Dashboard**,
shows team progress. The following tabs and panes show workers labeled by
their tasks. Click a task or use ↑ / ↓ to read its conversation. Press `d` for
task details and files, or `g` for dependencies. Click a worker or press `w`
and Enter to visit its Rex pane. Run `agenta dashboard` to find an
active team. In the team picker, press `h` to show or hide past teams,
`/` to search and `l`, `o` or Enter to open the selected team. Use `j` and
`k` to move, `gg` to jump to the top and `G` to jump to the bottom.
Press `p` to browse team documents, `r` to browse published results, or `c`
to inspect multi-agent proposal discussions and their stance matrix.
Select a file and press Enter to preview it. In the preview, press `p`
to open a read-only copy in your editor.
See the [dashboard guide](docs/dashboard.md) for shortcuts and JSON output.

After a task reaches `done`, an idle worker exits automatically. Rex closes
its pane and removes an empty worker tab. When the last worker exits,
Agenta closes the team's automatic dashboard. Rex gets the first chance
to close the session. Agenta checks a second later and removes it only
if it still exists and is empty. Run `agenta dashboard --all` to see saved results.
For a follow-up, ask your main agent to reuse the queue.

> Reuse the Codex queue to check which configuration errors lack test coverage.

For code changes, start on a clean working branch and review the plan first.
See [how implementation and review work](docs/plans.md#how-implementation-and-review-work)
for a diagram of approval, independent review and retries.

Put the original request in `sources/`, task excerpts in `sources/scoped/`
and full audits in `sources/reference/`. Map requirements to acceptance
checks in [Markdown task files](docs/plans.md#prepare-and-review). Workers can consult the full
audit on demand. An independent read-only reviewer must read all sources
and pass each such write before integration. A parent can
`collect` by batch, inspect full reports and `ack` each processed result
after the workers exit.

> Use Agenta to draft a plan for the missing tests. Wait for my approval,
> then ask Codex to implement the plan in a separate Git worktree.

Agenta verifies the worker's signed-off commit, rebases it onto the local
working branch and fast-forwards that branch. If the rebase conflicts,
the root agent resolves it in a separate worktree before Agenta
continues. See [automatic integration](docs/usage.md#automatic-integration).

## Coordinate agents

Run `agenta help collaborate` for a workflow overview. Each command has
its own help, including `agenta help review.start` and `agenta help task.handoff`.

| When you want to | Start here |
| --- | --- |
| Have agy recheck successive commits from your own branch | [Branch reviews](docs/branch-reviews.md) |
| Require several reviewers to pass the same write | [Reviewer panels and corrections](docs/plans.md#automatic-corrections) |
| Ask a teammate, get notified about blocked input or return a terminal to automation | [Questions and handback](docs/questions.md) |
| Connect running sessions across repositories or change the main agent | [Session discovery and control](docs/sessions.md) |
| Move unfinished work to another provider or bring a decision into a plan | [Checkpoints and decisions](docs/transfer.md) |
| Adjust dependencies, share a versioned contract or flag overlapping writes | [Task orchestration](docs/orchestration.md) |
| Answer a question, guide a worker or retry a task in Rex | [Dashboard actions](docs/dashboard.md#act-from-the-dashboard) |
| Limit team activity or test combined commits before advancing your branch | [Budgets and verification](docs/limits.md) |

## Reuse a worker configuration

Add a named worker and a role to `~/.config/agenta/config.toml`. Leave
`model` unset to keep your CLI's default model. See the
[annotated user configuration](examples/config.toml) for all available settings.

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

[Usage guide](docs/usage.md) · [Discussions](docs/discussions.md) · [Contributing](CONTRIBUTING.md)
