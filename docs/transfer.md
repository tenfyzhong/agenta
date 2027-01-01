# Task handoffs and discussion decisions

Agenta can assign an existing task to another worker while preserving its title,
plan, dependencies, acceptance requirements, and audit history. Create a
checkpoint after recording current progress and any work the replacement still
needs to verify.

```sh
agenta call task.checkpoint '{
  "task": "<task-id>",
  "execution": "<current-execution-id>",
  "summary": "Updated the API parser and covered empty input.",
  "verification": "Parser unit tests passed.",
  "outstanding": ["Check the integration fixture."]
}'
```

The assigned worker or its delegating parent can save a checkpoint. Read the
task to find its current execution. Provide its latest checkpoint when choosing
the replacement from the delegating conversation.

```sh
agenta call task.handoff '{
  "task": "<task-id>",
  "checkpoint_ref": "<checkpoint-ref>",
  "agent": "agy"
}'
```

The replacement receives a new delivery on the same task and reads the
checkpoint as part of its required context. A submitted previous execution
cannot complete the task. Use the recorded checkpoint reference to inspect
earlier progress.

On writes, Agenta saves the visible working-tree content, including non-ignored
untracked files, against the original base in the repository. The previous
checkout retains its original Git index and files and remains available for
inspection. The replacement starts from the saved snapshot in a separate
worktree. Amend the snapshot with `git commit --amend --reset-author -s` or make
one signed-off commit above the original base when the snapshot has no changes.
Every replacement candidate goes through the original approvals and independent
review policy. Capture a fresh checkpoint when the original worker has made
more progress.

The checkpoint pins the replacement's input versions through preparation.
If an input changes, the delegating parent must inspect the update and call
`refresh` before the replacement can continue. A report or artifact update
can refresh the inputs while keeping the Git base of an unintegrated
handoff. If a prerequisite's Git commit changes before integration, keep the
checkpoint for reference and redelegate from the updated base. Once the
handoff finishes, `read` retains `handoff_ref` with `handoff_active: false`.
A later refresh uses the normal integration and checkout synchronization
rules.

The original provider, model or CLI session can differ from the replacement.
The original task mode carries forward. A read worker remains read-only. Resolve
task holds, peer waits, unresolved merge operations and nested writes before
transferring the affected execution. Work already submitted to integration must
finish its existing integration procedure.

## Reference a discussion decision during planning

Conclude the discussion with your decision text, a specific proposal ref, or
both. The reference can point to a completed turn, the current completed
synthesis, or the currently bound plan. List open questions separately.

```sh
agenta call discuss.conclude '{
  "discussion": "<discussion-id>",
  "decision": "Use stable cursor pagination.",
  "proposal_ref": "<optional-proposal-ref>",
  "unresolved": ["Choose the default page size."]
}'
agenta call plan.prepare '{"from_discussion":"<discussion-id>"}'
```

Agenta copies the immutable conclusion into `sources/reference/` with its
original summary ref and checks that the draft copy is intact when publishing.
The plan's metadata exposes `discussion_summary_ref`. Add the original user
request under `sources/` and define the applicable task checks before running
`plan.create` or `plan.revise`. Plan approval remains an explicit step after
the exact plan has been reviewed.
