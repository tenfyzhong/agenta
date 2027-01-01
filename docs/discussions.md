# Multi-agent proposal discussions

Agenta supports broker-orchestrated multi-round proposal discussions (`discuss.*`)
so 1 to 6 agents—either a continuous 1v1 conversation between the main agent and
one sub-agent, or a 2-to-6 multi-agent debate across any mix of providers, roles,
models, and reasoning efforts—can critique a proposal, respond across rounds, and
converge before you draft or approve an implementation plan.

Use `decision`, `proposal_ref` and `unresolved` on `discuss.conclude` to
record the chosen proposal and any open questions. Import the saved record
with [plan.prepare and from_discussion](transfer.md#reference-a-discussion-decision-during-planning).
To adopt the current arbiter recommendation, pass the completed synthesis's
`result_ref` as `proposal_ref`. Continuing the discussion archives that
synthesis, so its result is no longer eligible for direct selection.

## How discussions work

Every participant runs strictly in **`read` mode** on the shared workspace.
The Agenta broker orchestrates rounds on top of the standard task scheduler and
immutable Markdown document store:

1. **Topic & optional plan**: `discuss.start` saves `topic.md` under
   `discussions/<team>/<disc-id>/<ref>/` and optionally binds an existing draft
   or approved `plan_ref` (superseded revisions are rejected on new bindings,
   while already-running rounds remain pinned to their revision).
2. **Turn ordering & dialectical debate mode**:
   - `debate` (recommended for 2–6 agents): Round 1 runs all participants in
     **parallel** so each forms an independent thesis without anchoring or
     copying peers; Round 2+ runs **sequentially** so every participant reads
     earlier critiques and counter-proposals in the same round and cross-examines
     them directly.
   - `parallel` (default for backward compatibility): every participant runs
     concurrently in Round `R` against the compiled outputs of Round `1..R-1`.
   - `sequential`: participants speak in declared order within every round;
     later turns immediately read earlier turns from the same round.
3. **Same-session continuity & persistent team tab across all 6 providers**:
   - All discussion participants stay online while the discussion remains open
     (`running`, `blocked`, `awaiting_reply`, `converged`, or `max_rounds`) and
     only retire after `discuss.conclude` or `discuss.cancel`.
   - Live-session providers (`codex`, `pi`, `omp`, `opencode`) handle every
     follow-up round as a new turn inside the same live pane and conversation
     session without closing or reopening.
   - Resume-based providers (`agy`, `claude`) stay open while idle between
     rounds, recycle only when a follow-up turn is assigned, and immediately
     resume their bound conversation / session ID (`--resume`) inside the same
     Rex team tab while preserving full conversation context and session-scoped
     read ledgers (falling back cleanly to a fresh session if a resumed launch
     fails, the old pane was not confirmed closed, or the pane was manually
     taken over).
   - For teams with discussions, Agenta never auto-closes the team dashboard or
     destroys the Rex team session so users can keep reading the conversation
     history and steer follow-up rounds in place.
4. **1v1 continuous discussions & multi-agent convergence**:
   - **1 participant (1v1 Main ↔ Sub-Agent)**: After the sub-agent finishes a
     round while `round < max_rounds`, Agenta compiles `round-R.md`, pauses in
     `awaiting_reply` (keeping the live session open or saving `--resume`), and
     wakes the root with `discussion.turn_ready`. Reply via `discuss.continue`
     (`guidance`) to run the next turn in the same session, or close with
     `discuss.conclude`. When `round == max_rounds` (including `max_rounds: 1`),
     the discussion finishes in `max_rounds` and wakes the root with
     `discussion.max_rounds` (you can still extend it with `discuss.continue`).
   - **2 to 6 participants (multi-agent dialectical debate)**: Each participant
     receives its peers' keys, focuses, and latest stances, must read every
     required prior round/turn, and must critically cross-examine peer proposals
     against the codebase rather than passively summarizing or relaying them.
     Each turn submits `agenta call complete` with a required `stance`:
     - Round 1: `propose`, `agree`, `concerns`, or `object`
     - Round 2+: `agree`, `revise`, `concerns`, or `object`
       - Use `revise` whenever introducing a modified, alternative, or newly
         synthesized unified design so peers must verify it before convergence.
       - Use `agree` only when endorsing an already-proposed design as-is with
         zero remaining material objections.
   - Convergence is deterministic with four layered guarantees:
     1. **Unanimous Agreement / Sequential Sole-Revision Consensus**: a
        multi-agent discussion converges early when all participants submit
        `stance: "agree"` (Round 2+ for open topics, Round 1+ with `plan_ref`),
        or—in sequential rounds (`sequential` mode or Round 2+ of `debate`
        mode)—when speaker 0 submits `revise` and every subsequent speaker reads
        it and submits `agree`.
     2. **Final-Round Convergence Funnel**: on `round == max_rounds`,
        participants are instructed to stop non-blocking tweaks and either sign
        off (`agree`) or distill irreconcilable tradeoffs into at most 2
        concrete decision options for the user/root.
     3. **Deadlock / Stall Detection**: if two consecutive completed rounds fail
        to converge with zero `revise` attempts and non-shrinking `object` /
        `concerns` blockers, Agenta flags `stalled: true` and writes `## Stall
        Alert` / `## Stall / Deadlock Detected` into round and summary docs.
     4. **Optional Arbiter Synthesizer (`synthesizer`)**: when `synthesizer` is
        configured on `discuss.start` (either `{"participant": "<key>"}` to
        reuse a participant with 0 extra worker slots, or an independent
        read-only worker within the 6-worker cap) and the final round finishes
        without consensus, Agenta automatically enters `synthesizing`, schedules
        one read-only arbiter turn requiring all round transcripts, embeds the
        arbiter's `## Recommended Unified Design` + minority report directly
        into `summary-rR.md`, and wakes the root with `discussion.synthesized`
        (from which you can accept, conclude, or still continue via
        `discuss.continue`).
   - Without a `synthesizer`, an unresolved final round stops cleanly in
     `max_rounds` and compiles `summary-rR.md` with a stance matrix,
     round-by-round evolution, and any unresolved objections or revisions.
5. **Root wakeups**: Agenta wakes the root on `discussion.turn_ready` (1v1
   round replies), `discussion.converged`, `discussion.synthesized`,
   `discussion.max_rounds`, or `discussion.blocked`.

## Start an open-topic discussion

```sh
agenta help discuss
agenta call discuss.start '{
  "team_title": "Cache architecture debate",
  "title": "Cache Invalidation Debate",
  "topic": "Should we use write-through caching or event-driven invalidation for session lookups?",
  "mode": "debate",
  "max_rounds": 3,
  "participants": [
    {"key": "arch", "agent": "codex", "focus": "Operational simplicity and minimal moving parts"},
    {"key": "backend", "agent": "claude", "focus": "Consistency guarantees, race conditions, and failure modes"}
  ],
  "synthesizer": {"participant": "arch"}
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
  `awaiting_reply`, `max_rounds`, `synthesized`, or `converged`. Injects a durable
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
separated by clear horizontal dividers in chronological order—with rich
terminal Markdown rendering (headings, inline formatting, lists, checklists,
tables, blockquotes, code blocks) and embedded ```` ```mermaid ```` diagram
rendering (`flowchart`, `sequenceDiagram`, `stateDiagram`, `classDiagram`,
`erDiagram`). Press `J`/`K` to jump between messages, `Space`/`z` or left-click
a message card to collapse or expand its body, and `Enter` to open any
message's full Markdown document immediately.

You can also press `c` inside a team view to open **Discussions** for a
round-by-round stance matrix, and press `Enter` on a specific discussion for
its focused **Discussion Chatroom** (`Space`/`z`/click to fold individual
cards, `J`/`K` card navigation, `f` Full/Compact, `s` compiled summary, `p`
editor, `G` live tail, `R` retry).
