package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestTopicHelpShowsOnlyTheRequestedLevel(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		want  []string
		avoid string
	}{
		{[]string{"delegate"}, []string{"approved plan", "agenta call delegate", "agenta help delegate --field"}, "Wait up to"},
		{[]string{"collaborate"}, []string{"review.start", "task.handoff", "artifact.publish", "session.register", "question.status", "budget.set", "integration.policy"}, "Application launch options"},
		{[]string{"plan"}, []string{"agenta call plan.prepare", "plan.approve", "tasks/<key>.md"}, "Queue a team message"},
		{[]string{"discuss"}, []string{"agenta call discuss.start", "stance", "debate", "synthesizer", "R2+ open topics", "discussion.synthesized", "discuss.continue"}, "Queue a team message"},
		{[]string{"discuss.start", "--field", "mode"}, []string{"parallel", "sequential", "debate"}, "approved plan"},
		{[]string{"team"}, []string{"agenta call delegate", "depends_on", "agenta help collect"}, "Application launch options"},
		{[]string{"receive"}, []string{"agenta call receive", "plan_ref"}, "A replacement SHA"},
		{[]string{"collect"}, []string{"agenta call collect", "ack"}, "Stop the local daemon"},
		{[]string{"integrate"}, []string{"agenta call integrate", "task.rebase_conflict"}, "Mandatory host settings"},
		{[]string{"worker"}, []string{"agenta call receive", "complete", "omit stance", "result.prepare"}, "A replacement SHA"},
		{[]string{"delegate", "--field", "agent"}, []string{"Worker backend.", "agy"}, "approved plan"},
	} {
		t.Run(strings.Join(tc.args, "/"), func(t *testing.T) {
			var out bytes.Buffer
			if err := runHelp(tc.args, &out); err != nil {
				t.Fatal(err)
			}
			for _, word := range tc.want {
				if !strings.Contains(out.String(), word) {
					t.Errorf("help output is missing %q: %s", word, &out)
				}
			}
			if strings.Contains(out.String(), tc.avoid) || out.Len() > 1800 {
				t.Fatalf("unexpected help output: %s", &out)
			}
		})
	}
}

func TestTopicHelpRejectsInvalidSelectors(t *testing.T) {
	for _, args := range [][]string{
		{"missing"}, {"team", "--field", "missing"}, {"delegate", "--field"},
		{"delegate", "--field", ""}, {"delegate", "agent"}, {"delegate", "--other", "agent"},
	} {
		var out bytes.Buffer
		if err := runHelp(args, &out); err == nil || out.Len() != 0 {
			t.Errorf("accepted %q: %s, %v", args, &out, err)
		}
	}
}

func TestTopicHelpCompletions(t *testing.T) {
	for _, topic := range []string{"team", "worker", "plan", "discuss", "receive", "collect"} {
		if !slices.Contains(helpWords(nil), topic) {
			t.Errorf("missing help topic %q", topic)
		}
	}
	if !slices.Equal(helpWords([]string{"delegate"}), []string{"--field"}) ||
		!slices.Contains(helpWords([]string{"delegate", "--field"}), "tasks.depends_on") ||
		len(helpWords([]string{"missing"})) != 0 {
		t.Fatal("incorrect field completions")
	}
}
