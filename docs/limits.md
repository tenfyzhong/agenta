# Team budgets and combined verification

The team root controls both policies. Both are optional. Budgets govern
dispatch. Combined verification governs local integration of completed
writes. Each setting persists across daemon restarts and team transfers.

## Limit new assignments

Set one or more thresholds from the team session.

```sh
agenta call budget.set '{"max_assignments":20,"max_cost_micros":5000000,"seconds":3600}'
agenta call budget.status
```

This allows up to 20 assignment deliveries, USD 5 in reported spend,
or one hour from setting the policy, whichever comes first. A retry,
review, resumed assignment or discussion turn counts as a delivery.
Queued deliveries reserve a slot. Withdrawing an unread delivery releases
that slot, so recycling a native pane for the same turn counts only once.
Received assignments still count if the worker later fails or is cancelled.
Omitted limits are disabled. Replacing the policy keeps the team's
cumulative counters. A new duration starts at the time of the change.

When a limit is reached, turns already offered to a native CLI may finish.
An assignment still queued in an existing worker's inbox counts toward the
assignment limit. Time and cost are checked again before the worker can
pick it up, even when a delayed report arrives. New assignments stay
queued and the root gets a `budget.exhausted` event on attempted dispatch.
Existing terminals, replies, reports, and review decisions remain available.
A managed correction loop can pause at the round boundary. Inspect the
reason on the write task and use `resume` after raising the budget.
Use `budget.set` to replace the limits or clear them.

```sh
agenta call budget.set '{"clear":true}'
```

### Observe costs and tokens

A worker can include `usage` on `complete` or send a separate observation
for its own received assignment. The root can record delayed observations
using the same assignment message ID.

```sh
agenta call usage.report '{"delivery":"<assignment-message-id>","input_tokens":820,"output_tokens":115,"cost_micros":1750}'
```

Use nonnegative integer counters. One million cost units equal one US
dollar. Omit unknown fields. Repeating identical numbers is safe. A later
report can fill in a missing field, including `cache_read_tokens`, but
cannot overwrite an earlier measurement. A reported zero counts as known.

`budget.status` returns totals and a `workers` breakdown. Each
`reported_*` sum covers known observations only. Each `missing_*` count
indicates how many deliveries lack that observation. The Dashboard shows
unknown values and partial totals in team and worker details. Native CLIs
do not all expose billing information. Agenta does not estimate spend or
reserve future costs. Delayed reporting and concurrent turns can take
actual spend above the threshold.

## Verify a combined candidate before advancing the branch

By default Agenta fast-forwards the target working branch once all normal
checks and the batch rebase succeed. To require combined tests, enable the
policy **before** a batch starts. Query the setting by omitting parameters.

```sh
agenta call integration.policy '{"require_verification":true}'
agenta call integration.policy
```

1. Let the workers finish and obtain every required review and acceptance.
   Resolve any [rebase conflicts](usage.md#automatic-integration) as usual.
2. Receive `task.integration_blocked`. Check the task's `integration_batch`
   and `verification_gate` with `read`. Wait for a candidate with both
   `head` and `dir`. Other blockers have their own recovery instructions.
3. Inspect the detached worktree at `dir` and confirm that `git rev-parse HEAD`
   matches `head`. Run the project's trusted checks in that directory.
   Agenta never chooses or starts test scripts for this policy.
4. Report once per batch with the exact candidate and test evidence.
   A failure keeps the target unchanged. Inspect the failure, rerun the
   checks or withdraw affected work before proceeding.

```sh
agenta call integration.verify '{
  "batch": "<integration-batch>",
  "head": "<tested-head>",
  "verdict": "pass",
  "evidence": "make check passed in the combined worktree."
}'
```

Use `"verdict":"fail"` and give the failing check and its result when
verification fails. Leave the checkout clean and detached. The original
branch and the tested commit are checked again before publication. If
another commit advances the target, the replayed candidate needs fresh
evidence. Continue receiving events until `task.result` confirms integration.

Changing the policy to `false` affects future batches. It cannot release a
batch already awaiting verification. Retrying `integrate` also preserves the
gate. Cancelling part of a blocked batch invalidates the previous selection
and the remaining commits must be checked together again.
