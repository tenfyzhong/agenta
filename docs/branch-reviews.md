# Review an existing branch

Use a branch review when you or the main agent already implemented the changes
on a local branch. Agenta assigns read-only review tasks to native CLI sessions.
Each round has a batch and an immutable candidate. The main agent receives each
reviewer's report and can submit a new commit after addressing the findings.

The branch must be checked out with a clean index and worktree. Provide full
commit SHAs for the current HEAD and a distinct base commit that is its
ancestor. The base remains fixed throughout the review. A candidate can span
multiple commits. Supply the same acceptance criteria to every reviewer and use
the optional focus to assign a specialty. You can also provide a current
`plan_ref` so the reviewers receive the plan and its sources.

```sh
agenta call review.start '{
  "title": "Review Export Changes",
  "base": "<base-sha>",
  "head": "<head-sha>",
  "criteria": "Verify pagination and compatibility with existing clients.",
  "reviewers": [
    {"key": "correctness", "agent": "codex", "focus": "Check edge cases and errors"},
    {"key": "compatibility", "agent": "agy", "focus": "Check consumers"}
  ]
}'
```

Follow the returned `wake_mode` and `next`. Use `receive` to get each report and
`review.status` for the combined verdict, the reviewer's result references, and
previous candidates. `passed` is true only when every reviewer passed the same
candidate and the original branch still points to that commit with a clean
checkout. The history preserves passed and failed verdicts even when a newer
candidate makes them inapplicable.

```sh
agenta call review.status '{"review":"<review-id>"}'
agenta call review.submit '{"review":"<review-id>","head":"<new-head-sha>"}'
```

The next round uses the same reviewer queues and carries each reviewer's
previous result, previously reviewed commit, and unresolved findings. Live
workers can continue in the same CLI conversation. For agy and Claude Code a
safe resume uses the native conversation ID. If a pane is unavailable,
Agenta preserves the review history and provides the same inputs to the
next worker turn.

Reviewers report with `complete`, the current `delivery`, the
`reviewed_commit` from the assignment, and a verdict of `pass` or `gaps`.
`findings` maps stable keys to blocking defects. Use `gaps` while any
remain open. For each carried finding, keep its key in `findings` or
provide evidence in `resolved_findings`. A reviewer should compare the
full base-to-head diff and inspect the changes since `previous_commit`.

If a worker needs assistance, inspect its pane and retry the affected task.
Submitting a new candidate cancels unfinished tasks from the previous round.
Close the review once you are satisfied with the final report or want to
withdraw the remaining work. Reports remain available.

```sh
agenta call review.close '{"review":"<review-id>"}'
```

Branch reviews only assess the submitted branch. Use the managed
[implementation and review workflow](plans.md#automatic-corrections) when
Agenta should also assign the implementation and integrate the verified result.
