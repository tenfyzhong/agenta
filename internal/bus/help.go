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
}

var helpTopics = map[string]helpTopic{
	"help": {
		summary: "Discover a method or look up one field.",
		fields: map[string]string{
			"topic": "Method name. Omit to list topics.",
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
		summary: "Choose role, worker or agent, or reuse a queue. Supply task or tasks. Write tasks need an approved plan and rebase automatically onto the root working branch. See help with topic plan.",
		fields: map[string]string{
			"agent":            "Worker backend. One of codex, claude, agy, omp, pi, or opencode.",
			"task":             "A single task description. Cannot be combined with tasks.",
			"title":            "Short public English summary of the implementation, required over MCP and for managed workers. Use 1 to 72 ASCII characters starting with a letter or digit. Shown in Rex and used for the worker worktree.",
			"team_title":       "On first delegation the root should summarize the team's goal for the dashboard and new Rex session label in one public line of up to 120 characters. The first supplied title is kept.",
			"session_title":    "Original conversation title, in its original language. Optional root-only fallback when the host does not expose it.",
			"tasks.title":      "Public English summary for this entry. Same rules as title. Required for each task over MCP and for managed workers.",
			"tasks":            "An array of 1 to 128 tasks with distinct keys.",
			"tasks.key":        "An identifier unique within this submitted task list.",
			"tasks.task":       "The instructions for this task.",
			"tasks.depends_on": "Prerequisite keys from this submission or IDs of existing tasks.",
			"tasks.priority":   "Higher integers give ready tasks priority. Defaults to 0.",
			"plan":             "Supply nonblank Markdown up to 65536 bytes. Saves one revision for all submitted tasks and returns plan_ref. Inline plans are optional drafts for read tasks. For write tasks, only the root may submit inline Markdown after the user explicitly agrees to it. Omit plan_ref when supplying plan.",
			"plan_ref":         "Reference to a specific plan revision in the same team. Each new write batch needs the current approved revision. Child delegations inherit the active task's pinned revision when both plan fields are omitted. Omit plan when supplying plan_ref.",
			"count":            "Number of workers to start, from 1 to 6. Defaults to 1. Omit when reusing a queue.",
			"mode":             "read (default) uses a read workspace. write requires an approved plan. Agenta automatically rebases verified commits onto the root working branch after review. Resolve task.rebase_conflict events before expecting task.result.",
			"role":             "Choose a template from roles.list. The first worker is the default. With an explicit agent an unknown role remains a display label.",
			"worker":           "Named preset from workers.list. With a role, select one of its candidates. No automatic fallback.",
			"model":            "Optional model ID override for a new queue. Uses the worker setting or native default when omitted.",
			"effort":           "Optional reasoning effort override for a new queue. See workers.list for the CLI's accepted levels.",
			"review":           "Boolean. Require explicit acceptance of results.",
			"queue":            "Reuse a queue you own. Omit count. Any specified worker, agent, role, model, effort and mode must match the original queue.",
		},
		example: json.RawMessage(`{"agent":"codex","team_title":"CLI usability","title":"Review CLI Output","task":"Review the CLI output"}`),
	},
	"plan": {
		summary: "Create a draft with plan.create. Show that revision to the user, then record their explicit approval with plan.approve. Reuse the approved plan_ref in each write batch. Use plan.revise to propose an update, plan.apply to move unfinished tasks to the approved revision, plan.list to find plans, or plan.history to see revisions.",
		guidance: []string{
			"Use an Objective section to state the outcome.",
			"Use Background for current behavior and relevant context.",
			"Capture the agreed approach and rationale in Design Decisions.",
			"Record compatibility, conventions, and scope in Constraints.",
			"Define shared APIs, data, and contracts under Interfaces.",
			"Describe responsibilities and dependencies in the Task Breakdown.",
			"Specify expected behavior and verification in Acceptance Criteria.",
		},
		example: json.RawMessage(`{"method":"plan.create","params":` + examplePlanParams + `}`),
	},
	"plan.create": {
		summary: "Save a draft Markdown plan and return its plan_id and immutable plan_ref. Only the team root can create a plan. Review it with the user before delegating write tasks.",
		fields: map[string]string{
			"plan": planMarkdownHelp,
		},
		example: json.RawMessage(examplePlanParams),
	},
	"plan.revise": {
		summary: "Save a new draft revision under the same plan_id. Existing assignments keep their plan_ref.",
		fields: map[string]string{
			"plan_ref": "Reference to the latest revision. Only the team root may revise a plan.",
			"plan":     planMarkdownHelp,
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
		summary: "Read and acknowledge queued events. Follow role_instructions on task.assign within mode and plan limits. If plan_read_required, read its plan_ref with view full and follow each cursor before starting. Otherwise reuse the revision already read in this session.",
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
		summary: "Inspect the team, a member, a task, a thread, a message, a result, or a shared plan.",
		fields: map[string]string{
			"ref":   "Required. Use team, self, or a member, task, result, thread, message, or plan revision reference (plan_ref).",
			"view":  "Use threads with a task ID for its discussion, or full with a plan or result reference to read the text. Follow each cursor using after until the full text is read.",
			"after": "Continue with the nonnegative cursor returned by the preceding read.",
		},
		example: json.RawMessage(`{"ref":"team"}`),
	},
	"pause":   taskHelp("Pause a queued task."),
	"resume":  taskHelp("Return a paused task to the queue."),
	"cancel":  taskHelp("Cancel a delegated task. An active worker receives a cancellation notice."),
	"retry":   taskHelp("Return blocked or failed work to the queue. For awaiting_plan or awaiting_children, redeliver to the same worker without changing its Git base once child writes are resolved."),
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
		summary: "On task.rebase_conflict, reconcile both changes in conflict.dir, verify and stage only conflict.files. Call integrate once per batch. Agenta continues the rebase. For other blocks, fix the reported problem first.",
		fields: map[string]string{
			"task":   "Use a root agent’s integration_blocked task ID to continue the batch without rerunning workers.",
			"commit": "Optional original worker SHA. Replacement commits are not accepted.",
		},
	},
	"complete": workerReportHelp("Report the active task or answer the current question. Wait for child writes and review task.review requests before accepting them. A write is done only after integration. Read the entire assigned plan revision before completing a task. You can reuse a full read of the same revision in this session."),
	"block": {
		summary: "Report an obstacle to the active task.",
		fields:  map[string]string{"text": "Reason for blocking the task.", "delivery": "Optional assignment message ID. Only block this delivery."},
	},
	"fail":    workerReportHelp("Report the active task as failed."),
	"hold":    {summary: "Suspend automatic deliveries and keep the worker open after completion.", fields: map[string]string{"agent": "An owned worker ID. Defaults to yourself for workers."}},
	"release": {summary: "Resume automatic deliveries and automatic exit when idle after completion.", fields: map[string]string{"agent": "An owned worker ID. Defaults to yourself for workers."}},
}

const planMarkdownHelp = "Nonblank Markdown up to 65536 bytes. See help with topic plan for suggested headings."
const examplePlanParams = `{"plan":"# Add CSV export\n\n## Acceptance Criteria\nExport the filtered rows. Cover quoting with a test."}`

func taskHelp(summary string) helpTopic {
	return helpTopic{summary: summary, fields: map[string]string{"task": "Task ID."}}
}

func workerReportHelp(summary string) helpTopic {
	return helpTopic{
		summary: summary,
		fields:  map[string]string{"text": "Report text for the active task."},
	}
}

// PublicMethods lists documented calls without opening a broker.
func PublicMethods() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(helpTopics)), func(name string) bool {
		return name == "plan" // Guide, not a callable method.
	})
}

func help(raw json.RawMessage) (any, error) {
	var params map[string]*string
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &params); err != nil || params == nil {
			return nil, errors.New("help params must be an object with string topic and field values")
		}
	}
	var topicName, field string
	for key, value := range params {
		if value == nil {
			return nil, fmt.Errorf("help field %q must be a string", key)
		}
		switch key {
		case "topic":
			topicName = *value
		case "field":
			field = *value
		default:
			return nil, fmt.Errorf("unknown help parameter %q", key)
		}
	}
	if topicName == "" {
		if field != "" {
			return nil, errors.New("help field requires a topic")
		}
		return map[string]any{
			"topics": slices.Sorted(maps.Keys(helpTopics)),
			"usage":  "Pass topic to list its fields. Add field to read one field.",
		}, nil
	}
	topic, ok := helpTopics[topicName]
	if !ok {
		return nil, fmt.Errorf("unknown help topic %q", topicName)
	}
	if field != "" {
		description, ok := topic.fields[field]
		if !ok {
			return nil, fmt.Errorf("unknown field %q for help topic %q", field, topicName)
		}
		return map[string]string{"topic": topicName, "field": field, "description": description}, nil
	}
	fields := slices.Sorted(maps.Keys(topic.fields))
	if fields == nil {
		fields = []string{}
	}
	reply := map[string]any{"topic": topicName, "summary": topic.summary, "fields": fields}
	if topic.example != nil {
		reply["example"] = topic.example
	}
	if len(topic.guidance) > 0 {
		reply["guidance"] = topic.guidance
	}
	return reply, nil
}
