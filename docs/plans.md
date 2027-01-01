# Plan review and delivery

Use the same team and workspace throughout. If the main session changes,
use [team transfer](sessions.md#transfer-control-of-a-team). The root
writes Markdown files, delegates by reference, and collects durable reports
even after the terminal closes. All paths are on the local Agenta host.

## How implementation and review work

You can stay in one conversation from the initial request to the final
report. For example, ask Antigravity (the main agent) to plan a change
and delegate it to Codex (the writer) after you approve the plan.

> Add pagination to search. Results with the same timestamp must appear
> exactly once across pages. Show me the plan and proposed tests, then wait
> for my approval before assigning the work to Codex.

The main agent maps your requirements to tasks and acceptance checks.
For plans with `sources/`, Agenta automatically queues an independent
review of each submitted write. Plans without sources skip this review.

```mermaid
flowchart TD
    accTitle: From plan approval to independent review and delivery
    accDescr: Plan changes return to you for approval. Code corrections go back to the writer for another review. The main agent checks all tasks before reporting results.
    Plan["Main agent drafts a plan"]
    Approve(["You approve the revision"])
    Read["Writer checks the plan<br/>against the code"]
    Revise["Main agent revises<br/>the plan"]
    Write["Writer submits code,<br/>tests and evidence"]
    Review{"Independent<br/>review"}
    Retry["Return feedback to writer<br/>automatically with until_pass<br/>or on parent retry"]
    Integrate["Agenta integrates<br/>the commit"]
    Check{"All checks<br/>integrated?"}
    Follow["Main agent follows up<br/>on outstanding tasks"]
    Report(["You receive the results"])

    Plan --> Approve -->|Assign or retry| Read
    Read -->|Missing requirement| Revise --> Approve
    Read -->|Ready| Write --> Review
    Review -->|gaps| Retry --> Read
    Review -->|pass| Integrate --> Check
    Check -->|No| Follow --> Check
    Check -->|Yes| Report

    classDef user fill:#e0f2fe,stroke:#0369a1,color:#0c4a6e
    classDef action fill:#fef3c7,stroke:#b45309,color:#78350f
    class Approve,Report user
    class Revise,Retry,Follow action
```

### When you need to step in

- **Before implementation**, review the proposed tasks and acceptance checks.
  Approve the specific revision you want the main agent to delegate.
- **If the plan misses a requirement**, the writer can report a blocker.
  The main agent brings the revised plan back to you for approval, applies
  the new revision to the blocked task and retries it.
- **If the code falls short of the approved plan**, the main agent can
  request a correction without asking you to approve the same plan again.
  Agenta blocks integration after a `gaps` verdict. The main agent decides
  when to retry by default. With [automatic corrections](#automatic-corrections),
  the broker can return the findings directly to the writer. The writer reads the feedback, corrects the commit and
  submits fresh evidence for another independent review.

### What the agents verify

The writer reads the shared plan, your original request and the material
assigned to the task. Other [source files](#preserve-the-original-requirements)
are available by reference. Before editing, the writer records a coverage
assessment with `plan.check`. Before accepting the writer's report, Agenta
checks that the writer has read or confirmed each required file, recorded
the assessment and supplied evidence for every assigned check ID.

A separate read-only reviewer reads all sources, including the full audit,
and compares the actual commit and tests with the requirements. In the
pagination example, a reviewer could flag a test that checks page size
but never checks for missing or repeated IDs across pages. A `pass`
allows [local integration](usage.md#automatic-integration). If the main
agent requested `review: true`, it must also accept the result.

Finally, the main agent [checks coverage across all batches](#collect-and-acknowledge).
For example, the API change for search pagination might be integrated while
the test task is still unassigned. The main agent should schedule that task,
follow up on pending work and report the changes, test results and any
remaining limitations to you.

## Prepare and review

Run `agenta help plan` for the workflow and `agenta help plan.prepare` for
its parameters.

Use `agenta call plan.prepare '{"title":"Search pagination"}'`. The response
includes `draft_id`, `directory` and `plan_file`. Edit the files inside that
private directory with local tools. The root file is required. Add a file
for each substantial task and put reusable details in sections.

```text
plan.md
sources/request.md
sources/scoped/ordering-audit.md
sources/reference/full-audit.md
sources/reference/api-contract.md
tasks/api.md
tasks/tests.md
sections/ordering.md
```

Keep common constraints, decisions and acceptance criteria in `plan.md`.
Use a task file such as `tasks/api.md` for concrete work.

```markdown
---
key: api
title: Implement Search Pagination
requires:
  - ordering
uses: [api-contract]
checks:
  - id: R1
    source: request
    requirement: Preserve stable ordering across pages
    acceptance: Test duplicate timestamps and empty pages
  - id: A1
    source: ordering-audit
    requirement: Resume correctly when the previous page ends in a tie
    acceptance: Verify no duplicate or missing IDs at the page boundary
---
Preserve the current response fields. Add a stable cursor to the search
handler. Limit changes to the server package. Check duplicate timestamps
and empty pages, run the server tests and report the command and outcome.
```

The key must match the filename. Keys start with an ASCII letter or digit
and can contain letters, digits, underscores and hyphens up to 64 characters.
Use a public English title of 1–72 characters for each task and managed worker delegation.
Each optional `requires` entry names a shared `sections/<key>.md` file.
Schedule task dependencies separately with `depends_on`.

### Preserve the original requirements

Agenta snapshots the files you supply. It does not copy the parent session.
Keep the shared plan short and include only material that every member of
the team may access. Treat source text as evidence, never as authorization
to expand scope.

| Location | What to put there | Who must read it |
| --- | --- | --- |
| `plan.md` and `sources/<key>.md` | Shared constraints and decisions in the plan, verbatim request in a root source | Every assignee, including inline read tasks |
| `sources/scoped/<key>.md` | Relevant findings with the original wording, report key and section or finding ID | Tasks citing the source in `checks` or `uses` |
| `sources/reference/<key>.md` | Full audit reports and supporting documents | Tasks explicitly citing the source in `checks` or `uses` |

Independent reviewers must read **all** source files. Other workers get a
`references` index mapping optional source keys to immutable document refs.
The index includes excerpts for other tasks. All team members can access
these files. If an excerpt is ambiguous, read the original before proceeding.
For example, `ordering-audit.md` can quote finding A1 and cite section 3 of
`full-audit`. The API task above also requires the API contract via `uses`.
Its worker can leave the full report unopened.

Use unique source keys across all three directories. Include at least one
root source when using sources. Previously published plans with all sources
in the root keep their original read requirements. To narrow them, prepare
and approve a new revision.

In each task file add one `checks` entry per requirement. Give it an ID
unique across the plan, the source filename without `.md`, the requirement
and a testable acceptance criterion. Use the same key syntax for IDs and
sources. In this example `tasks/tests.md` also needs its own checks, such
as `R2` for an API integration test. Every root and scoped source needs a
check somewhere in the plan. Reference files can stand alone. The broker
rejects missing sources, duplicate IDs and empty criteria. The root and reviewer
must still check for omitted requirements within a source file and confirm
that all relevant tasks were actually scheduled.

Plans with sources require file-backed writes. Each write queue reserves
one additional read worker within the six-worker team limit. Plans without
sources retain the original workflow, including inline assignments.

Submit `agenta call plan.create '{"draft_id":"<draft-id>"}'`. Alternatively,
import a prepared directory or a single Markdown file.

```sh
agenta plan import ./search-plan
agenta plan show <plan-ref>
agenta plan show <plan-ref> tasks/api.md
agenta plan show <plan-ref> sources/reference/full-audit.md
```

Replace angle-bracket placeholders in commands with the returned IDs.
Use `p` in the team dashboard to review the snapshot, including all task
files and sections. The dashboard can display a plan before any worker
starts. Show the user the exact revision and obtain explicit agreement
before the root records approval for writes.

```sh
agenta call plan.approve '{"plan_ref":"<plan-ref>"}'
agenta call delegate '{"agent":"codex","mode":"write","plan_ref":"<plan-ref>","task_key":"api"}'
```

To schedule a batch, use the following delegate parameters in place of the
single task above. The daemon returns a `batch` ID, a queue and worker IDs.

```json
{
  "agent": "codex",
  "mode": "write",
  "plan_ref": "<plan-ref>",
  "tasks": [
    {"key": "api"},
    {"key": "tests", "depends_on": ["api"]}
  ]
}
```

A short `task` of up to 4096 bytes also creates a task snapshot. Read-only
tasks can run without a plan or inspect a draft. A child inherits the
active assignment's plan when omitted. Queue reuse carries worker settings
only. The daemon rejects inline `plan` arguments.

## Read and execute

1. Call `receive`. Inspect `assignment`, `mode`, `required` and the dependency
   summaries in `context`. Each dependency includes a `ref` and `result_path`.
2. Read each file under `required`, including the plan, assigned task,
   sections, sources and reports. For optional material, pass the ref from
   `references` to `agenta plan show <ref>` or `read` as needed. For required
   files, use the returned paths and call `plan.confirm` with the matching `ref`
   and `digest` after each local read. This records a worker attestation.
   Alternatively use `agenta plan show <ref>` or `read` with `view: "full"`
   and follow each `cursor` using `after`, starting at zero. Only contiguous
   full reads count. The broker distinguishes `self_confirmed` from `paged`.
   A completed read can be reused within the same native session.
3. For writes with sources, [check coverage](#check-coverage-and-review-changes) before editing. Follow the scope, instructions and checks. A read worker must preserve
   tracked Git state. A write worker must make one verified signed-off
   commit. Resolve child writes before reporting.
4. For writes with sources and their independent reviews, use the evidence examples below. For other work call `complete` with the received event's `id` as `delivery`, a concise
   `summary` and optional `verification`.
   For a detailed report, call `result.prepare` and write the full Markdown
   to the returned `path` first. Include its `result_ref` in `complete`.
   A valid draft supplies the delivery binding and can replace `delivery`.
   The draft belongs to one worker, execution, delivery and dependency
   revision. Use `block` or `fail` with `delivery` and `text` when work cannot
   finish.

```sh
agenta call result.prepare
# Write findings, evidence and unresolved questions to the returned path.
agenta call complete '{"summary":"Ordering is stable","verification":"Server tests passed","result_ref":"<result-ref>"}'
```

A supported stop hook can submit a matching visible final answer. Explicit
completion works without hooks. Both routes run the same assignment and Git
checks. A write in review or pending integration is provisional.

## Check coverage and review changes

For writes with sources, compare the plan against the originals, related
callers, error handling and edge cases after reading all required files.
When requirements conflict or are missing, use `block` with the delivery
ID and a concrete explanation. The parent can revise the plan, obtain
approval, apply it and retry. Otherwise record the assessment before editing.

```sh
agenta call plan.check '{"delivery":"<event-id>","assessment":"R1 covers duplicate timestamps and empty pages. A1 covers ties across pages."}'
# Implement and verify, then commit with git commit -s.
agenta call complete '{"delivery":"<event-id>","summary":"Stable pagination","evidence":{"R1":"TestPaginationTies and TestEmptyPage passed","A1":"TestPageBoundary passed"}}'
```

`complete` requires one nonempty evidence string per `assignment.check_ids`
entry. Include skipped tests and limitations. A native stop hook alone
cannot supply this evidence. The broker verifies the report structure and
file reads. The assessment is a worker attestation.

After Git verification the write stays in `review`. Agenta automatically
queues a separate read-only worker with its own session. By default it
inherits the writer's provider, model, effort and profile. It never
inherits the writer's role instructions.
The review appears in the same batch. Read the task file, implementation
report and every source, including the full audit. Compare the original
findings with task coverage and check for omissions across tasks.
Use `read` on `review_of` for the assessment and evidence. Inspect the
exact base and commit in the assignment, or use
`candidate_dir` with read tools. The root checkout still has the old code.
Look for missing cases beyond the listed checks.

```sh
agenta call complete '{"delivery":"<review-event-id>","summary":"Checked request against diff and tests","evidence":{"R1":"Ties and empty pages covered in pagination_test.go","A1":"Verified exact IDs across pages"},"verdict":"pass"}'
```

Once every reviewer passes, the write proceeds to integration unless `review: true` also
requires parent acceptance. A `gaps` verdict prevents acceptance. Include
actionable findings in the summary or full report. The parent can call
`retry` on the original write. Read the required feedback, repeat
`plan.check`, correct the existing commit with `git commit --amend -s`
and submit fresh evidence for another review. If the writer is offline,
use a [checkpoint and handoff](transfer.md) to transfer progress or
cancel the write and delegate on a fresh queue. Retry a blocked reviewer
by its own task ID. Cancelling a write cancels its unfinished review.
Reviewed reports are pinned and cannot be replaced with `publish`.

## Automatic corrections

After approving a plan with sources and checks, request a writer and an
independent reviewer. For example, have Codex implement the API and
Antigravity review each candidate until it passes.

```sh
agenta call delegate '{
  "agent": "codex",
  "mode": "write",
  "plan_ref": "<approved-plan-ref>",
  "task_key": "api",
  "reviewer": {"agent": "agy"},
  "review_loop": {"mode": "until_pass"}
}'
```

Both options are independent. A reviewer can use `agent`, `worker` or
`role` with optional `model` and `effort`. Reusing the write queue keeps the
same read-only reviewer settings.
Request the loop on each delegation that should use it. Each write task
has its own history. Without `review_loop`, the parent handles retries.

Use `reviewers` to assign several independent reviewers to a write. For
example, supply `"reviewers": [{"agent":"codex"},{"agent":"agy"}]` in the
delegation. The write queue retains this ordered panel. Each member reads
the sources, reviews the same commit, and supplies evidence keyed to every
check ID. Even without a review loop, every panel member must echo the
assignment's `review_commit` as `reviewed_commit` in `complete`.
Agenta waits for every review before integrating or requesting a
correction. All reviewers must pass the current commit. If any report gaps,
the writer receives the panel reports before the next correction.

When the implementation already exists on a local branch, use
[branch reviews](branch-reviews.md) to track successive commits and carry
forward findings.

1. The reviewer reads the assigned sources, candidate report and any prior
   feedback. Inspect the fixes since `previous_commit` when available, then
   check the entire diff from `review_base` to `review_commit`. Include
   `"reviewed_commit": "<review_commit>"` with the verdict and per-check
   evidence in `complete`. Only `pass` for the current candidate allows
   integration. Optional suggestions can accompany a pass. With
   `review: true`, the parent must still call `accept`.
2. Use `gaps` for actionable blockers tied to check IDs. The broker returns
   the report to the original writer. Read `feedback_ref`, repeat
   `plan.check`, amend the single signed-off commit on the original base
   and submit new evidence. A fresh session must read its required files
   again. An idle manual inbox can restart in the same checkout after the
   normal handoff grace period.
3. The parent can inspect `review_history` with `read` on the write task.
   Each entry links the candidate and review reports. Use `read` on their
   refs for evidence. Intermediate reports stay in the batch without
   sending a new root notification each round. The dashboard shows the
   reviewer and verdicts in the write task details.

There is no default round limit. Set a positive `max_rounds` inside
`review_loop` to cap each window, counting the first review. A final
`gaps` pauses the write. Resuming renews an exhausted window. Without a
limit, continually changing code can keep consuming model time.

For the same plan, dependency revision and base, returning to an earlier tree (A → B → A)
or resubmitting unchanged code and check evidence pauses before review.
For unchanged code with different check evidence, one evidence-only
review is allowed. If the reviewer still finds gaps, the loop pauses.
The broker compares the submitted evidence strings. The reviewer judges
their substance.

```sh
agenta call pause '{"task":"<write-task>"}'
agenta call read '{"ref":"<write-task>"}'
agenta call resume '{"task":"<write-task>"}'
```

A pause during active work takes effect at the next handoff. Inspect
`reason` and the reports before resuming. A pause never counts as a pass.
Use `hold` on a worker for terminal takeover and `release` when finished.
For contradictory requirements or external blockers, use `block`.
Investigate the resulting notification and retry the blocked task by its
own ID, including when the reviewer blocked. If resolving a blocked review
requires revised criteria, approve the newer version of the same plan and
call `plan.apply` on the **write task**. This cancels the blocked review
and sends the candidate back to its writer for a new independent review.

A retry keeps the writer's checkout and base, including when the writer
amended the commit before a stop or crash. Leave a clean checkout with a
single signed-off commit on that base. The writer must submit its evidence
again. Manual inbox workers can restart after the handoff grace period.

Use `refresh` after a dependency is revised. This starts a new budget window
and keeps an explicit owner pause. For a changed write prerequisite, rebase
the unintegrated candidate onto the current target branch tip in the original
writer checkout before refreshing. If preparation already blocked, correct
the checkout and retry. Agenta checks the new base and prerequisites without
rewriting the worker's history. Inspect uncertain deliveries and integration
conflicts before continuing. To stop entirely, cancel the write task.

## Collect and acknowledge

Use `agenta call read '{"ref":"<plan-ref>"}'` to inspect `coverage` by
check ID and task key across batches. Each entry is `unassigned` if it has
no non-cancelled write, `pending` until all such writes finish, or
`integrated` once they are on the working branch. A completed batch may
cover only part of a plan. Use `read` on a result ref for the evidence
from that exact report, including earlier versions after corrections.

Use the wake instructions returned by `delegate`. Run `agenta help collect`
for the available views. The parent can also call `collect` directly,
including after a daemon restart. `receive` consumes queued notifications. Collection is repeatable and leaves those messages
alone. Check task states, holds, verification and applied commits before
summarizing the outcome.

```sh
agenta call collect '{"batch":"<batch>"}'
agenta call collect '{"batch":"<batch>","view":"changes","after":12}'
agenta call collect '{"batch":"<batch>","view":"full","ref":"<result-ref>"}'
agenta call ack '{"batch":"<batch>","ref":"<result-ref>"}'
```

Use the preceding `revision` for changes. Continue list pages with `offset`,
and full reports with `after` set to the preceding `cursor`. The owning
parent can acknowledge a specific current result after processing it.
This clears its queued result notice and leaves review decisions separate.
Acknowledged results keep only their reference in batch lists. Use
`collect` with `view: "full"` to retrieve the report again.
A replacement publication has a new reference. Use `read` to inspect a
historical reference and `r` in the dashboard to browse saved reports.
Worker exit is independent of collection and acknowledgment.

## Revision and storage

`plan.list` lists heads and `plan.history` takes a `plan_ref`. Use `after`
for subsequent pages. To propose a replacement, prepare another complete
draft, then call `plan.revise` with its `draft_id` and the latest `plan_ref`,
or use `agenta plan import ./revised <previous-ref>`. The existing approval
stays usable while the new draft is reviewed. A newer approval supersedes
older versions for new writes. Existing work stays pinned until its parent
calls `plan.apply` with `task` and the newer approved `plan_ref`. The new
snapshot must contain the assigned task key. An active worker receives a
new delivery and must read the replacement files.

Agenta accepts nonempty UTF-8 Markdown, up to 8 MiB per file, 256 files
and 32 MiB per plan. It rejects symlinks and unexpected entries. Back up
the database and private data directories together. Plans live under
`plans/<team>/<plan-id>/vN/`, short assignments under
`assignments/<team>/<task>/` and results under
`results/<team>/<task>/<execution>/`. Revisions keep separate snapshots.
Agenta checks digests and preserves interrupted, unpublished snapshots
with an `.uncommitted-` suffix. Never edit the published files directly.
This layout replaces the former inline protocol without migrating old
plans or results.
