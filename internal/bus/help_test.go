package bus

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func decodeHelp(t *testing.T, params string, dst any) []byte {
	t.Helper()
	reply, err := Help(json.RawMessage(params))
	if err != nil {
		t.Fatalf("help %s: %v", params, err)
	}
	raw, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestHelpIndexIsCompactAndOmitsInternalMethods(t *testing.T) {
	var reply struct {
		Topics []string
		Usage  string
	}
	raw := decodeHelp(t, `{}`, &reply)
	// Keep per-topic overhead fixed as the catalog grows. The index carries
	// names only. No method descriptions or examples belong on this path.
	if len(raw) > 112+len(strings.Join(reply.Topics, ""))+3*len(reply.Topics) || len(raw) > 1024 || reply.Usage == "" {
		t.Fatalf("unexpected help index: %s", raw)
	}
	for _, name := range []string{"help", "delegate", "discuss", "discuss.start", "discuss.continue", "discuss.conclude", "discuss.cancel", "discuss.list", "roles.list", "workers.list", "send", "receive", "read", "complete", "integrate", "release", "team", "worker", "plan", "plan.create", "plan.revise", "plan.approve", "plan.list", "plan.history", "plan.apply"} {
		if !slices.Contains(reply.Topics, name) {
			t.Errorf("help index is missing %q", name)
		}
	}
	for _, name := range []string{"collaborate", "review.start", "handback", "task.update", "task.handoff", "question.status", "artifact.publish", "session.list", "integration.verify", "budget.set"} {
		if !slices.Contains(reply.Topics, name) {
			t.Errorf("missing collaboration topic %q", name)
		}
	}
	for _, name := range []string{"event", "next", "offline"} {
		if slices.Contains(reply.Topics, name) {
			t.Errorf("help index exposed internal method %q", name)
		}
	}
}

func TestHelpTopicListsFieldsAndExample(t *testing.T) {
	var reply struct {
		Topic   string
		Summary string
		Fields  []string
		Example json.RawMessage
	}
	raw := decodeHelp(t, `{"topic":"delegate"}`, &reply)
	if reply.Topic != "delegate" || !strings.Contains(reply.Summary, "approved plan") || len(raw) > 800 {
		t.Fatalf("unexpected topic response: %s", raw)
	}
	for _, name := range []string{"agent", "worker", "model", "effort", "task", "title", "team_title", "session_title", "tasks", "tasks.title", "tasks.depends_on", "count", "mode", "role", "review", "queue", "task_key", "plan_ref"} {
		if !slices.Contains(reply.Fields, name) {
			t.Errorf("delegate topic is missing %q", name)
		}
	}
	var example struct {
		Agent string
		Task  string
	}
	if err := json.Unmarshal(reply.Example, &example); err != nil || example.Agent == "" || example.Task == "" {
		t.Fatalf("invalid delegate example: %s, %v", reply.Example, err)
	}
}

func TestHelpFieldReturnsOnlyRequestedDetails(t *testing.T) {
	for _, tc := range []struct {
		topic string
		field string
		want  []string
	}{
		{"delegate", "role", []string{"roles.list", "label"}},
		{"delegate", "reviewer", []string{"read-only", "agent"}},
		{"delegate", "review_loop", []string{"until_pass", "max_rounds", "resume"}},
		{"complete", "reviewed_commit", []string{"review_commit"}},
		{"delegate", "team_title", []string{"root", "120", "dashboard"}},
		{"delegate", "worker", []string{"workers.list", "role"}},
		{"delegate", "model", []string{"override"}},
		{"delegate", "effort", []string{"override"}},
		{"delegate", "queue", []string{"worker", "model", "effort"}},
		{"receive", "wait_ms", []string{"30000"}},
		{"receive", "limit", []string{"50"}},
		{"receive", "type", []string{"task.rebase_conflict"}},
		{"delegate", "mode", []string{"rebase"}},
		{"delegate", "tasks.depends_on", []string{"keys"}},
		{"delegate", "mode", []string{"working branch", "automatically"}},
		{"integrate", "task", []string{"integration_blocked", "root"}},
		{"publish", "commit", []string{"reachable"}},
		{"delegate", "task_key", []string{"tasks/", "plan_ref"}},
		{"delegate", "plan_ref", []string{"same team", "approved", "inherit"}},
		{"plan.create", "draft_id", []string{"Markdown", "plan.prepare"}},
		{"plan.revise", "plan_ref", []string{"latest", "revision", "root"}},
		{"plan.approve", "plan_ref", []string{"latest", "explicit", "user", "root"}},
		{"plan.list", "after", []string{"cursor"}},
		{"plan.history", "plan_ref", []string{"same team"}},
		{"plan.apply", "plan_ref", []string{"approved", "newer", "same plan"}},
		{"plan.apply", "task", []string{"unfinished", "parent"}},
		{"send", "reply_to", []string{"message ID"}},
		{"complete", "delivery", []string{"message ID", "result_ref"}},
		{"block", "delivery", []string{"message ID", "required"}},
		{"fail", "delivery", []string{"message ID", "required"}},
		{"read", "ref", []string{"plan_ref"}},
		{"read", "view", []string{"threads", "full", "plan", "cursor"}},
	} {
		t.Run(tc.topic+"/"+tc.field, func(t *testing.T) {
			var reply map[string]any
			query, _ := json.Marshal(map[string]string{"topic": tc.topic, "field": tc.field})
			raw := decodeHelp(t, string(query), &reply)
			description, _ := reply["description"].(string)
			if len(reply) != 3 || reply["topic"] != tc.topic || reply["field"] != tc.field {
				t.Fatalf("unexpected field response: %s", raw)
			}
			for _, part := range tc.want {
				if !strings.Contains(description, part) {
					t.Errorf("description %q is missing %q", description, part)
				}
			}
		})
	}
}

func TestReceiveHelpDescribesPlanReferences(t *testing.T) {
	var reply struct {
		Summary string
	}
	raw := decodeHelp(t, `{"topic":"receive"}`, &reply)
	for _, part := range []string{"task.assign", "plan_read_required", "plan_ref", "read", "full", "cursor"} {
		if !strings.Contains(reply.Summary, part) {
			t.Errorf("receive help is missing %q: %s", part, raw)
		}
	}
}

func TestPlanHelpDescribesLifecycleAndMarkdown(t *testing.T) {
	var reply struct {
		Summary  string
		Guidance []string
		Example  json.RawMessage
	}
	raw := decodeHelp(t, `{"topic":"plan"}`, &reply)
	for _, part := range []string{"plan.create", "plan.approve", "plan.revise", "plan.list", "plan.history", "plan.apply", "user", "plan_ref"} {
		if !strings.Contains(reply.Summary, part) {
			t.Errorf("plan summary is missing %q: %s", part, raw)
		}
	}
	if !strings.Contains(string(reply.Example), "plan.prepare") {
		t.Errorf("plan help is missing a creation example: %s", raw)
	}
	guidance := strings.Join(reply.Guidance, "\n")
	for _, part := range []string{"Objective", "Background", "Design Decisions", "Constraints", "Interfaces", "Task Breakdown", "Acceptance Criteria"} {
		if !strings.Contains(guidance, part) {
			t.Errorf("plan guidance is missing %q: %s", part, raw)
		}
	}
}

func TestHelpRejectsNonObjectAndUnknownInputs(t *testing.T) {
	for _, raw := range []string{
		`null`, `[]`, `"delegate"`, `{} {}`, `{"topic":null}`, `{"unexpected":"delegate"}`,
		`{"topic":"missing"}`, `{"topic":"delegate","field":"missing"}`, `{"field":"topic"}`,
	} {
		if _, err := Help(json.RawMessage(raw)); err == nil {
			t.Errorf("help %s should fail", raw)
		}
	}
}

func TestPublicMethodsExcludeGuides(t *testing.T) {
	methods := PublicMethods()
	for _, name := range []string{"team", "plan", "worker", "discuss"} {
		if slices.Contains(methods, name) {
			t.Errorf("guide %q appeared in callable methods", name)
		}
	}
	if !slices.Contains(methods, "plan.prepare") || !slices.Contains(methods, "delegate") || !slices.Contains(methods, "discuss.start") {
		t.Fatal("callable methods are missing")
	}
}
