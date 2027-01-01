# Coordinate queued tasks

Update an owned task while it is waiting or paused. Read the task first to
obtain its `scheduling_revision`, then pass it as `expected_revision`.
The response's `revision` is the new scheduling revision. Higher priorities
run first among ready tasks.

```sh
agenta call read '{"ref":"<task-id>"}'
agenta call task.update '{
  "task": "<task-id>",
  "expected_revision": 0,
  "depends_on": ["<prerequisite-id>"],
  "priority": 10,
  "queue": "<owned-queue>"
}'
```

Omit any field to keep its value. Use an empty array to clear `depends_on`,
`artifact_inputs`, or `write_paths`. A destination queue must already belong
to the delegating parent and allow the same access mode. Tasks with a pinned
worker, a reserved reviewer, or a pending continuation keep their queue.
A handoff checkpoint also pins its dependencies. If a task already has an
assignment, finish or stop it using the normal execution controls.
The complete graph must remain acyclic across both kinds of dependencies.

## Start downstream work from an intermediate artifact

When delegating a batch, specify `tasks[].artifact_inputs` as a list of
`{task,key}` pairs. The task member accepts a key from the same batch or an
existing task ID in the same team. Use task IDs when adding these inputs
with `task.update`. The scheduler starts a consumer as soon as all its
artifacts and ordinary prerequisites are available. An ordinary `depends_on`
continues to wait for the task result and any required write integration.

```sh
agenta call delegate '{
  "agent": "codex",
  "count": 2,
  "tasks": [
    {"key": "api", "title": "Design API", "task": "Publish contract before completing the API design."},
    {"key": "client", "title": "Evaluate API Client", "task": "Analyze the client design against the contract.", "artifact_inputs": [{"task": "api", "key": "contract"}]}
  ]
}'
```

The producer receives its assignment, reads the required plan and publishes
its Markdown checkpoint. The Markdown can describe an interface, include a
test sample, or reference other agreed material.

```sh
agenta call artifact.publish '{
  "delivery": "<assignment-message-id>",
  "input_revision": 0,
  "key": "contract",
  "text": "The list endpoint accepts a cursor and returns next_cursor."
}'
```

Use the assignment's `input_revision` on first receipt and read the task
again after an input refresh. Artifact publication requires the matching
current delivery and input revision. Each key has a history of immutable
references. Identical content reuses its current reference. Consumers
receive the reference and file path in the assignment context. Use
`agenta call read '{"ref":"<artifact-ref>","view":"full"}'` to retrieve
the verified document.

Publishing changed content holds tasks using the earlier reference and
marks their derived artifacts stale. The owner can inspect the new version
and call `refresh` when all inputs are available. A plan replacement,
cancellation, or retry also invalidates the relevant publications.
Previously published versions stay readable by reference. Publication
requires neither task completion nor access to its worker's worktree.
Git changes still follow the approved plan, independent review and
integration controls.

## Review possible write conflicts before editing

Set `tasks[].write_paths` for parallel write tasks, or update paths while a
task is queued. Use exact repository-relative paths. Declaring a directory
covers all paths below it. Paths are compared case sensitively by component.
If unordered unfinished writes declare the same path or nested paths,
Agenta returns overlap information and sends `task.overlap` notices to
their task owners.

Use the notice to discuss ownership or order the tasks with an ordinary
dependency. Artifact dependencies can run concurrently and still generate
warnings when paths overlap. Values describe intended edits. Worktrees and
Git integration continue to isolate changes and report actual conflicts.
