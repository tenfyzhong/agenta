package bus

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedPlanHandOff(t *testing.T) {
	root, host, db := setup(t)
	body := "# User lookup\n" + strings.Repeat("Use the existing API. ✓\n", 360)
	request := obj{"agent": "codex", "count": 2, "plan": body,
		"tasks": []obj{{"key": "api", "task": "Implement"}, {"key": "tests", "task": "Test"}}}
	retry := root
	retry.r.RequestID = "initial-plan"
	submitted := retry.call("delegate", request)
	ref, _ := submitted["plan_ref"].(string)
	if ref == "" || strings.Contains(asJSON(submitted), "User lookup") {
		t.Fatalf("expected a compact plan reference: %v", submitted)
	}
	if second := retry.call("delegate", request); second["plan_ref"] != ref {
		t.Fatalf("retry created a second snapshot: %v", second)
	}
	team := root.call("read", obj{"ref": "team"})["team"].(string)
	planDir := filepath.Join(filepath.Dir(db), "plans", team)
	path := filepath.Join(planDir, ref, "v1.md")
	if entries, err := os.ReadDir(planDir); err != nil || len(entries) != 1 {
		t.Fatalf("expected one shared plan: %v %v", entries, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != body {
		t.Fatalf("missing or changed snapshot: %v", err)
	}
	for _, name := range []string{filepath.Dir(planDir), planDir, filepath.Dir(path), path} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm()&0077 != 0 {
			t.Fatalf("expected owner-only permissions: %s %v %v", name, info, err)
		}
	}

	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(db, host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	root.b = reopened
	root.tick()
	if len(host.launches) != 2 {
		t.Fatalf("got %d launches", len(host.launches))
	}
	for _, launch := range host.launches {
		worker := root.worker(launch)
		event := worker.take()
		if event["plan_ref"] != ref || strings.Contains(asJSON(event), "User lookup") ||
			!strings.Contains(launch.Prompt, "plan_ref") || strings.Contains(launch.Prompt, "User lookup") {
			t.Fatalf("assignment lost the plan reference or included its body: %v %s", event, launch.Prompt)
		}
		if got := worker.call("read", obj{"ref": launch.Task}); got["plan_ref"] != ref {
			t.Fatalf("task lost its plan reference: %v", got)
		}
		args := obj{"ref": ref, "view": "full"}
		var result strings.Builder
		for {
			page := worker.call("read", args)
			part := page["text"].(string)
			if len([]rune(part)) > 4096 || part == "" || result.Len() > len(body) {
				t.Fatal("invalid plan page")
			}
			result.WriteString(part)
			if page["cursor"] == nil {
				break
			}
			args["after"] = page["cursor"]
		}
		if result.String() != body {
			t.Fatal("worker did not get the original Markdown")
		}
	}
}

func TestPlanReferenceScopeAndIntegrity(t *testing.T) {
	root, host, db := setup(t)
	plain := root.call("delegate", obj{"agent": "pi", "task": "first"})
	root.tick()
	worker := root.worker(host.launches[0])
	if msg := worker.take(); msg["plan_ref"] != nil || plain["plan_ref"] != nil || strings.Contains(host.launches[0].Prompt, "plan_ref") {
		t.Fatal("plan metadata leaked into a plain assignment")
	}
	worker.call("complete", obj{"text": "done"})
	queue := plain["queue"]
	created := root.call("delegate", obj{"queue": queue, "task": "second", "plan": "# Original"})
	ref := created["plan_ref"].(string)
	reuse := obj{"agent": "claude", "task": "review", "plan_ref": ref}
	if again := root.call("delegate", reuse); again["plan_ref"] != ref {
		t.Fatal("plan not reused")
	}
	root.tick()
	if next := worker.call("next", nil); !strings.Contains(asJSON(next), "plan_ref") {
		t.Fatalf("reused worker was not told how to read the plan: %v", next)
	}
	if msg := worker.take(); msg["plan_ref"] != ref {
		t.Fatalf("wrong plan on reused worker: %v", msg)
	}
	other := root
	other.r.Root = "different team"
	other.bad("read", obj{"ref": ref})
	other.bad("delegate", reuse)
	root.bad("delegate", obj{"queue": queue, "task": "third", "plan": "# New", "plan_ref": ref})
	root.bad("delegate", obj{"queue": queue, "task": "third", "plan_ref": "p../../bad"})
	team := root.call("read", obj{"ref": "team"})["team"].(string)
	path := filepath.Join(filepath.Dir(db), "plans", team, ref, "v1.md")
	if err := os.WriteFile(path, []byte("# Tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	worker.bad("read", obj{"ref": ref})
	root.bad("delegate", reuse)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	root.bad("read", obj{"ref": ref})
}

func TestPlanPersistenceFailureDoesNotQueueTasks(t *testing.T) {
	root, host, db := setup(t)
	for _, invalid := range []any{"", "   ", 10, strings.Repeat("x", 65537)} {
		root.bad("delegate", obj{"agent": "pi", "task": "test", "plan": invalid})
	}
	root.bad("delegate", obj{"agent": "pi", "plan": "# Orphan", "tasks": []obj{{"key": "x", "task": "cycle", "depends_on": []string{"x"}}}})
	dir := filepath.Join(filepath.Dir(db), "plans")
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid request wrote a plan: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}
	root.bad("delegate", obj{"agent": "pi", "task": "test", "plan": "# Private"})
	root.tick()
	team := root.call("read", obj{"ref": "team"})
	if len(host.launches) != 0 || len(team["members"].([]any)) != 1 || team["tasks"] != nil {
		t.Fatalf("unsaved plan partially queued a team: %v", team)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("wrote files outside the data directory: %v, %v", entries, err)
	}
}
