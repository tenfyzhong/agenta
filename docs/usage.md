# Working with Agenta

Use the [quick start](../README.md#quick-start) to delegate from a configured
agent. This guide covers CLI calls, task dependencies, Git worktrees and
local settings.

## Delegate from the terminal

Install Git, Rex and at least one configured agent CLI. Run these commands
from the workspace you want to share.

```sh
agenta help delegate
agenta call delegate '{"agent":"codex","team_title":"Authentication review","title":"Review the Login Flow","task":"Review the login flow. Report findings with file references."}'
agenta call read '{"ref":"team"}'
agenta call receive '{"wait_ms":30000}'
```

The CLI starts the daemon on demand. `agenta status` reports whether it is
running, and `agenta status --json` prints the same information for scripts.
Both forms leave a stopped daemon stopped. Agenta exits after 30 minutes of
inactivity by default. It keeps running while workers, pending dispatches,
wake retries or live watchers need it.

After upgrading Agenta, run your next command as usual. The first request
from the main session that needs the daemon (for example, `agenta call read`,
`agenta dashboard` or `agenta wait`) restarts an older daemon with the new
CLI before sending the request. Existing workers can still report results
to the same team. An in-flight request can lose its connection during the
restart. Status checks, managed worker calls and dashboards opened
automatically by the daemon never trigger an upgrade.

Agenta compares release versions and never downgrades a newer daemon.
For development builds (`<tag>+dev.<commit>` or `dev`), it restarts when the
CLI file was modified after the daemon started, even for a rebuild of the
same commit. When switching between development and release builds or
using an unrecognized version, run `agenta stop` to switch explicitly.

`agenta stop` requests shutdown and preserves worker worktrees and stored
results. An active worker can start the daemon again when it reports an
event. Run `agenta stop` after changing the daemon configuration so the next
request picks up the new settings.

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
startup files. The worker gets that environment and its Agenta credentials. Changes made only in another terminal stay in
that terminal. Start a new worker after changing your shell configuration.
Automatic follow-ups to an existing Codex session use `codex queue` from
the daemon, which needs access to the CLI and the same `CODEX_HOME`.

Read-only is the default. Launching a real provider can use its own credentials
and model quota. Check its native approval prompts in Rex.

- [Install the Agenta plugin](plugins.md)
- [Codex, Claude Code and Antigravity CLI hooks](native.md)
- [Pi, OMP and OpenCode workers](extensions.md)

## Workspace and conversation

Run CLI commands from the project's directory, or set `AGENTA_WORKSPACE`
to its absolute path. Keep that workspace and conversation selected when
you read, approve, delegate and collect. Managed workers use their assigned
identity and directory.

Agenta scopes each team to the workspace and conversation. For manual CLI
work in multiple sessions in the same checkout, set `AGENTA_SESSION` to a
stable name per session. Codex supplies `CODEX_THREAD_ID`, Claude Code
supplies `CLAUDE_CODE_SESSION_ID`, and Antigravity supplies
`ANTIGRAVITY_CONVERSATION_ID`. A host plugin can also supply
`AGENTA_MAIN_AGENT` and `AGENTA_MAIN_SESSION`. When no session ID
is available, Agenta uses the Rex block and falls back to the workspace.

When the first worker starts, Agenta tries to place it in the caller's Rex
tab. If you resume the same conversation in another pane before delegating,
Agenta uses the current pane. If Rex reports that the inherited `REX_BLOCK`
no longer exists, Agenta creates a dedicated Rex session for the team.
The workspace and conversation
stay the same. A failed or ambiguous lookup still blocks the launch.

Set `team_title` on the first delegation to name the goal in a single
public line of up to 120 characters. Otherwise the team label uses the
first task's public title, the saved main session title or the workspace
directory name. A new team session in Rex uses that label. Later
assignments do not change it. Use `agenta call read '{"ref":"team"}'` to
see both `team_title` and `session_title`.

Use [session collaboration](sessions.md) to exchange messages between
existing agents in separate workspaces or transfer control of a team.

## Watch progress

Open **Agenta Dashboard** in the team's Rex session. From any shell,
`agenta dashboard --all` lets you choose a team, including previous teams.
For a single snapshot use `agenta status --team <team-id> --json`. To wait
asynchronously for unread events without acknowledging them (used by
background watchers and root wake extensions), run
`agenta wait --team <team-id> [--after <seq>] [--until any|all_done] [--stream]`.
Each page has up to 50 events. If `more` is true, pass the returned `cursor`
as `--after` to read the next page. With `--stream`, Agenta drains the pages
and reports `all_done` only on the last one. Inside a worker, `wait` also
reports decision responses, cancellations and changes to dependency results.
The [dashboard guide](dashboard.md) explains task counts, worker activity and
terminal navigation.

### Resume the main agent

Follow the `wake_mode` and `next` fields returned by `delegate`. Avoid polling
`agenta status`, `agenta call collect`, or short `--timeout` waits in a loop.
Keep the returned `team` and `batch` IDs. When the main agent wakes, run
`agenta call receive` until the inbox is empty. Use
`agenta call collect '{"batch":"<batch-id>"}'` for the results and `ack` for
each result it has processed. If you acknowledged a write during review, you
can acknowledge the same ref again to clear its final integration notice.
Acceptance, retry, cancellation and revision withdraw superseded notices from
the queue and preserve their history.

- **`wake_mode: "push"`** (**Codex Desktop / CLI** and **OpenCode**):
  Returned when the main session ID is known and the daemon can resolve the
  host CLI (`codex` or `opencode`, including from `$HOME/.local/bin` and the
  login shell `PATH`). End your turn without polling; Agenta queues a wake
  prompt directly into the session (including live Codex Desktop threads with
  an active writer) when events are ready. When OpenCode's root plugin is
  installed, its active `agenta wait --stream` watcher automatically suppresses
  duplicate server-side pushes.
- **`wake_mode: "plugin_watch"`** (**Pi** and **OMP**):
  Their root plugins watch qualifying CLI delegation receipts and resume an
  idle session. While the session is busy, the plugin keeps a pending update
  for each team. If the listener exits unexpectedly, check the inbox with
  `receive`.
- **`wake_mode: "background_wait"`** (**Antigravity App / CLI** and **Claude Code**):
  Run the returned `watch_command` once in the background (or with `--stream`
  in Claude Code Monitor) and end your turn so the host's completion
  notification wakes the session without polling.
- **`wake_mode: "wait"`** (other synchronous shells or hosts where push is
  unavailable): Run `watch_command` once in the background if the shell can
  notify this session, or once in the foreground without short-timeout polling
  loops, then run `receive`.

An active watcher or unfiltered blocking `receive` suppresses duplicate
daemon notifications. Filtered reads leave other events eligible to wake
the main agent. Results stay available after workers exit and after the
daemon shuts down. See
`agenta help receive` and `agenta help collect` for recovery commands.

## CLI calls

Run `agenta help` to find operations, then `agenta help <topic>` for
examples and parameters. See `agenta help plan` for write tasks and
`agenta help team` for parallel and dependent tasks. Add `--field <name>`
to inspect one parameter. Help works while the daemon is stopped.

Pass a method's parameters as a JSON argument to `agenta call <method>`
or pipe that JSON into the command. Use a public English title of up to
72 ASCII characters, starting with a letter or digit and containing at
least one letter. Include a title for every managed worker delegation and
every item in a batch. Agenta uses the title in Rex and for new write
worktrees. Keep private information out of titles.

| Method | Common params | Behavior |
| --- | --- | --- |
| `roles.list`, `workers.list` | Optional `after` | Discover [templates and CLI options](workers.md) for this workspace. |
| `session.register`, `session.list`, `session.connect`, `session.accept`, `session.send`, `session.disconnect` | `to`, `link`, `text` | [Connect native sessions](sessions.md) across worktrees and repositories. |
| `team.transfer`, `team.claim` | `to`, `transfer` | Invite and confirm a new primary session. |
| `task.checkpoint`, `task.handoff` | `task`, `execution`, `checkpoint_ref` | [Transfer progress](transfer.md) to another worker. |
| `task.update`, `artifact.publish` | `task`, `delivery`, `key` | [Adjust queued work and share intermediate results](orchestration.md). |
| `question.status`, `question.resolve`, `handback` | `ref`, `text`, `agent` | [Resume a paused question or return a terminal](questions.md). |
| `budget.set`, `budget.status`, `usage.report` | `max_assignments`, `seconds`, `max_cost_micros`, `delivery` | [Limit dispatch and inspect observed usage](limits.md). |
| `integration.policy`, `integration.verify` | `require_verification`, `batch`, `head`, `verdict`, `evidence` | [Verify the combined checkout](limits.md) before publishing. |
| `delegate` | `role`, `worker` or `agent`, `task` and `title` or titled `tasks`, `plan_ref` for writes, optional `task_key` | Reserve a new queue with optional `model` and `effort` overrides, or append to an owned `queue`. |
| `discuss.start`, `discuss.continue`, `discuss.conclude`, `discuss.cancel`, `discuss.list` | `title`, `topic` or `plan_ref`, `participants`, `mode` (`debate`/`parallel`/`sequential`), `max_rounds`, optional `synthesizer`, `guidance` | Run a [multi-agent proposal discussion](discussions.md) across any mix of providers. |
| `review.start`, `review.submit`, `review.status`, `review.close` | `reviewers`, `base`, `head`, `criteria`, `review` | Run a [read-only review of an existing branch](branch-reviews.md) across successive commits. |
| `plan.prepare`, `plan.create`, `plan.approve`, `plan.revise` | `draft_id` for local Markdown, `plan_ref` for a specific version | Prepare and review a [shared plan](#shared-plans) before dispatch. |
| `plan.check` | `delivery`, `assessment` | Record coverage after reading a write plan with sources. Report gaps with `block`. |
| `plan.confirm` | `ref`, `digest` | Confirm a full local read of one required file. |
| `result.prepare`, `complete` | `delivery`, `summary`, optional `verification`, `stance` (for discussions) and `result_ref` on completion | Publish a worker report or discussion turn. |
| `block`, `fail` | `delivery`, `text` | Report an obstacle or failure for this assignment. |
| `collect`, `ack` | `batch` and a result `ref` for acknowledgment | Inspect batch progress, then mark processed results. |
| `send` | `to`, `text`, optional `task` or `pause` | Enqueue a question. Use `pause` to wait for its answer in your active task or `kind: "note"` for a one-way message. |
| `question.status`, `question.resolve` | Question `ref`, `text` for resolution | Check delivery and wait status or supply a parent decision. |
| `handback` | Optional `agent` | Return a confirmed idle managed terminal to Agenta after manual takeover. |
| `receive` | `wait_ms`, `reply_to`, `task` | Read and acknowledge matching deliveries. Maximum wait is 30 seconds. |
| `read` | `ref`, optional `view` and `after` | Inspect a team, member, task, plan, discussion (`dc...`), thread, message or result. |

```sh
agenta help plan
agenta help delegate --field tasks.depends_on
agenta call send '{"to":"<member-id>","text":"What is the API contract?","task":"<task-id>"}'
agenta call receive '{"reply_to":"<message-id>","wait_ms":20000}'
agenta call send '{"reply_to":"<received-message-id>","text":"Use FindUserByEmail."}'
agenta call read '{"ref":"<task-id>","view":"threads"}'
agenta call read '{"ref":"<result-id>","view":"full"}'
```

A question and reply retain their thread. Only the recipient gets a delivery.
Task-linked peer discussion is visible to team members on demand, except during
an in-progress parallel discussion round where hidden peer turns (their task
details, results, block reasons, and third-party task-linked threads) stay
concealed from same-round participants while actual senders and recipients can
still read their own messages. Omit `task` for a discussion restricted to the
participants. Use `kind: "decision"` to escalate to your parent. Results and
blockers go to the delegating member. A reply to a question cannot complete an
unrelated task.

A worker that needs a reply before continuing can suspend its current
assignment. The answer resumes the same task and execution after the old
turn ends. The parent can answer if the request expires. See
[questions during an assignment](questions.md) for examples, terminal
notifications and returning a manually controlled session to Agenta.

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

Save the following parameters to `tasks.json`, substitute your approved plan
reference, then run `agenta call delegate < tasks.json` from the workspace.

```json
{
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
```

The response maps submission keys to persistent task IDs. Use those IDs for
later calls. `review: true` requires parent acceptance via `accept` before
integration. For writes with sources, use `reviewer` to select a separate
agent or `reviewers` for a panel. Use `review_loop: {"mode":"until_pass"}` for
[automatic corrections](plans.md#automatic-corrections).
A worker may delegate within its permission level. The root is depth zero.
Agenta allows two delegation levels and six simultaneous workers per
team. Only the delegating parent can cancel its task.

### Shared plans

The root can save a draft before splitting work into tasks. Show the exact
revision to the user and wait for explicit agreement before recording approval.
Use the same team session and workspace throughout.

```sh
agenta plan import ./login-plan
agenta call read '{"ref":"<plan-ref>","view":"full"}'
```

For new implementation plans, [separate global, task-specific and on-demand sources](plans.md#preserve-the-original-requirements), map requirements to task checks and delegate with `task_key`. For a plan without sources, the parent can
use inline assignments after approval.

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
Agenta verifies its commit. With [source-backed checks](plans.md#check-coverage-and-review-changes),
every assigned independent reviewer must pass the same write before it can
advance. An accepted task becomes `pending_integration`, or stays in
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
commit. With [combined verification](limits.md) enabled for the team,
the root first receives `task.integration_blocked` and must test the
detached candidate and report the result using `integration.verify`.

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
  its last pane closes. After the last worker exits, Agenta closes the
  team's automatic dashboard and gives Rex one second to close the session.
  Agenta then removes the session only if it still exists and has no tabs
  or detached blocks.
  Other tabs, panes, workers moved to another session and manually opened
  dashboards stay open. Pending cleanup keeps the daemon awake unless
  it is waiting for a retained worker pane. Cleanup can resume on restart.
  Pending review or integration alone keeps the worker available. Active
  turns and outstanding deliveries also keep it open. If Agenta cannot
  confirm a native turn has ended, the pane
  stays open. See [native completion](native.md#explicit-completion) for
  queue reuse and manual exit. Blocked or failed tasks remain available
  for inspection.
- Codex (`codex queue`), Pi, OMP, and OpenCode keep their live session open
  for follow-up assignments and active discussion rounds. OpenCode's worker
  TUI plugin polls for follow-ups while idle. Manual takeover suspends
  automatic deliveries until `handback`. The `/agenta-inbox` command
  still checks for deliveries on demand. If a follow-up submission fails, Agenta marks the
  delivery uncertain so the owner can inspect and explicitly `retry`.
- Antigravity CLI and Claude Code require manual follow-up delivery inside an
  active pane. If a new assignment on the same queue remains unclaimed after
  the three-second grace period, Agenta closes the idle worker and launches
  the follow-up with `--resume <session-id>` once the old pane is confirmed
  closed (preserving conversation context and session-scoped read ledgers, and
  falling back to a fresh session if the old pane was moved, could not close,
  was manually taken over, belonged to a closed discussion, or if `--resume`
  launch fails and is explicitly retried). It rechecks the checkout and
  dependencies on launch.
  This handoff also works while a read result awaits acceptance or a
  write awaits integration outside a frozen batch. It preserves the review
  decision and synchronizes the checkout if integration rewrites the commit.
  If `refresh` requeues the previous task after an input changes, the
  handoff still works, even when the refreshed task itself runs next.
  If another worker takes the refreshed task, later changes to its inputs
  no longer block the original worker's handoff.
  Refreshing a queued assignment updates its inputs without sending an
  extra reminder. Workers already handling the task still receive a notice.
  A hold, manual takeover, other pending mail or a delivery already offered
  to the worker prevents this restart.
  When you explicitly `ack` a finished result, questions you queued for that
  worker with the same task ID during the assignment can expire on automatic
  exit. They remain visible as `cancelled` in `read` with `view: "threads"`.
  Use `hold` before acknowledging if you still need a separate answer.
  Questions sent after submission, notes, peer messages and questions without
  a task ID still keep the worker open.
- To keep a worker open, call `hold` before it finishes. A manual turn
  reported by the CLI in the idle pane also cancels automatic exit for
  that assignment. Some CLIs cannot report an unsent draft.
  After exit, use `read` to inspect saved results or `delegate` with the
  original `queue` to start another task. A new session keeps the queue
  settings. Include any context it needs from earlier results.
- Use the original terminal for manual input. Pass an owned `agent` ID to
  `hold` or `release` to suspend or resume automatic deliveries and automatic
  exit. Use `handback` after a manual takeover to return a confirmed idle
  session to Agenta. Workers can call these methods for themselves.
  `cancel` invalidates an execution. If you cancel during launch before
  the worker takes the assignment, Agenta retires the idle pane as soon
  as Rex reports its ID. A running worker receives a cancellation notice.
  After the matching turn ends, Agenta withdraws any unread stop request
  for that execution and lets the idle worker exit after the usual grace
  period. Cancelling a task after `refresh` still respects the previous
  turn's exit checks. Cancelling a queued assignment before it is offered
  leaves no stop request for the next turn.
  Stop a running native command in Rex for immediate interruption.
- Worker delivery starts with an opaque message ID. A matching lifecycle event
  confirms the turn. Workers use `receive` to load the task and context.
  Save the event's `id` and pass it as `delivery` to `complete`, `block`, or
  `fail`. This prevents a late report from affecting the next assignment.
  Use `summary` and optional `verification` for a completion and `text` for
  the reason when blocking or failing. Reports without a delivery ID are
  accepted for the first delivery in a worker process launched by a daemon
  that records delivery IDs. Workers carried over from older daemons must
  include the ID. A completion can also include a valid `result_ref` bound to
  the current assignment instead of a delivery ID.
- If launch fails or the interrupted launch lacks a verifiable ticket,
  Agenta revokes the worker credential and marks unfinished work as
  `blocked`. Inspect the terminal before retrying.
- If the daemon restarts during launch, the wrapper can register its pane
  for up to 45 seconds after starting. Agenta checks the launch proof and
  the live Rex process before tracking the pane. An unconfirmed launch
  with an unclaimed assignment sends the owner a `task.blocked` notice.
  Agenta withdraws the unread warning when it verifies pane registration,
  recognizes a matching prompt or receives an assignment receipt.
  Check the terminal first. If no worker started and the task is still
  unclaimed with no confirmed prompt or pane, use `retry` to launch again or `cancel`
  to free the slot. Both invalidate the old worker identity and leave any
  unverified pane untouched. Agenta never repeats the launch automatically.
- Missing hooks may require manual inbox retrieval. A confirmed process
  exit blocks unfinished work. Use `retry` after investigating. Timeouts
  do not cancel messages.
- The private SQLite database includes task text, messages,
  results and receipts. Treat it as sensitive local data. The daemon serves
  a single trusted OS account through a private Unix socket. Model traffic
  stays with each provider. Use a sandbox for untrusted executables. Keep
  credentials out of delegation text.
- External task tracking remains the responsibility of the agents' own
  tools. Pass existing tracking references and verification expectations as
  task instructions. No shared tracker database or synchronization plugin
  is required.

## Data and configuration

Run `agenta paths` to see the effective directories as JSON. This command
does not start the daemon or create files. macOS and Linux use the same XDG
defaults. Relative XDG values are ignored.

| Location | Default | Override |
| --- | --- | --- |
| Data directory | `~/.local/share/agenta` | `$XDG_DATA_HOME/agenta` |
| Configuration directory | `~/.config/agenta` | `$XDG_CONFIG_HOME/agenta` |
| Result directory | `~/.local/share/agenta/results` | `results/` under the data directory |
| Short assignments | `~/.local/share/agenta/assignments` | `assignments/` under the data directory |
| Plan directory | `~/.local/share/agenta/plans` | `plans/` under the data directory |

`AGENTA_HOME` sets the exact data directory and takes precedence over
`XDG_DATA_HOME`. The database (`bus.sqlite`), extension assets and daemon
files follow this setting. Configuration stays independent. Back up
[shared plans](#shared-plans), assignments and results alongside the database.

If neither data override is set and `~/.local/share/agenta/bus.sqlite` is
absent, Agenta continues to use an existing `bus.sqlite` under the previous OS config
directory (`~/Library/Application Support/agenta` on macOS, normally
`~/.config/agenta` on Linux). Agenta never moves a running database.

To configure the Rex executable, automatic dashboard or daemon idle timeout,
create `~/.config/agenta/config.toml` or `$XDG_CONFIG_HOME/agenta/config.toml`.
The fields are optional. The [annotated user configuration](../examples/config.toml)
also covers worker and role settings.

```toml
rex_bin = "/absolute/path/to/rex"
dashboard = true

[daemon]
idle_timeout = "30m"
```

Set `dashboard = false` and run `agenta stop` to disable automatic dashboard
tabs for new teams the next time the daemon starts. Manual viewing remains
available. Set `idle_timeout` to a positive duration such as `45m`.

`AGENTA_REX_BIN` takes precedence over `rex_bin`. Without either setting,
Agenta searches the daemon's PATH and then the native Rex installation.
