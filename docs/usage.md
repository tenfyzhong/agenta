# Working with Agenta

Use the [quick start](../README.md#quick-start) to delegate from your MCP
client. This guide covers CLI calls, task dependencies, Git worktrees and
local settings.

## Delegate from the terminal

Install Git, Rex and at least one configured agent CLI. Run these commands
from the workspace you want to share.

```sh
agenta call help
agenta call delegate '{"agent":"codex","team_title":"Authentication review","title":"Review the Login Flow","task":"Review the login flow. Report findings with file references."}'
agenta call read '{"ref":"team"}'
agenta call receive '{"wait_ms":30000}'
```

Use [Homebrew services](../README.md#install-with-homebrew) to start Agenta at
login. To run without a registered service, use `agenta start` before opening
a desktop client. The first CLI bus call can also start Agenta on demand.
Use a stable absolute path to the executable for long-running workers.
`agenta stop` requests shutdown without terminating the workers or removing
their worktrees. Clients, including active worker extensions, may start the
service again. When Homebrew manages Agenta, use
`brew services stop tenfyzhong/tap/agenta` to stop it.

Each new Rex worker runs the agent by name in a fresh interactive login
shell. Agenta uses the account's login shell, falling back to `$SHELL`
and then `/bin/sh` if the account lookup fails. To override it, set
`AGENTA_LOGIN_SHELL` to an absolute shell path in the Rex environment.
A read worker runs in the project directory and a write worker in
its assigned worktree. Fish loads your `codex` function, including an
autoloaded `functions/codex.fish`, before looking for a binary on `PATH`.
A wrapper can add a default profile and forward the worker's arguments.
If a [named worker](workers.md) already supplies `--profile`, forward
the arguments unchanged to avoid passing the flag twice.

Export variables and add hook tools such as `node` to `PATH` in your shell
startup files. The worker gets that environment plus its own Agenta
credentials and endpoint. Changes made only in another terminal stay in
that terminal. Start a new worker after changing your shell configuration.
Automatic follow-ups to an existing Codex session use `codex queue` from
the service, which needs access to the CLI and the same `CODEX_HOME`.

Read-only is the default. Launching a real provider can use its own credentials
and model quota. Check its native approval prompts in Rex.

- [Desktop MCP setup for Codex App and Antigravity App](mcp.md)
- [Codex, Claude Code and Antigravity CLI hooks](native.md)
- [Pi, OMP and OpenCode workers](extensions.md)

## Watch progress

Open **Agenta Dashboard** in the team's Rex session. From any shell,
`agenta dashboard --all` lets you choose a team, including previous teams.
For a single snapshot use `agenta status --team <team-id> --json`. To wait
asynchronously for unread events without acknowledging them (used by
background watchers and root wake extensions), run
`agenta wait --team <team-id> [--after <seq>] [--until any|all_done] [--stream]`.
The [dashboard guide](dashboard.md) explains task counts, worker activity and
terminal navigation.

## One MCP tool

Configure the [HTTP endpoint](mcp.md). The shared service advertises
only `agenta`. No Skill or global prompt is needed. The CLI accepts the same
method and params, either as one JSON argument or via stdin.

For desktop MCP calls, pass the project's absolute path in the top-level
[`workspace` field](mcp.md#workspace-and-conversation). You can omit it for `help`.
Give each task a [short English title](mcp.md#call-the-tool) when delegating
through MCP or from a managed worker. Root CLI calls can omit the title for
compatibility. The root can also set `team_title` on the first delegation
to name the overall goal. Use `read` with `{"ref":"team"}` to see both
`team_title` and the original `session_title`.

| Method | Common params | Behavior |
| --- | --- | --- |
| `roles.list`, `workers.list` | Optional `after` | Discover [templates and CLI options](workers.md) for this workspace. |
| `delegate` | `role`, `worker` or `agent`, `task` and `title` or titled `tasks`, `plan_ref` for writes, optional `task_key` | Reserve a new queue with optional `model` and `effort` overrides, or append to an owned `queue`. |
| `plan.prepare`, `plan.create`, `plan.approve`, `plan.revise` | `draft_id` for local Markdown, `plan_ref` for a specific version | Prepare and review a [shared plan](#shared-plans) before dispatch. |
| `plan.confirm` | `ref`, `digest` | Confirm a full local read of one required file. |
| `result.prepare`, `complete` | `summary`, optional `verification` and `result_ref` on completion | Publish a worker report. |
| `collect`, `ack` | `batch` and a result `ref` for acknowledgment | Inspect batch progress, then mark processed results. |
| `send` | `to`, `text`, optional `task` | Enqueue a question. Use `kind: "note"` for a one-way message. |
| `receive` | `wait_ms`, `reply_to`, `task` | Read and acknowledge matching deliveries. Maximum wait is 30 seconds. |
| `read` | `ref`, optional `view` and `after` | Inspect a team, member, task, plan, discussion, message or result. |
| `help` | optional `topic` and `field` | Discover advanced operations or just one field. |

```sh
agenta call help '{"topic":"plan"}'
agenta call help '{"topic":"delegate","field":"tasks.depends_on"}'
agenta call send '{"to":"<member-id>","text":"What is the API contract?","task":"<task-id>"}'
agenta call receive '{"reply_to":"<message-id>","wait_ms":20000}'
agenta call send '{"reply_to":"<received-message-id>","text":"Use FindUserByEmail."}'
agenta call read '{"ref":"<task-id>","view":"threads"}'
agenta call read '{"ref":"<result-id>","view":"full"}'
```

A question and reply retain their thread. Only the recipient gets a delivery.
Task-linked peer discussion is visible to team members on demand. Omit
`task` for a discussion restricted to the participants. Use `kind: "decision"`
to escalate to your parent. Results and blockers go to the delegating member.
A reply to a question cannot complete an unrelated task.

The default receive page has up to ten events. Use the same filters when
continuing with `after`, or omit the cursor to get all remaining unread events.
Long messages include a reference. Retrieve the full text in pages before
acting on incomplete instructions. Calls with a matching request ID and input
can replay a committed receipt. For CLI retries, set `AGENTA_REQUEST_ID` for
that one operation. Do not reuse it for different requests.

## Parallel implementation

The root can queue two independent tasks followed by a third after the
user approves the shared plan. Members share a queue and retain their own
native sessions. In this example `developer` is a display label when no
matching role is configured.

```json
{
  "workspace": "/absolute/path/to/project",
  "method": "delegate",
  "params": {
    "agent": "codex",
    "count": 2,
    "role": "developer",
    "mode": "write",
    "plan_ref": "<approved-plan-ref>",
    "tasks": [
      {
        "key": "model",
        "title": "Implement the User Model",
        "task": "Implement and test the user model."
      },
      {
        "key": "password",
        "title": "Verify Passwords",
        "task": "Implement and test password verification."
      },
      {
        "key": "login",
        "title": "Implement the Login Handler",
        "task": "Implement and test the login handler.",
        "depends_on": ["model", "password"]
      }
    ]
  }
}
```

The response maps submission keys to persistent task IDs. Use those IDs for
later calls. `review: true` requires parent acceptance via `accept` before
integration.
A worker may delegate within its permission level. The root is depth zero.
The service allows two delegation levels and six simultaneous workers per
team. Only the delegating parent can cancel its task.

### Shared plans

The root can save a draft before splitting work into tasks. Show the exact
revision to the user and wait for explicit agreement before recording approval.
Use the same team session and workspace throughout.

```sh
agenta plan import ./login-plan
agenta call read '{"ref":"<plan-ref>","view":"full"}'
```

After the user agrees, record approval and reuse the returned reference.

```sh
agenta call plan.approve '{"plan_ref":"<plan-ref>"}'
agenta call delegate '{"agent":"codex","mode":"write","plan_ref":"<plan-ref>","title":"Implement Login","task":"Implement login."}'
agenta call delegate '{"queue":"<queue-id>","plan_ref":"<plan-ref>","title":"Cover Login Regressions","task":"Add regression tests."}'
```

Write tasks require an approved revision. Read-only tasks may omit the plan
or review a draft. Each assignment carries only a reference. A worker receiving
`plan_read_required` must read each required file locally and attest with
`plan.confirm`, or follow all `read` pages with `view: "full"`. Each session can reuse a fully read revision.

An approved revision stays pinned to existing tasks. Use `plan.revise` to
propose changes, then `plan.approve` and `plan.apply` to update selected work.
Agenta stores each version under `plans/<team-id>/<plan-id>/vN/` in the data
directory. See [Plan review and delivery](plans.md) for the review
boundary, version history and recovery.

### Git handoff

1. A read worker uses the shared directory. Agenta fingerprints tracked Git
   state before and after the task. Existing edits are allowed. Untracked
   files and non-Git directories have no content-level verification.
2. A write worker uses a locked worktree under the Git common directory. For
   example, `Implement Login` becomes `wtm/agenta/implement-login` on branch
   `agenta/implement-login`. Agenta keeps these names short and adds numeric
   suffixes when necessary. Each worker reuses its original worktree for later
   tasks, including worktrees created by earlier versions.
   Each task ends with one signed-off commit directly on its recorded base
   and a clean worker checkout.
3. After closing a worker and preserving its changes, the repository owner can
   run `git worktree unlock <directory>`. Closing a pane does not delete work.

### Automatic integration

Write tasks require an approved plan. When a worker reports completion,
Agenta verifies its commit. The task becomes `pending_integration`, or
`review` if the parent requested `review: true`. The `task.review` event carries
the preliminary result. After reviewing it, use `accept` with the task ID to
release it for integration. A worker must wait until its child write tasks
are verified and accepted before completing its own write task. Their
commits are included with the accepted parent. If a native turn stops early, `awaiting_children`
preserves its assignment. After resolving the child writes, use `retry` to
redeliver it to the same worker. Cancelling a parent also cancels unfinished
child writes from that execution.

After active worker assignments settle, Agenta rebases each verified commit
onto the tip of the root's working branch in a separate linked worktree.
The target branch is captured at delegation and must remain checked out,
clean and on the expected ancestry. Use a working branch other than
`main` or `master`. A detached HEAD is ineligible. After the entire batch
rebases, Agenta fast-forwards the target branch locally, with no merge
commit.

After integration the root receives `task.result`. The original worker SHA
remains in `result.commit`. The task and result event report the rebased
SHA in `applied_commit`, and `integration_head` is the final batch tip.
Dependencies use the applied SHA. Use `read` with `ref: "team"` or a task ID
to inspect these fields, `target_branch`, `reason` and any active conflict.

#### Resolve a rebase conflict

Agenta pauses the batch and emits `task.rebase_conflict` with
`task_state: "integration_blocked"` and `conflict.dir`, `conflict.files`
and `conflict.commit`. Tasks with the same `integration_batch` share
one resolution. The root agent needs permission to edit and stage changes
in `conflict.dir`, the isolated checkout under the repository's Git
directory. Inspect the common base, Git's *ours* (the root tip and commits
already rebased) and *theirs* (the worker commit being applied).
Reconcile both changes, run the relevant tests there and stage only paths
in `conflict.files`. Remove any untracked build artifacts you created there,
including ignored files. Leave commit creation and `git rebase --continue`
to Agenta.

Call `integrate` once for the batch with a blocked task ID.

```sh
agenta call integrate '{"task":"<task-id>"}'
```

Agenta checks the staged resolution and continues the rebase. If another
commit advances the target in the meantime, Agenta replays the resolved
changes onto the new tip. If another conflict appears, repeat with the
newly reported directory and paths. Agenta advances the root branch only
after the full batch succeeds. Other guards
emit `task.integration_blocked`. Fix the reported condition and use
`integrate` to retry the saved batch. When the root cancels a blocked task,
Agenta preserves its conflict checkout for inspection and starts a new
batch from the remaining approved commits.

A replacement commit passed to `publish` must already be reachable from the
root branch. Affected workers keep their snapshots until the parent confirms
the revision with `refresh`.

Agenta checks dependency commits in the assigned worker checkout before
starting a task. On reuse, Agenta can move a clean managed worker checkout
to the integrated root after its commit has been rewritten. It preserves
dirty worktrees and unexpected Git history. If a stale checkout blocks a
task, inspect its `worker` and the member's `directory`. Bring that checkout
up to date with the integrated root, then use `retry` with the blocked
task ID.

## Operations and boundaries

- Once a task reaches `done`, Agenta gives an idle worker three seconds to
  pick up more work before closing its Rex pane. Rex removes the tab when
  its last pane closes. Other panes and the dashboard stay open. Workers
  stay available during review, integration, active turns and pending
  deliveries. Blocked or failed tasks remain available for inspection.
- To keep a worker open, call `hold` before it finishes. A manual turn
  reported by the CLI in the idle pane also cancels automatic exit for
  that assignment. Some CLIs cannot report an unsent draft.
  After exit, use `read` to inspect saved results or `delegate` with the
  original `queue` to start another task. A new session keeps the queue
  settings. Include any context it needs from earlier results.
- Use the original terminal for manual input. Pass an owned `agent` ID to
  `hold` or `release` to suspend or resume automatic deliveries and automatic
  exit. Workers can call these methods for themselves.
  `cancel` invalidates an execution and
  queues a cancellation notice. Stop a running native command in Rex when
  immediate interruption is needed.
- Worker delivery starts with an opaque message ID. A matching lifecycle event
  confirms the turn. Workers use `receive` to load the task and context.
  If a native hook cannot capture the final answer, use `complete` with
  `{"summary":"Result","verification":"Checks performed"}`. Report blockers with
  `block` or `fail` and a reason in `text`.
- An ambiguous launch or submission is never blindly repeated. Inspect the
  native pane and the task's delivery state. Missing hooks may require manual
  inbox retrieval. A positive process exit blocks unfinished work. Use
  `retry` after investigating. Timeouts do not cancel messages.
- Root scope uses the workspace plus a host thread identity when available.
  For CLI calls set `AGENTA_SESSION` to separate multiple teams in one
  checkout. Otherwise the CLI uses its Rex block or workspace. Set
  `AGENTA_WORKSPACE` for a different starting directory and
  `AGENTA_REX_BIN` to pin the Rex executable.
- The private SQLite database includes task text, messages,
  results and receipts. Treat it as sensitive local data. The service does
  not forward model traffic. A private Unix control socket and authenticated
  loopback HTTP endpoint serve a single trusted OS account. Use a sandbox
  for untrusted executables. Never put credentials in delegation text.
- External task tracking remains the responsibility of the agents' own
  tools. Pass existing tracking references and verification expectations as
  task instructions. No shared tracker database or synchronization plugin
  is required.

## Data and configuration

Run `agenta paths` to see the effective directories as JSON. This command
does not start a service or create files. macOS and Linux use the same XDG
defaults. Relative XDG values are ignored.

| Location | Default | Override |
| --- | --- | --- |
| Data directory | `~/.local/share/agenta` | `$XDG_DATA_HOME/agenta` |
| Configuration directory | `~/.config/agenta` | `$XDG_CONFIG_HOME/agenta` |
| Result directory | `~/.local/share/agenta/results` | `results/` under the data directory |
| Short assignments | `~/.local/share/agenta/assignments` | `assignments/` under the data directory |
| Plan directory | `~/.local/share/agenta/plans` | `plans/` under the data directory |

`AGENTA_HOME` sets the exact data directory and takes precedence over
`XDG_DATA_HOME`. The database (`bus.sqlite`), extension assets and local service
files follow this setting. Configuration stays independent. Back up
[shared plans](#shared-plans), assignments and results alongside the database.

If neither data override is set and `~/.local/share/agenta/bus.sqlite` is
absent, Agenta continues to use an existing `bus.sqlite` under the previous OS config
directory (`~/Library/Application Support/agenta` on macOS, normally
`~/.config/agenta` on Linux). Agenta never moves a running database.

To configure the MCP port, Rex executable or automatic dashboard, create
`~/.config/agenta/config.toml` or `$XDG_CONFIG_HOME/agenta/config.toml`.
All fields are optional. Keep them above any [worker and role tables](workers.md).
If you used the previous JSON format, copy your
settings into this TOML file. Agenta only reads the TOML file.

```toml
rex_bin = "/absolute/path/to/rex"
mcp_port = 2200
dashboard = true
```

Set `dashboard = false` and restart the service to disable automatic
dashboard tabs for new teams. Manual viewing remains available.

`AGENTA_REX_BIN` takes precedence over `rex_bin`. Without either setting,
Agenta searches the service PATH and then the native Rex installation.
`AGENTA_MCP_PORT` takes precedence over `mcp_port`. See [service and client
configuration](mcp.md#start-and-stop) before changing a running service.
