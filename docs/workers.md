# Roles and workers

A **worker** names a CLI and its launch settings. A **role** describes the
work and lists the workers that can take it. One worker can serve several
roles. Each new queue gets its own members and starts their native sessions
in Rex as tasks become ready.

Use a [checkpoint and handoff](transfer.md) to keep an existing task while
changing its worker. To connect two already running conversations, see
[session discovery](sessions.md).

## Configure a team

For a complete starting point, see the [six-role example](../examples/team).
Copy its `config.toml` and `roles/` into a new `.agenta/` directory in your
workspace, or merge selected entries into your existing configuration.
Adjust the CLI choices to match your accounts. No template is enabled
automatically.

Add tables to `~/.config/agenta/config.toml` or
`$XDG_CONFIG_HOME/agenta/config.toml`. Keep top-level settings such as `rex_bin` above the tables. This example uses the default models in your CLI
accounts. To pin one, uncomment the corresponding `model` line and replace
the placeholder with a model ID available to that account.

```toml
[workers.codex-dev]
agent = "codex"
description = "Implement and test APIs"
# model = "YOUR_CODEX_MODEL_ID"
effort = "high"

[workers.codex-deep]
agent = "codex"
description = "Investigate concurrency and storage bugs"
effort = "xhigh"
# profile = "work"

[workers.ui]
agent = "agy"
description = "Implement and check browser interactions"
# model = "YOUR_GEMINI_MODEL_ID"

[roles.backend]
description = "Service and database changes"
workers = ["codex-dev", "codex-deep"]

[roles.frontend]
workers = ["ui", "codex-dev"]

[roles.reviewer]
workers = ["codex-deep"]
mode = "read"
```

For a project override, put the following in
`<workspace>/.agenta/config.toml` and create the accompanying Markdown file.
Project entries replace the entire worker or role of the same name. Other
entries remain available. References resolve against the combined set.
The workspace is the team root, including when a child delegates from a
separate worktree. Only worker and role tables are allowed in this file.

```toml
[roles.backend]
description = "Project API and storage changes"
workers = ["codex-dev", "codex-deep"]
instructions = "roles/backend.md"
```

For example, save this text in `<workspace>/.agenta/roles/backend.md`.

```markdown
Check the API schema with the frontend owner before changing it.
Cover migration rollback and the previous client version in tests.
Report the commands run and any untested paths.
```

Review project configuration and instructions before delegating. They can
select a CLI and send text to its model. Keep secrets out of these files.
Instruction paths are relative to the directory containing the defining
configuration. Use a nonempty UTF-8 file of at most 16 KiB within that
directory. The worker receives the text in `task.assign.role_instructions`
alongside the task. The Markdown stays out of process arguments, Rex titles
and discovery replies.

## Discover and delegate

Run these commands from the project. Discovery reads the current
configuration without starting a worker. Each list returns up to 20
entries in name order. If a response includes a `cursor`, pass it as
`after` on the next call.

```sh
agenta call roles.list
agenta call workers.list
agenta help delegate --field effort
agenta call delegate '{"role":"backend","title":"Review API","task":"Trace the authentication checks."}'
```

The first worker in the role's list is the default. To use another
candidate, specify its name. For example, the following CLI call
selects `codex-deep` and overrides its effort for this queue.

```sh
agenta call delegate '{"role":"backend","worker":"codex-deep","effort":"high","title":"Review Storage Locks","task":"Find the lock acquisition order and report potential deadlocks."}'
```

- Use `worker` alone for a named CLI configuration without role instructions.
  Use `agent` alone for a direct launch. If `agent` accompanies a template,
  it must match the selected CLI. An unconfigured `role` with an explicit
  `agent` and no `worker` still works as a display label.
- A role's `mode` is an access ceiling. `read` prevents writes. `write`
  or an omitted setting allows either mode. Delegation always defaults to
  read. To request writes, pass `mode: "write"` and follow the
  [approved plan workflow](plans.md). A read-only worker cannot delegate writes.
- The `delegate` reply reports the worker template, provider, role, mode
  and requested launch settings. Its existing `agent` or `agents` fields
  contain the runtime member IDs used for messaging. Inspect a member with
  `read` and its ID. A task's `worker` field is the assigned member ID.
- Reuse the returned `queue` for related work. This preserves its settings
  and role instructions across daemon restarts. A queue with several
  members schedules the next task on an available member. To change the
  model, effort, role or worker, start a new queue. New queues read updated
  templates without a daemon restart.

## CLI options

A `delegate` model or effort takes precedence over the named worker's
value. When both are omitted, the CLI uses its own defaults, including
settings from the [login shell](usage.md#delegate-from-the-terminal).
Set a native `profile` in a user-level worker table. A project role can
select that named worker. Profile selection is unavailable as a per-call
override.

| Agent | Model | Effort | Profile |
| --- | --- | --- | --- |
| `codex` | `--model` | `-c model_reasoning_effort=…` | `--profile` |
| `claude`, `agy` | `--model` | `--effort` | Unavailable |
| `pi` | `--model` | `--thinking` | Unavailable |
| `omp` | `--model` | `--thinking` | `--profile` |
| `opencode` | Native default | Native default | Native default |

Use `workers.list` to see each adapter's accepted `efforts`,
`supports_model` and `supports_profile`. Agenta rejects unsupported
options before creating a queue, including overrides for OpenCode's
standalone full-screen interface. It never automatically switches to a
different worker or requests a lower effort after a failure.

Use exact model IDs. The CLI version, account and selected model determine
availability. A successful delegation records the requested settings.
It does not verify what a remote provider actually used. Inspect launch
errors in Rex and check `receive` for blockers.

For Pi, use the exact model ID or `provider/id` and set `effort` separately.
The managed extension checks the active model and thinking level before
each Agenta delivery. If Pi resolved a different selection, it stops the
delivery before inference and reports the mismatch for the current task.
Ordinary input in the terminal remains available.

Worker and role names use up to 64 ASCII letters, digits, underscores or
hyphens, starting with a letter or digit. Descriptions allow 2,048 bytes.
A role takes 1 to 128 distinct worker names. Model IDs and profile names
allow up to 256 bytes. Use a model ID without whitespace or a leading dash.
