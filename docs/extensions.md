# Native Pi, OMP, and OpenCode workers

See [Roles and workers](workers.md#cli-options) for the model and thinking
options supported by each interactive CLI.

Agenta starts the provider's interactive CLI in Rex and keeps native input,
questions, and approvals available. A bundled extension forwards the visible
reply after a marked Agenta delivery settles. Progress in the terminal remains
visible during execution.

| Provider | Launch | Follow-up delivery |
| --- | --- | --- |
| Pi 1.9 | Load the bundled extension with `-e` | Submit through the native API when idle and the editor is empty |
| OMP 19.8 | Load the bundled extension with `--trusted-extension` | Submit through the native API when idle and the editor is empty |
| OpenCode 2 | Load a TUI plugin with inline CLI configuration and run a standalone server | Use `/agenta-inbox` or **Receive next Agenta task** from the command palette in the worker session |

OpenCode runs in standalone mode so it can use the managed worker's HTTP
credentials. After shell startup, Agenta merges its plugin, MCP endpoint
and mode permissions into the exported `OPENCODE_CLI_CONFIG_CONTENT` and
`OPENCODE_CONFIG_CONTENT` settings for that worker.
The OpenCode adapter waits for an explicit command
before submitting a follow-up because its TUI plugin interface does not expose
a supported draft check. The adapter does not edit the native composer.
[OpenCode CLI plugins](https://opencode.ai/docs/build/plugins/cli/) ·
[MCP server configuration](https://opencode.ai/docs/mcp-servers/#remote)

Extension files use owner-only permissions under `extensions/` in the
[Agenta data directory](usage.md#data-and-configuration), normally
`~/.local/share/agenta/extensions`. Worker startup leaves the user's config files intact.
Pi and OMP expose the `agenta` tool through their extension APIs. OpenCode
connects to the shared MCP URL with a worker bearer token from its
environment. Managed Pi write sessions exclude the parent Agenta tools.
OMP expands the worker's `AGENTA_TOKEN` in the HTTP header when present
and uses its configured desktop token otherwise. Each adapter invokes the bundled
Agenta executable for lifecycle observations. The worker receives the task
instructions through Agenta using a short delivery ID.
The extensions set the native session title when the provider exposes a
supported title API. This also applies when a reused worker takes a new task.

Agenta requires an [approved plan](plans.md) before dispatching write tasks.
Pi and OMP accept the same `plan.*` method names as MCP. Workers inherit
their active plan when delegating and cannot approve revisions. Provider
permissions still govern the tools a worker may use. Read mode limits Pi and OMP
tools and adds deny rules for editing, shell commands, subagents, and Code
Mode in OpenCode. These are application-level controls. Extensions, provider
rules, and subprocesses run with the user's local privileges.

Pi reports completion after its native settled event. OMP uses its terminal
agent-end event. OpenCode watches native inbox and execution events for the
worker's session. Interrupted turns are reported separately from successful
turns. A process crash may prevent an exit event. If a follow-up was offered
but its submission could not be confirmed, the extension leaves it for
inspection without repeating the input.

After a completed delivery, a manual prompt cancels the pending
[automatic exit](usage.md#operations-and-boundaries). Pi and OMP also
detect drafts during inbox polling. Only the session and turn identifiers
are needed for this notification. Use `hold` before typing in OpenCode
to keep the pane open while you draft a message.

Exercise the adapters with `go test ./internal/adapter/extensions` and
`node --test internal/adapter/extensions/lifecycle_test.mjs`. The
`native_smoke_test.mjs` suite can also run against the installed Pi and OMP
CLIs with `AGENTA_TEST_NATIVE=1`. Its temporary config and RPC discovery do
not make a model request. The same setting lets the Go suite check that
OpenCode recognizes the inline MCP declaration. OpenCode's full native TUI
and MCP round trip still need an end-to-end check.
