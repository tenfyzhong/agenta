# Multi-agent proposal discussions

Agenta supports broker-orchestrated multi-round proposal discussions (`discuss.*`)
so 1 to 6 agents—either a continuous 1v1 conversation between the main agent and
one sub-agent, or a 2-to-6 multi-agent debate across any mix of providers, roles,
models, and reasoning efforts—can critique a proposal, respond across rounds, and
converge before you draft or approve an implementation plan.

Use `decision`, `proposal_ref` and `unresolved` on `discuss.conclude` to
record the chosen proposal and any open questions. Import the saved record
with [plan.prepare and from_discussion](transfer.md#reference-a-discussion-decision-during-planning).

## How discussions work

Every participant runs strictly in **`read` mode** on the shared workspace.
The Agenta broker orchestrates rounds on top of the standard task scheduler and
immutable Markdown document store:

1. **Topic & optional plan**: `discuss.start` saves `topic.md` under
   `discussions/<team>/<disc-id>/<ref>/` and optionally binds an existing draft
   or approved `plan_ref` (superseded revisions are rejected on new bindings,
   while already-running rounds remain pinned to their revision).
2. **Turn ordering**:
   - `parallel` (default): every participant runs concurrently in Round `R`
     against the compiled outputs of Round `1..R-1`.
   - `sequential`: participants speak in declared order within each round;
     later turns immediately read earlier turns from the same round.
3. **Same-session continuity across all 6 providers**:
   - Live-session providers (`codex`, `pi`, `omp`, `opencode`) stay online across
     rounds of an active discussion (including 1v1 `awaiting_reply`) so each
     round runs as a new turn in the same live session without restarting the
     pane. An ordinary idle worker with no queued work or active discussion
     still auto-exits after the 3-second idle grace period.
   - Resume-based providers (`agy`, `claude`) persist their bound conversation /
     session ID (`--resume`) across turns and `delegate(queue=...)` follow-ups,
     preserving full conversation context and session-scoped read ledgers while
     falling back cleanly to a fresh session if a resumed launch fails, the old
     pane was not confirmed closed, or the pane was manually taken over.
4. **1v1 continuous discussions & multi-agent convergence**:
   - **1 participant (1v1 Main ↔ Sub-Agent)**: After the sub-agent finishes a
     round while `round < max_rounds`, Agenta compiles `round-R.md`, pauses in
     `awaiting_reply` (keeping the live session open or saving `--resume`), and
     wakes the root with `discussion.turn_ready`. Reply via `discuss.continue`
     (`guidance`) to run the next turn in the same session, or close with
     `discuss.conclude`. When `round == max_rounds` (including `max_rounds: 1`),
     the discussion finishes in `max_rounds` and wakes the root with
     `discussion.max_rounds` (you can still extend it with `discuss.continue`).
   - **2 to 6 participants (multi-agent)**: Each participant completes its turn
     with `agenta call complete` and a required `stance`:
     - Round 1: `propose`, `agree`, `concerns`, or `object`
     - Round 2+: `agree`, `concerns`, or `object`
   - Convergence is deterministic (**Strict Round Unanimity**): a multi-agent
     discussion converges as soon as all participants finish a round with
     `stance: "agree"` (Round 2+ for open topics, or Round 1+ when reviewing a
     `plan_ref`).
   - Otherwise, Agenta compiles `round-R.md` and automatically queues Round
     `R+1` until convergence or `max_rounds`.
5. **Root wakeups**: Agenta wakes the root on `discussion.turn_ready` (1v1
   round replies), `discussion.converged`, `discussion.max_rounds`, or
   `discussion.blocked`.

## Start an open-topic discussion

```sh
agenta help discuss
agenta call discuss.start '{
  "team_title": "Cache architecture debate",
  "title": "Cache Invalidation Debate",
  "topic": "Should we use write-through caching or event-driven invalidation for session lookups?",
  "mode": "parallel",
  "max_rounds": 3,
  "participants": [
    {"key": "arch", "agent": "codex", "focus": "Operational simplicity and failure modes"},
    {"key": "backend", "agent": "claude", "focus": "Consistency guarantees and latency"}
  ]
}'
```

Follow the returned `wake_mode` and `watch_command` without polling. When the
main session wakes, call `receive` and inspect the compiled summary:

```sh
agenta call receive
agenta call read '{"ref":"<discussion-id>"}'
agenta call read '{"ref":"<discussion-id>","view":"full"}'
```

## Debate a draft plan before approval

Pass any draft (or approved) `plan_ref` from the same team so participants read
`plan.md` and global sources, inspect scoped/reference sources and task files
on demand via `references`, and critique the design before you call
`plan.approve`:

```sh
agenta call discuss.start '{
  "title": "Review Search Pagination Plan",
  "plan_ref": "<draft-plan-ref>",
  "topic": "Focus on duplicate timestamp boundaries and index cost.",
  "mode": "sequential",
  "max_rounds": 2,
  "participants": [
    {"key": "architect", "role": "architect"},
    {"key": "reviewer", "role": "reviewer"}
  ]
}'
```

## Steer, conclude, or cancel

- **Steer or reply (`discuss.continue`)**: Available when a discussion is in
  `awaiting_reply`, `max_rounds`, or `converged`. Injects a durable
  `guidance-rN.md` note, optionally attaches a current draft or approved
  `plan_ref`, clears the previous summary pointer (preserving it in
  `summary_history`), and schedules the next turn (keeping the existing round
  budget when replying in `awaiting_reply` without `rounds`, or adding 1–3
  rounds up to 12 total). Completed discussion turns are immutable (`publish`
  and per-turn `plan.apply` are rejected; steer revisions via
  `discuss.continue`).

```sh
agenta call discuss.continue '{
  "discussion": "<discussion-id>",
  "guidance": "Confirmed: single-host local daemon only. Converge on the SQLite schema.",
  "rounds": 2,
  "plan_ref": "<revised-plan-ref>"
}'
```

- **Conclude early (`discuss.conclude`)**: Cancels unfinished turns and
  compiles a final summary from completed turns.
- **Cancel (`discuss.cancel`)**: Cancels the discussion and all unfinished turns.
- **Recover from `blocked`**: If a participant turn blocks or fails, inspect
  the turn task ID in `read '{"ref":"<discussion-id>"}'` and call
  `agenta call retry '{"task":"<task-id>"}'` to resume the discussion.

## Watch in the dashboard

Opening any team in `agenta dashboard` lands directly in the unified **Chat**
IM stream, which shows every topic, root steering note, participant turn,
1v1 `delegate` exchange, and live `Working…` / `Awaiting Reply` status bubble
in chronological order—press `J`/`K` to jump between messages and `Enter` to
open any message's full Markdown document immediately.

You can also press `c` inside a team view to open **Discussions** for a
round-by-round stance matrix, and press `Enter` on a specific discussion for
its focused **Discussion Chatroom** (`f` Full/Compact, `s` compiled summary,
`p` editor, `G` live tail, `R` retry).
