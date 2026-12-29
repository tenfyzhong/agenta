# Native worker setup

See [Roles and workers](workers.md#cli-options) to choose a model, reasoning
effort or native profile when launching a worker.

Agenta launches the provider's interactive command in a Rex block. You can
answer approvals, interrupt work, or take over in the provider's own UI. The
initial prompt starts with the English task title when provided and includes
the delivery ID. The worker retrieves the task body with `agenta call receive`.
Rex block labels use the supplied title,
while worker tabs leave the window label unset so Rex shows the running agent's
terminal title and session name.
The first line of the delivery prompt gives Codex and Antigravity CLI the
task title to use in their own sessions.

| Provider | Read profile | Write profile | Follow-up delivery |
| --- | --- | --- | --- |
| Codex | `--sandbox read-only` | Codex configuration and active profile | `codex queue` on versions that support it. Delivery is confirmed by the matching prompt hook. |
| Claude Code | `--permission-mode plan` | `--permission-mode manual` | Submit from the native composer. |
| Antigravity CLI | `--mode plan --sandbox` | CLI permission settings | Submit from the native composer. |

Claude Code and Antigravity plan mode rely on provider behavior and configured
permissions. For a hard filesystem access boundary, run the worker in an
environment where the OS enforces that boundary. Review the worktree permissions
and available tools when choosing an execution environment.

At launch, Agenta injects `agenta hook codex` or `agenta hook claude`
directly into each managed worker's settings. The command uses the absolute
path of the running Agenta binary and works without an installed plugin.
The main session's prompt path stays unchanged.

## Codex

Agenta passes `--sandbox read-only` for read tasks. For write tasks it omits
`--sandbox`, so the selected Codex profile and normal Codex configuration
determine access. A write assignment can still run with read-only permissions.
Review your Codex settings before delegating writes.

Agenta supplies command hooks and session-scoped workspace trust through CLI
overrides. It passes the workspace and its resolved path in a single TOML table
(`-c 'projects={"/path/to/repo"={trust_level="trusted"}}'`) so Codex preserves
dots in directory names. The CLI gets its assigned worker identity from
`AGENTA_TOKEN`. Some Codex sandboxes restrict Unix socket access.
Review any request to run the specific Agenta command outside the sandbox.
Keep the worker's filesystem restrictions in place.

The worker launcher sets `AGENTA_BIN` to its absolute executable path after
shell startup. The four Codex hooks use this variable so that moving to a
new versioned install directory keeps the reviewed command unchanged.
Missing or relative paths fail without a `PATH` lookup.

Review the commands in Codex's native prompt or in `/hooks` on first launch
and when switching from the old commands with embedded paths. Approve them
if you want automatic delivery confirmation and completion reporting.

Codex reports prompts, final visible assistant text, interruptions, and session
end when the corresponding hooks fire. The native thread and turn IDs identify
these events. Temporary Codex threads can end while the worker is still running.
Agenta binds the worker to the thread whose prompt matches the delivery ID.
If the initial prompt hook was missed, an authenticated `agenta call receive`
can supply `CODEX_THREAD_ID` when acknowledging the assignment. Other threads
cannot interrupt or retire that worker. The worker wrapper and Rex process
checks still detect exits if no thread has been identified.

Queue acceptance and prompt-hook acknowledgment are separate.
Agenta does not request `codex queue --resume`, so a closed or unavailable Rex
worker is not reopened by a queue operation.

[Codex lifecycle hooks](https://developers.openai.com/codex/hooks)

## Claude Code

Agenta supplies launch-scoped hooks via inline `--settings` and the
title via `--name`. The worker uses its CLI identity from the environment.
The selected permission mode leaves permission decisions to Claude Code.

Claude Code reports submitted prompts, final visible assistant text, API
failures, and session end. The standard prompt and stop payloads identify the
session but may omit a turn ID. A terminal interrupt need not produce a Stop
hook. The bus must treat missing completion evidence as unknown.

[Claude Code lifecycle hooks](https://code.claude.com/docs/en/hooks)

## Antigravity CLI

Agenta launches `agy --prompt-interactive` in the original terminal.
Install the [Agenta plugin](plugins.md) with `agenta install agy`.
Its `PreInvocation` and `Stop` hooks report only from managed workers.
Review hook trust in `/hooks` and open a new CLI session after installing.

Agenta passes a temporary `--settings` overlay to managed CLI sessions.
It preserves existing permissions and trusts the worker's workspace for
that session. The worker removes the temporary file on exit.

The native stop payload has no assistant text. When the CLI's local transcript
has a complete matching explicit user step, Agenta can project its turn ID and
latest visible model response. The adapter takes at most 4 MiB from the
expected conversation's transcript and omits tool output and thinking. Missing,
incompatible, or partially written transcripts yield no automatic response.
When a matching Stop has no final answer, the hook requests one continuation
to submit an explicit report. If the answer is still missing, the broker
retains the assignment in `awaiting_result` and alerts its parent. The
worker can complete it, or the parent can retry the same execution.
Antigravity does not reliably emit a stop event on every interruption and has
no CLI session-end hook in the documented lifecycle.

[Antigravity CLI hooks](https://antigravity.google/docs/hooks/?tab=cli)

## Explicit completion

If a worker cannot capture completion via hooks, it can return its own result
from the managed worker environment. Use [result.prepare](plans.md) first
for a long report.

```fish
printf '%s\n' '{"summary":"Tests passed","verification":"go test ./..."}' | agenta call complete
```

The adapter tests use recorded-format JSON examples and a fake Codex queue
executable. They exercise argument construction, filtering and correlation
without an account, model call, or changes to provider settings. The local CLI
help used for compatibility checks was Codex 0.180.0, Claude Code 2.1.323,
and agy 1.5.31. Verify hook trust and native queue acknowledgments in your installation before relying on background delivery.
