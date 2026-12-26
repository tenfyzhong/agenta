package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

type helpTopic struct {
	summary string
	fields  map[string]string
	example json.RawMessage
}

var helpTopics = map[string]helpTopic{
	"help": {
		summary: "Discover a method or look up one field.",
		fields: map[string]string{
			"topic": "Method name. Omit to list topics.",
			"field": "Field name within the topic. Use dotted names for nested fields.",
		},
	},
	"delegate": {
		summary: "Start or reuse workers. Supply task or tasks.",
		fields: map[string]string{
			"agent":            "Worker backend. One of codex, claude, agy, omp, pi, or opencode.",
			"task":             "A single task description. Cannot be combined with tasks.",
			"tasks":            "An array of 1 to 128 tasks with distinct keys.",
			"tasks.key":        "An identifier unique within this submitted task list.",
			"tasks.task":       "The instructions for this task.",
			"tasks.depends_on": "Prerequisite keys from this submission or IDs of existing tasks.",
			"tasks.priority":   "Higher integers give ready tasks priority. Defaults to 0.",
			"plan":             "Optional nonblank Markdown up to 65536 bytes. Saves one snapshot for all submitted tasks and returns plan_ref. Omit plan_ref when supplying plan.",
			"plan_ref":         "Optional ID of an existing plan in the same team. Reuses that snapshot for all submitted tasks. Omit plan when supplying plan_ref.",
			"count":            "Number of workers to start, from 1 to 6. Defaults to 1. Omit when reusing a queue.",
			"mode":             "read (default) uses a read workspace. write uses an independent Git worktree.",
			"role":             "An optional display label for the workers.",
			"review":           "Boolean. Require explicit acceptance of results.",
			"queue":            "Reuse a queue you own. Omit count and use the existing agent and mode.",
		},
		example: json.RawMessage(`{"agent":"codex","task":"Review the CLI output"}`),
	},
	"send": {
		summary: "Queue a team message or reply. A queued message is awaiting delivery.",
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
		summary: "Read and acknowledge queued events for your session. If task.assign includes plan_ref, fetch that plan with read.",
		fields: map[string]string{
			"wait_ms":  "Wait up to this many milliseconds if no events match. Range 0 to 30000. Defaults to 0.",
			"task":     "Return events for this task ID.",
			"from":     "Return events from this member ID.",
			"type":     "Match an exact event type such as task.assign, task.result, or message.reply.",
			"reply_to": "Return replies to this message ID.",
			"after":    "Return events after this nonnegative cursor. Use the cursor returned by receive.",
			"limit":    "Maximum events per call, from 1 to 50. Defaults to 10.",
		},
		example: json.RawMessage(`{"type":"task.result","wait_ms":2000}`),
	},
	"read": {
		summary: "Inspect the team, a member, a task, a thread, a message, a result, or a shared plan.",
		fields: map[string]string{
			"ref":   "Required. Use team, self, or a member, task, result, thread, message, or plan ID.",
			"view":  "Use threads with a task ID for its discussion, or full with a plan or result ID for a larger text page.",
			"after": "Continue with the nonnegative cursor returned by the preceding read.",
		},
		example: json.RawMessage(`{"ref":"team"}`),
	},
	"pause":   taskHelp("Pause a queued task."),
	"resume":  taskHelp("Return a paused task to the queue."),
	"cancel":  taskHelp("Cancel a delegated task. An active worker receives a cancellation notice."),
	"retry":   taskHelp("Return a blocked or failed task to the queue."),
	"accept":  taskHelp("Accept a task result."),
	"refresh": taskHelp("Refresh a task's dependency context."),
	"publish": {
		summary: "Publish a task result revision.",
		fields: map[string]string{
			"task":   "Task ID.",
			"text":   "Result summary and verification evidence.",
			"commit": "Git commit containing the published changes. Omit to keep the recorded commit.",
		},
	},
	"integrate": {
		summary: "Record a new commit for completed work and keep the existing result text.",
		fields: map[string]string{
			"task":   "ID of the completed task being integrated.",
			"commit": "Git commit that already contains the integrated work.",
		},
	},
	"complete": workerReportHelp("Report the active task as complete or answer the current question."),
	"block":    workerReportHelp("Report an obstacle to the active task."),
	"fail":     workerReportHelp("Report the active task as failed."),
	"hold":     {summary: "Hold automatic deliveries.", fields: map[string]string{"agent": "An owned worker ID. Defaults to yourself for workers."}},
	"release":  {summary: "Resume automatic deliveries.", fields: map[string]string{"agent": "An owned worker ID. Defaults to yourself for workers."}},
}

func taskHelp(summary string) helpTopic {
	return helpTopic{summary: summary, fields: map[string]string{"task": "Task ID."}}
}

func workerReportHelp(summary string) helpTopic {
	return helpTopic{
		summary: summary,
		fields:  map[string]string{"text": "Report text for the active task."},
	}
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
	return reply, nil
}
