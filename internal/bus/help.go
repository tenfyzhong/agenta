package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

type helpTopic struct {
	summary  string
	fields   map[string]string
	example  json.RawMessage
	guidance []string
	guide    bool
}

var helpTopics = map[string]helpTopic{
	"collaborate": {
		guide:   true,
		summary: "Choose a collaboration workflow. Use agenta help METHOD for fields and limits.",
		guidance: []string{
			"Review existing commits with review.start, review.submit, review.status and review.close. For managed writes, choose reviewers and review_loop on delegate.",
			"Connect existing sessions with session.register, session.list, session.connect and session.accept. Use session.send to chat. Transfer control with team.transfer and team.claim.",
			"Set pause on a question with send. Inspect question.status and use question.resolve or reply. Use handback after manual intervention.",
			"Save progress with task.checkpoint before task.handoff. Use task.update to change queued dependencies, priorities, queues or write paths. Share intermediate inputs with artifact.publish.",
			"Select a decision in discuss.conclude. Import it with plan.prepare from_discussion and obtain plan approval.",
			"Use budget.set and budget.status to limit assignments, reported spend or time. Report measured counters with usage.report or complete.usage. Enable combined tests with integration.policy and attest the candidate with integration.verify.",
		},
	},
	"help": {
		summary: "Discover a guide, a callable method, or one field.",
		fields: map[string]string{
			"topic": "Guide or method name. Omit to list topics.",
			"field": "Field name within the topic. Use dotted names for nested fields.",
		},
	},
	"roles.list": {
		summary: "List roles for this workspace with their ordered worker choices. The first is the default. Use workers.list for details.",
		fields:  map[string]string{"after": "Optional cursor from the previous roles.list page."},
	},
	"workers.list": {
		summary: "List named workers, CLI capabilities, model, effort and profile defaults. Empty values inherit native settings. No sessions are started.",
		fields:  map[string]string{"after": "Optional cursor from the previous workers.list page."},
	},
	"delegate": {
		summary: "Choose role, worker or agent, or reuse a queue. Supply task_key with plan_ref, a short task, or tasks. Collect by the returned batch. Write tasks need an approved plan and rebase automatically onto the root working branch. See agenta help plan.",
		fields: map[string]string{
			"agent":            "Worker backend. One of codex, claude, agy, omp, pi, or opencode.",
			"task":             "Short instruction up to 4096 bytes. For longer work use task_key.",
			"title":            "Short public English summary of the implementation, required for managed workers. Use 1 to 72 ASCII characters starting with a letter or digit. Shown in Rex and used for the worker worktree.",
			"team_title":       "On first delegation the root should summarize the team's goal for the dashboard and new Rex session label in one public line of up to 120 characters. The first supplied title is kept.",
			"session_title":    "Original conversation title, in its original language. Optional root-only fallback when the host does not expose it.",
			"tasks.title":      "Public English summary for this entry. Same rules as title. Required for each task delegated by a managed worker.",
			"tasks":            "An array of 1 to 128 tasks with distinct keys.",
			"tasks.key":        "An identifier unique within this submitted task list.",
			"tasks.task":       "Short instructions. Omit to load tasks/<key>.md from plan_ref.",
			"tasks.depends_on": "Prerequisite keys from this submission or IDs of existing tasks.",
			"tasks.priority":   "Higher integers give ready tasks priority. Defaults to 0.",
			"task_key":         "Select tasks/<key>.md from plan_ref. Omit task and tasks.",
			"plan_ref":         "Reference to a specific plan revision in the same team. Each new write batch needs the current approved revision. Child delegations inherit the active task's pinned revision when plan_ref is omitted.",
			"count":            "Number of workers to start, from 1 to 6. Defaults to 1. Omit when reusing a queue.",
			"mode":             "read (default) uses a read workspace. write requires an approved plan. Agenta automatically rebases verified commits onto the root working branch after review. Resolve task.rebase_conflict events before expecting task.result.",
			"role":             "Choose a template from roles.list. The first worker is the default. With an explicit agent an unknown role remains a display label.",
			"worker":           "Named preset from workers.list. With a role, select one of its candidates. No automatic fallback.",
			"model":            "Optional model ID override for a new queue. Uses the worker setting or native default when omitted.",
			"effort":           "Optional reasoning effort override for a new queue. See workers.list for the CLI's accepted levels.",
			"reviewer":         "Optional read-only reviewer for writes with sources. Choose agent, worker or role, with optional model and effort. Fixed per write queue.",
			"reviewers":        "Optional ordered panel of up to five read-only reviewers for writes with sources. Use reviewer or reviewers. All must pass the current candidate.",
			"review_loop":      "For writes with sources use {\"mode\":\"until_pass\"} to return gaps automatically. Optional positive max_rounds limits a window. Inspect review_history on the write and resume after pauses. Omit for manual retry.",
			"review":           "Boolean. Require parent acceptance as well as any automatic independent review.",
			"queue":            "Reuse a queue you own. Omit count. Any specified worker, agent, role, model, effort and mode must match the original queue.",
		},
		example: json.RawMessage(`{"agent":"codex","team_title":"CLI usability","title":"Review CLI Output","task":"Review the CLI output"}`),
	},
	"plan": {
		guide:   true,
		summary: "Use plan.prepare, write Markdown, then pass draft_id to plan.create. Show the user that revision and record explicit approval with plan.approve. Delegate writes with plan_ref. Use plan.revise for updates, plan.apply for unfinished work, plan.list and plan.history for lookup.",
		guidance: []string{
			"Keep plan.md concise. Include Objective, Background, Design Decisions, Constraints, Interfaces, Task Breakdown and Acceptance Criteria.",
			"Start tasks/<key>.md with YAML key, title and optional requires for sections/<key>.md. Follow with steps, boundaries and verification.",
			"Save the verbatim request in sources/<key>.md for everyone, excerpts citing report keys and finding IDs in sources/scoped/<key>.md and full audits or supporting material in sources/reference/<key>.md. Use unique keys. Never dump the session.",
			"Map each requirement in task YAML, e.g. checks: [{id: R1, source: request, requirement: Stable order, acceptance: Test ties}]. Use plan-wide unique IDs. Cover every task and every global or scoped source.",
			"Tasks must read global files, check sources and any extra keys in uses: [contract]. Other sources appear in references for on-demand reads.",
			"Writes with sources require plan.check before coding and evidence per ID in complete. Reserve one of six worker slots per independent reviewer on each write queue. Each reviewer must read all sources and pass the same candidate before integration.",
		},
		example: json.RawMessage(`{"method":"plan.prepare","params":{"title":"Implement CLI help"}}`),
	},
	"team": {
		guide:   true,
		summary: "Send related tasks together with agenta call delegate. Use count to choose parallel workers. A task with depends_on waits for its prerequisites.",
		guidance: []string{
			"Give each task a key and scope. For write tasks use agenta help plan. Supply plan_ref and omit tasks[].task when using tasks/<key>.md.",
			"Save the returned batch and follow wake_mode and next without polling. On wake run agenta call receive, then see agenta help collect.",
		},
		example: json.RawMessage(`{"method":"delegate","params":{"agent":"agy","count":2,"team_title":"Review CLI rollout","tasks":[{"key":"help","title":"Inspect Help","task":"Check CLI help"},{"key":"docs","title":"Verify Docs","task":"Compare the docs against the help findings","depends_on":["help"]}]}}`),
	},
	"discuss": {
		guide:   true,
		summary: "Run a broker-orchestrated multi-round proposal discussion with 1 to 6 read-only participants (1v1 or multi-agent, optionally bound to a plan_ref) across all providers.",
		guidance: []string{
			"Start with agenta call discuss.start supplying title, topic (or plan_ref), participants (1 to 6 with contrasting focuses), mode (recommend debate for 2+ agents: R1 parallel proposals, R2+ sequential cross-examination), max_rounds, and optional synthesizer arbiter.",
			"Workers and the discussion dashboard stay open until discuss.conclude/cancel. Reply via discuss.continue on the same discussion ID to challenge weak assumptions and keep the same session/tab.",
			"1v1 pauses in awaiting_reply with discussion.turn_ready while round < max_rounds; push back with discuss.continue or close with discuss.conclude.",
			"Multi-agent turns submit stance in complete (R1: propose/agree/concerns/object; R2+: agree/revise/concerns/object). Unanimous agree (or sequential speaker-0 revise + subsequent agree) converges (R2+ open topics, R1+ with plan_ref); final round funnels to lock-in or <=2 options; optional synthesizer arbitrates unresolved max_rounds into discussion.synthesized.",
			"Inspect summaries with read (ref dc..., view full), steer with discuss.continue, or close with discuss.conclude / discuss.cancel.",
		},
		example: json.RawMessage(`{"method":"discuss.start","params":{"title":"Cache Design Debate","topic":"Compare write-through vs event-driven cache invalidation.","mode":"debate","max_rounds":3,"participants":[{"key":"arch","agent":"codex","focus":"Simplicity and minimal state"},{"key":"backend","agent":"claude","focus":"Failure modes, races, and consistency"}]}}`),
	},
	"discuss.start": {
		summary: "Start a multi-round read-only proposal discussion with 1 to 6 participants (1v1 or multi-agent). Only the team root can start a discussion.",
		fields: map[string]string{
			"title":               "Required public English summary (1 to 72 ASCII characters starting with a letter or digit).",
			"team_title":          "Optional single-line team goal (up to 120 characters) when starting a new team.",
			"session_title":       "Optional original conversation title fallback.",
			"topic":               "Discussion brief/question (1 to 32768 bytes). Required when plan_ref is omitted; optional framing when plan_ref is supplied.",
			"plan_ref":            "Optional draft or approved plan_ref in the same team for participants to critique and debate.",
			"mode":                "debate (recommended for 2+ agents: Round 1 parallel independent proposals, Round 2+ sequential cross-examination), parallel (default: concurrent every round), or sequential (in order every round).",
			"max_rounds":          "Maximum rounds (default 3). Range 1 to 6 for 1v1 or plan_ref discussions, or 2 to 6 for multi-agent open topics.",
			"participants":        "Array of 1 to 6 participant objects within the six-worker team limit.",
			"participants.key":    "Unique participant key (letters, digits, underscores, hyphens; 1 to 64 chars).",
			"participants.agent":  "Provider backend (codex, claude, agy, omp, pi, opencode), or use role/worker templates.",
			"participants.role":   "Optional role template from roles.list.",
			"participants.worker": "Optional named worker from workers.list.",
			"participants.model":  "Optional model override.",
			"participants.effort": "Optional effort override.",
			"participants.focus":  "Optional perspective or focus instructions for this discussion (up to 2048 bytes).",
			"synthesizer":         "Optional read-only arbiter for 2+ participants when max_rounds ends without unanimity. Set {\"participant\":\"<key>\"} to reuse a participant (0 extra slots) or supply agent/worker/role/model/effort/focus for a dedicated arbiter.",
		},
		example: json.RawMessage(`{"title":"Cache Invalidation Debate","topic":"Should we use write-through or event-driven invalidation?","participants":[{"key":"arch","agent":"codex"},{"key":"backend","agent":"claude"}]}`),
	},
	"discuss.continue": {
		summary: "Inject root/user steering guidance (and optional updated plan_ref) into an awaiting_reply, converged, synthesized or max_rounds discussion to run additional rounds.",
		fields: map[string]string{
			"discussion": "Discussion ID (dc...) in awaiting_reply, max_rounds, synthesized or converged state.",
			"guidance":   "Steering note, decision or follow-up questions (1 to 32768 bytes).",
			"rounds":     "Additional rounds to run, from 1 to 3 (default keeps existing budget for awaiting_reply or adds 2 rounds; max 12 total).",
			"plan_ref":   "Optional revised plan_ref in the same team for subsequent rounds.",
		},
		example: json.RawMessage(`{"discussion":"dc...","guidance":"Target single-host local daemon only. Converge on storage format.","rounds":2}`),
	},
	"discuss.conclude": {
		summary: "Conclude an active, blocked, max_rounds or converged discussion early, cancelling unfinished turns and compiling a final summary.",
		fields:  map[string]string{"discussion": "Discussion ID (dc...)."},
		example: json.RawMessage(`{"discussion":"dc..."}`),
	},
	"discuss.cancel": {
		summary: "Cancel an unfinished discussion and all its unfinished turns.",
		fields:  map[string]string{"discussion": "Discussion ID (dc...)."},
		example: json.RawMessage(`{"discussion":"dc..."}`),
	},
	"discuss.list": {
		summary: "List discussions in the current team.",
		fields:  map[string]string{"after": "Optional cursor from the previous discuss.list page."},
	},
	"worker": {
		guide:   true,
		summary: "Run agenta call receive in the managed worker. Use the agenta tool as the CLI bridge in clients with restricted shell access.",
		guidance: []string{
			"Follow task.assign and role_instructions within the assigned mode. Follow each cursor for mandatory files under required. Alternatively read each required file locally in full and submit its ref and digest with plan.confirm. Look up optional references by key and read their ref as needed.",
			"For writes with sources, check missing requirements, conflicts, callers and failure paths. Report gaps with block or run plan.check with delivery and assessment before coding. Include evidence for each check ID in complete. Independent reviewers also give a verdict and echo review_commit as reviewed_commit when present.",
			"Verify the work. For substantial reports reserve a file with result.prepare and pass its result_ref to complete. Report blockers with block or fail.",
			"For proposal discussion turns, read every required file (topic, plan and previous rounds), critically cross-examine peer proposals instead of relaying them, and include stance (R1: propose/agree/concerns/object; R2+: agree/revise/concerns/object) in complete. For arbiter synthesis turns, omit stance.",
			"Pass the received event id as delivery with complete, block, or fail. Keep that ID with the work it identifies.",
			"Include measured usage in complete.usage or usage.report when available. Omit unknown counters.",
		},
		example: json.RawMessage(`{"method":"receive","params":{}}`),
	},
	"plan.create": {
		summary: "Save a draft Markdown plan and return its plan_id and immutable plan_ref. Only the team root can create a plan. Review it with the user before delegating write tasks.",
		fields: map[string]string{
			"draft_id": planMarkdownHelp,
		},
		example: json.RawMessage(examplePlanParams),
	},
	"plan.revise": {
		summary: "Save a new draft revision under the same plan_id. Existing assignments keep their plan_ref.",
		fields: map[string]string{
			"plan_ref": "Reference to the latest revision. Only the team root may revise a plan.",
			"draft_id": planMarkdownHelp,
		},
	},
	"plan.approve": {
		summary: "Record explicit user approval of the latest draft so write tasks can use it. Approval supersedes the previous approved revision for new work. Existing tasks stay pinned to their revisions.",
		fields: map[string]string{
			"plan_ref": "Reference to the latest draft. Only the team root may record approval after showing that exact revision and receiving explicit approval from the user.",
		},
	},
	"plan.list": {
		summary: "List plans in the current team and the status of their latest revisions.",
		fields: map[string]string{
			"after": "Optional cursor from the preceding plan.list call.",
		},
	},
	"plan.history": {
		summary: "List immutable references and approval status for each revision of a plan.",
		fields: map[string]string{
			"plan_ref": "Reference to a plan revision in the same team.",
			"after":    "Optional cursor from the preceding plan.history call.",
		},
	},
	"plan.apply": {
		summary: "Switch an unfinished task to a newer approved revision. A running worker receives a new assignment and reads the updated plan before completing the task.",
		fields: map[string]string{
			"task":     "ID of an unfinished task. Only its delegating parent may change the assigned revision.",
			"plan_ref": "Reference to a newer approved revision of the same plan.",
		},
	},
	"send": {
		summary: "Queue a team message or reply. A queued message is awaiting delivery. After a worker exits, delegate to its queue to start a new session.",
		fields: map[string]string{
			"to":       "Recipient member ID. A reply uses the original sender and a decision request uses your parent.",
			"text":     "Message body, from 1 to 65536 bytes.",
			"task":     "Optional task ID for a new message. A reply stays with the original task.",
			"kind":     "question (default), note, or decision. A decision request goes to your parent.",
			"reply_to": "The received message ID. A reply keeps the original thread.",
		},
		example: json.RawMessage(`{"reply_to":"m123","text":"Use the existing field name."}`),
	},
	"receive": {
		summary: "Read and acknowledge queued events. Follow role_instructions on task.assign within mode and plan limits. If plan_read_required, read every required file including plan_ref with view full and follow each cursor before starting, or read each path locally then call plan.confirm. Otherwise reuse the revision already read in this session. Optional references map source keys to refs for on-demand reads.",
		fields: map[string]string{
			"wait_ms":  "Wait up to this many milliseconds if no events match. Range 0 to 30000. Defaults to 0.",
			"task":     "Return events for this task ID.",
			"from":     "Return events from this member ID.",
			"type":     "Match an exact event type such as task.assign, task.review, task.result, task.rebase_conflict, task.integration_blocked or message.reply.",
			"reply_to": "Return replies to this message ID.",
			"after":    "Return events after this nonnegative cursor. Use the cursor returned by receive.",
			"limit":    "Maximum events per call, from 1 to 50. Defaults to 10.",
		},
		example: json.RawMessage(`{"wait_ms":2000}`),
	},
	"read": {
		summary: "Inspect the team, a member, a task, a discussion, a thread, a message, a result, or a shared plan. Read a plan_ref without view full to see coverage by check ID.",
		fields: map[string]string{
			"ref":   "Required. Use team, self, or a member, task, discussion (dc...), result, thread, message, or plan revision reference (plan_ref).",
			"view":  "Use threads with a task ID for its discussion threads, or full with a discussion, plan or result reference to read the text. Follow each cursor using after until the full text is read.",
			"after": "Continue with the nonnegative cursor returned by the preceding read.",
		},
		example: json.RawMessage(`{"ref":"team"}`),
	},
	"pause":   taskHelp("Pause a queued task or pause an until_pass write at its next handoff."),
	"resume":  taskHelp("Resume a paused task or review loop. Renew an exhausted review window."),
	"cancel":  taskHelp("Cancel a delegated task. An active worker receives a cancellation notice."),
	"retry":   taskHelp("After a gaps verdict, retry the implementation task to correct and re-review the commit. Return blocked or failed work to the queue. After an uncertain launch or Codex queue delivery, check the terminal and retry only if the worker did not start the task. For awaiting_result, awaiting_plan or awaiting_children, redeliver to the same worker without changing its Git base once child writes are resolved; for awaiting_result or awaiting_plan on a manual-inbox discussion turn or an unclaimed native first launch, requeue a fresh execution and recycle the idle pane when safe."),
	"accept":  taskHelp("Accept a reviewed result. Accepted writes wait for automatic integration."),
	"refresh": taskHelp("Refresh a task's dependency context."),
	"publish": {
		summary: "Publish a task result revision.",
		fields: map[string]string{
			"task":   "Task ID.",
			"text":   "Result summary and verification evidence.",
			"commit": "A replacement SHA must already be reachable from the original working branch. Omit to keep the recorded commit.",
		},
	},
	"integrate": {
		example: json.RawMessage(`{"task":"t..."}`),
		summary: "On task.rebase_conflict, reconcile both changes in conflict.dir, verify and stage only conflict.files. Call integrate once per batch. Agenta continues the rebase. For other blocks, fix the reported problem first.",
		fields: map[string]string{
			"task":   "Use a root agent’s integration_blocked task ID to continue the batch without rerunning workers.",
			"commit": "Optional original worker SHA. Replacement commits are not accepted.",
		},
	},
	"plan.prepare":   {summary: "Create a private draft directory with plan.md, tasks/, sources/ and sections/. Write files locally and pass draft_id to plan.create or plan.revise.", fields: map[string]string{"title": "Optional short plan title."}},
	"plan.check":     {summary: "After required reads, compare the source requirements with the plan and code before implementing. Use block for missing or conflicting requirements.", fields: map[string]string{"delivery": "Current received task.assign ID.", "assessment": "Summarize coverage, caller impact and edge cases in 1–2048 bytes."}, example: json.RawMessage(`{"delivery":"m...","assessment":"R1 covers both API paths and ties."}`)},
	"plan.confirm":   {summary: "Attest to a local full read of an assigned file. Broker-paged reads are tracked independently.", fields: map[string]string{"ref": "Required document reference.", "digest": "Exact digest from required."}},
	"result.prepare": {summary: "Reserve a private result.md for the active execution. Write the report to path before complete."},
	"complete": {
		summary: "Report after reading all required files, verifying work and resolving child writes. For long reports use result.prepare first.",
		fields: map[string]string{
			"summary":         "Required short conclusion up to 2048 bytes.",
			"evidence":        "For writes with sources and independent reviews, supply a JSON object mapping each assignment.check_ids entry to specific checks, outcomes and limitations (1–1024 bytes each).",
			"reviewed_commit": "Required for reviewer panels, until_pass loops and branch reviews. Echo the exact review_commit from the assignment.",
			"verdict":         "Only for independent reviews: pass or gaps. Report uncovered requirements and skipped checks.",
			"stance":          "Only for proposal discussion turns: propose, agree, concerns, or object in Round 1; agree, revise, concerns, or object in Round 2+. Use revise whenever proposing a modified or unified design; agree only when endorsing an already-proposed design as-is.",
			"result_ref":      "Optional result.prepare reference bound to the current delivery.",
			"verification":    "Checks performed and outcomes, up to 1024 bytes.",
			"delivery":        reportDeliveryHelp + " A valid result_ref can supply this binding.",
		},
	},
	"collect": {example: json.RawMessage(`{"batch":"b..."}`), summary: "Read a repeatable batch snapshot. Only the delegating parent may collect. Use ack after processing each result.", fields: map[string]string{"batch": "From delegate or receive.", "view": "summary (default), changes since a revision, or full for a result ref.", "after": "Previous revision for changes or cursor for full.", "offset": "Next offset for list pages.", "ref": "Current result reference for full."}},
	"ack":     {summary: "Record processing independently from receive and review. On agy and claude, automatic exit can cancel your still-queued questions for this task sent during the assignment. Use hold first if you need a separate answer.", fields: map[string]string{"batch": "Owned batch.", "ref": "Current result ref."}},
	"block":   workerReportHelp("Report an obstacle to the active task."),
	"fail":    workerReportHelp("Report the active task as failed."),
	"hold":    {summary: "Suspend automatic deliveries and keep the worker open after completion.", fields: map[string]string{"agent": "An owned worker ID. Defaults to yourself for workers."}},
	"release": {summary: "Lift an explicit hold. Use handback to return control after a manual turn.", fields: map[string]string{"agent": "An owned worker ID. Defaults to yourself for workers."}},
}

const planMarkdownHelp = "Private Markdown draft ID from plan.prepare. Limit 8 MiB per file, 32 MiB total."
const examplePlanParams = `{"draft_id":"d..."}`
const reportDeliveryHelp = "Current delivery message ID from receive or the delivery prompt. This field is required after the first delivery and for workers carried over from older daemons."

func taskHelp(summary string) helpTopic {
	return helpTopic{summary: summary, fields: map[string]string{"task": "Task ID."}}
}

func workerReportHelp(summary string) helpTopic {
	return helpTopic{
		summary: summary,
		fields:  map[string]string{"text": "Report text for the active task.", "delivery": reportDeliveryHelp},
	}
}

// PublicMethods lists documented calls without opening a broker.
func PublicMethods() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(helpTopics)), func(name string) bool {
		return helpTopics[name].guide
	})
}

// HelpResponse holds only the selected level of command help.
type HelpResponse struct {
	Topics      []string        `json:"topics,omitempty"`
	Usage       string          `json:"usage,omitempty"`
	Topic       string          `json:"topic,omitempty"`
	Summary     string          `json:"summary,omitempty"`
	Fields      []string        `json:"fields,omitempty"`
	Field       string          `json:"field,omitempty"`
	Description string          `json:"description,omitempty"`
	Example     json.RawMessage `json:"example,omitempty"`
	Guidance    []string        `json:"guidance,omitempty"`
}

// Help describes the selected guide, public method or field without a broker.
func Help(raw json.RawMessage) (HelpResponse, error) {
	var params map[string]*string
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &params); err != nil || params == nil {
			return HelpResponse{}, errors.New("help params must be an object with string topic and field values")
		}
	}
	var topicName, field string
	for key, value := range params {
		if value == nil {
			return HelpResponse{}, fmt.Errorf("help field %q must be a string", key)
		}
		switch key {
		case "topic":
			topicName = *value
		case "field":
			field = *value
		default:
			return HelpResponse{}, fmt.Errorf("unknown help parameter %q", key)
		}
	}
	return LookupHelp(topicName, field)
}

// LookupHelp describes one named topic or one of its fields.
func LookupHelp(topicName, field string) (HelpResponse, error) {
	if topicName == "" {
		if field != "" {
			return HelpResponse{}, errors.New("help field requires a topic")
		}
		return HelpResponse{
			Topics: slices.Sorted(maps.Keys(helpTopics)),
			Usage:  "Pass topic to list its fields. Add field to read one field.",
		}, nil
	}
	topic, ok := helpTopics[topicName]
	if !ok {
		return HelpResponse{}, fmt.Errorf("unknown help topic %q", topicName)
	}
	if field != "" {
		description, ok := topic.fields[field]
		if !ok {
			return HelpResponse{}, fmt.Errorf("unknown field %q for help topic %q", field, topicName)
		}
		return HelpResponse{Topic: topicName, Field: field, Description: description}, nil
	}
	return HelpResponse{
		Topic: topicName, Summary: topic.summary, Fields: slices.Sorted(maps.Keys(topic.fields)),
		Example: topic.example, Guidance: topic.guidance,
	}, nil
}
