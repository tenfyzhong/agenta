# Multi-agent proposal discussions

Agenta supports broker-orchestrated multi-round proposal discussions (`discuss.*`)
so 2 to 6 agents—across any mix of providers, roles, models, and reasoning
efforts—can critique a proposal, respond to each other's arguments, and converge
before you draft or approve an implementation plan.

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
3. **Cross-provider compatibility**:
   - Persistent-session providers (`codex`, `pi`, `omp`) stay online across
     rounds so they keep their native session context and only read newly
     compiled round files.
   - Manual-inbox providers (`claude`, `agy`, `opencode`) retire cleanly after
     each turn and launch fresh sessions for the next round; Agenta's
     session-scoped read ledger automatically requires the fresh session to
     read `topic.md` and prior round transcripts before submitting.
4. **Structured stances & convergence**:
   - Each participant completes its turn with `agenta call complete` and a
     required `stance`:
     - Round 1: `propose`, `agree`, `concerns`, or `object`
     - Round 2+: `agree`, `concerns`, or `object`
   - Convergence is deterministic (**Strict Round Unanimity**): a discussion
     converges as soon as all participants finish a round with `stance: "agree"`
     (Round 2+ for open topics, or Round 1+ when reviewing a `plan_ref`).
   - Otherwise, Agenta compiles `round-R.md` and automatically queues Round
     `R+1` until convergence or `max_rounds`.
5. **Root wakeups**: Intermediate turns stay quiet in the root inbox. Agenta
   wakes the root once when the discussion reaches `discussion.converged`,
   `discussion.max_rounds`, or `discussion.blocked`.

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

- **Steer additional rounds (`discuss.continue`)**: Available when a discussion
  is in `max_rounds` or `converged`. Injects a durable `guidance-rN.md` note,
  optionally attaches a current draft or approved `plan_ref`, clears the
  previous summary pointer (preserving it in `summary_history`), and schedules
  1–3 additional rounds from the current round (`current_round + rounds`, up to
  12 rounds total). Completed discussion turns are immutable (`publish` and
  per-turn `plan.apply` are rejected; steer revisions via `discuss.continue`).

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

In `agenta dashboard`, press `c` inside a team view to open **Discussions**.
Select a discussion with `j` and `k` to inspect its round-by-round stance
matrix, and press `Enter` to open the live **Discussion Chatroom** view:

- Displays the topic card, root steering guidance notes, and every agent's
  messages in chronological order with provider/role metadata, stance badges,
  and live `Working…` / `Queued…` indicators for in-progress turns.
- Updates automatically as each agent finishes a turn (even mid-round) and
  follows the live tail when you stay at the bottom (`G` snaps back to live
  tail after scrolling up).
- Press `f` to toggle between full message bodies and compact summaries, `s`
  to preview the compiled summary/transcript Markdown, `p` to open a
  read-only copy in your editor, or `R` to retry any failed document previews.
