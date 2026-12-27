# Plan review and delivery

A plan describes the shared goal, decisions, constraints, interfaces and
acceptance criteria for a team. Tasks assign specific changes and checks to
individual workers. The team root can save and review the plan before it knows
the final task breakdown.

## Review a proposal

The CLI, the single MCP tool and the native extensions use the same methods.
For an outline, call `help` with `{"topic":"plan"}`. For one argument, use
`{"topic":"plan.revise","field":"plan_ref"}`.

1. The root prepares a Markdown plan between 1 and 65,536 bytes and submits
   that text to Agenta.
2. Call `plan.create` with `plan`. It returns a draft without creating a queue,
   Git worktree or Rex session. Save the returned `plan_ref`.
3. Show the user the exact revision and wait for their decision. For requested
   changes, use `plan.revise` with the latest `plan_ref` and the full replacement
   Markdown, then show the new draft. A read-only worker can review a draft
   via `delegate` with a short English `title` and the draft `plan_ref`.
4. After the user explicitly agrees, call `plan.approve` with that revision's
   `plan_ref`. The team root records the decision. Workers cannot approve.
5. Give each task a short English title and include the approved `plan_ref`
   in each write batch. See [parallel implementation](usage.md#parallel-implementation).

For example, the root can send this MCP request before assigning any work.

```json
{
  "workspace": "/absolute/path/to/project",
  "method": "plan.create",
  "params": {
    "plan": "# Search\nKeep the current response shape. Add pagination with a stable ordering. Test duplicate timestamps."
  }
}
```

Agenta trusts the root to report the user's decision. It records the root
member and approval time. It has no separate human authentication channel.
If the user already agreed to exact Markdown in the conversation, the root
can submit it as `delegate.plan` with `mode: "write"`. This creates and approves
a new plan in one transaction. For a stored draft, approve its reference so
the original review history stays attached. Inline Markdown on a read task
creates a draft. Supply at most one of `plan` and `plan_ref`.

## Version and task behavior

A stable `plan_id` groups the revisions. A `plan_ref` always selects the same
Markdown. Version one shares its reference with the plan ID. A revision gets
a new reference and retains the same plan ID. Do not substitute the ID for the
current reference.

| Method | Inputs | Effect |
| --- | --- | --- |
| `plan.list` | Optional `after` | Return the latest version of each plan in `plans`. |
| `plan.history` | Any `plan_ref` in the plan, optional `after` | Return `versions` in ascending order, including earlier approvals. |
| `read` | `ref` set to a version reference, `view: "full"` | Retrieve that Markdown in pages. |
| `plan.revise` | Latest `plan_ref`, replacement `plan` | Save a new draft. The current approval remains usable while it is reviewed. |
| `plan.approve` | Latest `plan_ref` | Approve the revision and supersede the previous approval for new batches. |
| `plan.apply` | `task`, newer approved `plan_ref` | The delegating parent moves one unfinished task to the new version. |

List and history return up to 20 entries per page. For paged operations, pass
the response's `cursor` as `after` until the response omits `cursor`. All plan
operations are scoped to the original team. Use the same workspace and session
or MCP thread to resume work after restarting the service.

A queue retains its workers and their sessions. The root supplies the approved
revision again for each write batch. A worker that delegates during a running
task inherits that task's plan by default. This also works for an older
approved revision still pinned to the parent task. A worker cannot approve
new inline Markdown to authorize writes.

Existing queued and running tasks keep their references across approval.
To move work after the user approves a change, call `plan.apply` for each
affected task. This preserves the original Git base and dependency snapshot.
An active worker receives a new assignment at the next delivery opportunity.
An old native reply cannot complete the replacement assignment. Paused,
blocked and failed work still needs `resume` or `retry`. Create follow-up
tasks for completed work. Use `refresh` separately for changed prerequisites.

## Reading and recovery

A worker uses `receive` to get its assignment. When `plan_read_required` is
true, it must call `read` with `view: "full"` and the assigned `plan_ref`,
starting on the first page and following the cursors. Each page contains at
most 4,096 Unicode characters. Previews and skipped pages do not establish
a full read. Progress survives service restarts. A different worker, native
session or plan revision needs its own read. The bus verifies retrieval and
cannot assess whether the worker understood the text.

| Problem | Recovery |
| --- | --- |
| `plan_required` | Review and approve a plan, then retry the write request with its reference. No work was queued. |
| `plan_review_required` | Show the draft to the user and request approval through the team root. |
| `plan_conflict` or `plan_superseded` | Check history and review the current version before retrying. |
| `plan_read_required` | Finish reading all pages, then report the result again. A native stop puts the task in `awaiting_plan` and notifies the parent. The worker can use `complete` or the parent can use `retry` to redeliver with the same Git base. |

The data directory holds private snapshots under
`plans/<team-id>/<plan-id>/vN.md`. Back up these files together with
`bus.sqlite`. Agenta verifies their digests when loading, dispatching and
completing work. Use `plan.revise` to make edits. If a crash left an
uncommitted file at the next version, a retry preserves the stray file with
an `.uncommitted-*` suffix.

Older unversioned references remain readable as version-one drafts. Review
and approve them before using them for writes. For a legacy write task with
no reference, attach an approved plan with `plan.apply` and retry if blocked.
