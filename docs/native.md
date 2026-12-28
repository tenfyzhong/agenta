# Native worker setup

See [Roles and workers](workers.md#cli-options) to choose a model, reasoning
effort or native profile when launching a worker.

Agenta launches the provider's interactive command in a Rex block. You can
answer approvals, interrupt work, or take over in the provider's own UI. The
initial prompt starts with the English task title when provided and includes
the delivery ID. The worker retrieves the task body through the Agenta MCP
server or `agenta call receive`. Rex block labels use the supplied title,
while worker tabs leave the window label unset so Rex shows the running agent's
terminal title and session name.
Codex workers are asked to set their own thread title with
`codex_tui.set_thread_title` when available. Without that tool, Codex and
Antigravity CLI can generate their own names from the initial prompt.

| Provider | Read profile | Write profile | Follow-up delivery |
| --- | --- | --- | --- |
| Codex | `--sandbox read-only` | `--sandbox workspace-write` | `codex queue` on versions that support it. Delivery is confirmed by the matching prompt hook. |
| Claude Code | `--permission-mode plan` | `--permission-mode manual` | Submit from the native composer. |
| Antigravity CLI | `--mode plan --sandbox` | CLI permission settings | Submit from the native composer. |

Claude Code and Antigravity plan mode rely on provider behavior and configured
permissions. For a hard filesystem access boundary, run the worker in an
environment where the OS enforces that boundary. Review the worktree permissions
and enabled MCP tools independently of the provider's plan mode.

## Codex

Agenta supplies command hooks, session-scoped workspace trust
(`projects.<dir>.trust_level="trusted"`), and the HTTP MCP endpoint through
session-scoped CLI overrides. Codex reads the worker bearer token from
`AGENTA_TOKEN`. The worker override takes precedence over the
[global MCP entry](mcp.md#one-command-setup).

On first launch, review the Agenta commands in Codex's native hook trust
prompt or in `/hooks`. A managed policy can disable hooks or MCP independently.
Unapproved hooks do not record delivery or automatic completion.

Codex reports prompts, final visible assistant text, interruptions, and session
end when the corresponding hooks fire. The native thread and turn IDs identify
these events. Queue acceptance and prompt-hook acknowledgment are separate.
Agenta does not request `codex queue --resume`, so a closed or unavailable Rex
worker is not reopened by a queue operation.

[Codex lifecycle hooks](https://developers.openai.com/codex/hooks)

## Claude Code

Agenta supplies command hooks via inline `--settings` and the HTTP MCP endpoint
via `--mcp-config`. The settings live for that launch. For managed launches,
the MCP configuration references the worker's environment variables without
placing their values in the command arguments. Agenta supplies the title at
launch with `--name`. The selected permission mode still leaves permission
decisions to Claude Code.

Claude Code reports submitted prompts, final visible assistant text, API
failures, and session end. The standard prompt and stop payloads identify the
session but may omit a turn ID. A terminal interrupt need not produce a Stop
hook. The bus must treat missing completion evidence as unknown.

[Claude Code lifecycle hooks](https://code.claude.com/docs/en/hooks) · [Claude Code MCP configuration](https://code.claude.com/docs/en/mcp)

## Antigravity CLI

Agenta launches `agy --prompt-interactive` in the original terminal. To enable
automatic lifecycle observation, merge the following group into a trusted
workspace's `.agents/hooks.json` or the global `~/.gemini/config/hooks.json`.
Preserve existing hook groups. The guard scopes the group to workers launched
by Agenta. Review it in `/hooks` and start a new CLI session.

```json
{
  "agenta": {
    "PreInvocation": [
      {
        "type": "command",
        "command": "if [ -n \"${AGENTA_TOKEN:-}\" ] && [ -n \"${AGENTA_BIN:-}\" ]; then exec \"$AGENTA_BIN\" hook agy; fi"
      }
    ],
    "Stop": [
      {
        "type": "command",
        "command": "if [ -n \"${AGENTA_TOKEN:-}\" ] && [ -n \"${AGENTA_BIN:-}\" ]; then exec \"$AGENTA_BIN\" hook agy; fi"
      }
    ]
  }
}
```

Antigravity loads hooks from its hook files and installed plugins. The
`--settings` flag does not install hooks. For a parent session, run
`agenta mcp setup agy` and verify the Agenta entry in `/mcp`. These
lifecycle hooks apply to workers launched by Agenta.

The CLI and App share global MCP settings. Agenta passes a temporary
`--settings` overlay file to managed CLI sessions. It preserves existing
permissions and `trustedWorkspaces`, adds a deny rule for `mcp(agenta/*)` so
the worker uses `agenta call` with its own identity, and trusts the worker's
workspace directory for that session without editing `settings.json`. The
worker removes the temporary file on exit.
In Antigravity App, check **Plugins → Installed → MCP Servers**. Use
`agy mcp remove agenta` when you want to remove the global entry. Remove the
`agenta` group from the hook file to turn off lifecycle capture.

The native stop payload has no assistant text. When the CLI's local transcript
has a complete matching explicit user step, Agenta can project its turn ID and
latest visible model response. The adapter takes at most 4 MiB from the
expected conversation's transcript and omits tool output and thinking. Missing,
incompatible, or partially written transcripts yield no automatic response.
Antigravity does not reliably emit a stop event on every interruption and has
no CLI session-end hook in the documented lifecycle.

[Antigravity CLI hooks](https://antigravity.google/docs/hooks/?tab=cli) · [Antigravity MCP configuration](https://antigravity.google/docs/mcp/)

## Explicit completion

If a worker cannot capture completion via hooks, it can return its own result
as JSON from inside the managed worker environment.

```fish
printf '%s\n' '{"text":"The tests passed."}' | agenta call complete
```

The adapter tests use recorded-format JSON examples and a fake Codex queue
executable. They exercise argument construction, filtering and correlation
without an account, model call, or changes to provider settings. The local CLI
help used for compatibility checks was Codex 0.180.0, Claude Code 2.1.323,
and agy 1.5.31. Verify hook trust, MCP connectivity, and native queue
acknowledgments in your installation before relying on background delivery.
