# Agenta

Agenta coordinates native CLI agents in Rex. One local Go process owns team
membership, a durable message bus, a dependency scheduler and per-agent
mailboxes. A caller sends a message to a logical member ID. Only the service
starts workers or requests delivery to an existing worker.

## Installation

Agenta runs on macOS and Linux. Install Homebrew, Go 1.25+ and Make.
From the checkout, build and link a local Homebrew installation.

```sh
brew tap tenfyzhong/tap
make update VERSION=local
brew list --versions agenta
agenta version
agenta paths
```

Both `make install` and `make update` default to `VERSION=local`. Homebrew
installs the built executable into the Cellar and links it under its own
prefix. Local versions have a `0.0.0-local.<digest>` keg and report `dev`.
Identical builds reuse the same keg. If another copy shadows the Homebrew
link, check `type -a agenta` before moving the older executable.

| Command | Effect |
| --- | --- |
| `make install VERSION=stable` | Install the latest release from the [tap](https://github.com/tenfyzhong/homebrew-tap) after the first formula update merges. |
| `make update VERSION=head` | Fetch and build the latest main branch. |
| `make switch VERSION=local` | Link an installed local build. Also accepts `stable` or `head`. |
| `make uninstall` | Uninstall through Homebrew. Agenta configuration and data remain in place. |

The stable formula uses native bottles for macOS arm64, Linux arm64 and
Linux x86-64. Homebrew builds the tagged source on other supported systems.
Use `make build` for a standalone `bin/agenta` without Homebrew.

## Quick start

Install Git, Rex and at least one configured agent CLI. Run these commands
from the workspace you want to share.

```sh
agenta call help
agenta call delegate '{"agent":"codex","task":"Review the login flow. Report findings with file references."}'
agenta call read '{"ref":"team"}'
agenta call receive '{"wait_ms":30000}'
```

The first bus call starts the service on demand. For a predictable worker PATH,
start `agenta serve` in a separate terminal first. Use a stable absolute path
to the executable for long-running workers. `agenta stop` requests shutdown
without terminating the workers or removing their worktrees. Clients, including
active worker extensions, may start the service again. No login service is
installed.

Read-only is the default. Launching a real provider can use its own credentials
and model quota. Check its native approval prompts in Rex.

- [Desktop MCP setup for Codex App and Antigravity App](docs/mcp.md)
- [Codex, Claude Code and Antigravity CLI hooks](docs/native.md)
- [Pi, OMP and OpenCode workers](docs/extensions.md)

## One MCP tool

Register the executable with argument `mcp`. The stdio server advertises
only `agenta`. No Skill or global prompt is needed. The CLI accepts the same
method and params, either as one JSON argument or via stdin.

| Method | Common params | Behavior |
| --- | --- | --- |
| `delegate` | `agent`, `task` or `tasks`, optional `plan` or `plan_ref` | Reserve a new queue, or append to an owned `queue`. |
| `send` | `to`, `text`, optional `task` | Enqueue a question. Use `kind: "note"` for a one-way message. |
| `receive` | `wait_ms`, `reply_to`, `task` | Read and acknowledge matching deliveries. Maximum wait is 30 seconds. |
| `read` | `ref`, optional `view` and `after` | Inspect a team, member, task, plan, discussion, message or result. |
| `help` | optional `topic` and `field` | Discover advanced operations or just one field. |

```sh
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

This MCP call queues two independent tasks followed by a third. Members share
a queue and retain their own native sessions. A role is a display label.

```json
{
  "method": "delegate",
  "params": {
    "agent": "codex",
    "count": 2,
    "role": "developer",
    "mode": "write",
    "plan": "# Login\nUse the existing password library. Keep credentials out of logs. Include a failed-login test.",
    "tasks": [
      {
        "key": "model",
        "task": "Implement and test the user model."
      },
      {
        "key": "password",
        "task": "Implement and test password verification."
      },
      {
        "key": "login",
        "task": "Implement and test the login handler.",
        "depends_on": ["model", "password"]
      }
    ]
  }
}
```

The response maps submission keys to persistent task IDs. Use those IDs for
later calls. `review: true` adds a parent acceptance gate via `accept`.
A worker may delegate within its permission level. The root is depth zero.
The service allows two delegation levels and six simultaneous workers per
team. Only the delegating parent can cancel its task.

### Shared plans

Pass the agreed Markdown as `plan` in a delegation (1 to 65,536 bytes).
Agenta stores one snapshot for the submitted tasks and returns its
`plan_ref`. Each worker receives that reference in `task.assign` with
instructions to read the plan before starting. The worker retrieves the
text through the bus, including across Git worktrees.

```sh
agenta call read '{"ref":"<plan-id>","view":"full"}'
agenta call delegate '{"agent":"claude","plan_ref":"<plan-id>","task":"Review the login tests."}'
```

If a read returns a `cursor`, pass it as `after` until there is no cursor.
Any member of the same team can read or reuse the plan. A new delegation
can supply updated Markdown to get a new ID. Previously assigned tasks keep
their original reference. Submitting a task without either field leaves it
independent of earlier plans, even in a reused queue.

Agenta stores the snapshot at `plans/<team-id>/<plan-id>/v1.md` under the
data directory. SQLite records the reference and content digest. Editing
or deleting the file makes the reference unreadable. Agenta only saves
plans explicitly submitted by a caller.

### Git handoff

1. A read worker uses the shared directory. Agenta fingerprints tracked Git
   state before and after the task. Existing edits are allowed. Untracked
   files and non-Git directories have no content-level verification.
2. A write worker uses a locked worktree under the Git common directory at
   `wtm/agenta/<team>/<member>`. The branch starts at the source commit.
   Leave one signed-off commit directly on the recorded base and a clean
   checkout per task. Agenta never stages files or merges code.
3. The scheduler checks all required commits against the actual target HEAD.
   Cross-worktree joins can block until the parent integrates both changes
   into that worker's branch. Inspect the task's `worker` and read the
   member's `directory`. After integration, use `retry` with the blocked
   task ID. For a reviewed squash, use `integrate` to record an equivalent
   full commit SHA on the prerequisite first.
4. `publish` revises an upstream result. Affected workers keep their snapshot
   until the parent confirms the new state via `refresh`. Delivery remains
   on hold until then. A running worker must check the revised evidence.
5. After closing a worker and preserving its changes, the repository owner can
   run `git worktree unlock <directory>`. Closing a pane does not delete work.

## Operations and boundaries

- Use the original terminal for manual input. Use `hold` and `release` with
  an owned `agent` ID to suspend or resume automatic deliveries. Workers can
  call these methods for themselves. `cancel` invalidates an execution and
  queues a cancellation notice. Stop a running native command in Rex when
  immediate interruption is needed.
- Worker delivery starts with an opaque message ID. A matching lifecycle event
  confirms the turn. Workers use `receive` to load the task and context.
  If a native hook cannot capture the final answer, use `complete` with
  `{"text":"Result and verification evidence"}`. Report blockers with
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
  not forward model traffic. A Unix socket and worker credentials provide
  application-level isolation within one trusted OS account. Use a sandbox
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
| Plan directory | `~/.local/share/agenta/plans` | `plans/` under the data directory |

`AGENTA_HOME` sets the exact data directory and takes precedence over
`XDG_DATA_HOME`. The database (`bus.sqlite`), extension assets and local service
files follow this setting. Configuration stays independent. Back up
[shared plans](#shared-plans) alongside the database.

If neither data override is set and `~/.local/share/agenta/bus.sqlite` is
absent, Agenta continues to use an existing `bus.sqlite` under the previous OS config
directory (`~/Library/Application Support/agenta` on macOS, normally
`~/.config/agenta` on Linux). Agenta never moves a running database.

To select a Rex executable, optionally create `~/.config/agenta/config.json`
or its XDG equivalent.

```json
{
  "rex_bin": "/absolute/path/to/rex"
}
```

`AGENTA_REX_BIN` takes precedence over `rex_bin`. Without either setting,
Agenta searches the service PATH and then the native Rex installation.

## Development

Use Node.js 24, Ruby and Make alongside Go. `make build` writes `bin/agenta`
without installing it. `make check` runs formatting checks, vet, Go race
tests and Node tests for extensions, installation and release packaging.

```sh
make build
make check
make release TAG=1.2.3
```

Pull requests run the same checks on Linux and macOS. The default integration
test exercises the daemon, native worker launch, shared plan retrieval and
result delivery with isolated Rex and Codex substitutes. A separate Linux job
loads extensions in pinned Pi, OMP and OpenCode CLIs without model inference.

See [Releasing Agenta](docs/releasing.md) for local archive checks, GitHub
Releases, Homebrew credentials and retry instructions.

Opt-in tests need installed local tools. The Rex test runs the built binary
in a temporary session with a fixture provider, without model inference.

```sh
env AGENTA_REX_INTEGRATION=1 AGENTA_TEST_NATIVE=1 go test -race -count=1 ./...
env AGENTA_TEST_NATIVE=1 node --test internal/adapter/extensions/native_smoke_test.mjs
```
