# Questions during an assignment

Team members can ask each other for information while they work. A short
question or note uses `send` and `receive`. Use a paused question when
the current assignment needs the answer before it can proceed.

## Pause and resume

A worker calls `receive` to claim its assignment, then sends a question with
the received delivery ID. The assignment ID and execution come from that
delivery. The question can go to a peer in the same team. Use
`kind: "decision"` to ask your delegating parent.

```sh
agenta call send '{
  "to": "<peer-member-id>",
  "text": "What is the pagination response schema?",
  "pause": {"delivery": "<current-assignment-delivery-id>", "timeout_seconds": 300}
}'
```

End the turn after sending. The task stays in `waiting_reply` and keeps its
workspace and input versions. When a reply comes in, Agenta waits for the
previous turn to end before issuing a new delivery for the same task and
execution. Call `receive` again and read `reply_ref` in full before continuing.
Attempting to complete the original delivery after pausing fails.

```sh
agenta call question.status '{"ref":"<question-message-id>"}'
agenta call send '{"reply_to":"<question-message-id>","text":"Use the attached v2 schema."}'
```

The status shows whether the question is queued, received and awaiting an
answer, answered, resumed, expired or cancelled. The `delivery_mode` field
describes how to reach the peer. If it is `deferred`, open that worker's native
terminal and ask it to run `agenta call receive`. Busy workers can pick up
questions between pieces of work. Providers that accept automatic deliveries
can continue the assignment in their existing session. For agy and Claude
Code, Agenta can relaunch an idle read continuation with the same native
session after confirming the old pane closed. Uncommitted writes stay in
their pane. Ask the worker to receive the continuation there.

When a pause would create a wait cycle, the sender receives
`cycle_detected` and continues its current assignment. Agenta sends one
`task.reply_required` notice to the task owner per execution. A timeout
defaults to five minutes and can be set from 1 to 86400 seconds.
The delegating parent receives one
`task.reply_required` notice after the deadline. The parent can supply
the missing answer or cancel the assignment. Agenta retains late replies
in the thread for inspection.

```sh
agenta call question.resolve '{"ref":"<question-message-id>","text":"Use version 2."}'
```

## Get a worker unstuck

When Rex repeatedly reports that a managed pane needs input, Agenta sends
one `worker.needs_input` notice for that episode. The notice identifies the
worker, task and pane. Open the original terminal to review the prompt.
The provider controls the authorization prompt.

When you finish using the terminal, hand the confirmed idle session back
to Agenta from the delegating parent or the dashboard.

```sh
agenta call handback '{"agent":"<worker-member-id>"}'
```

Handback also works from a worker's idle terminal with no `agent` argument.
Held workers and taken-over workers need explicit action to resume. Agenta
rejects handback while a turn or offered delivery is still active. Check
for drafts and pending input in the original terminal before returning
control. Use the ordinary `receive` command for a manual inbox check.
