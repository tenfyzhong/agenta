package bus

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tenfyzhong/agenta/internal/workspace"
)

type gitDAGHost struct {
	fakeHost
	attempts []Launch
}

func (h *gitDAGHost) Prepare(ctx context.Context, l Launch, commits []string) (string, string, error) {
	h.attempts = append(h.attempts, l)
	dir, err := workspace.PrepareNamed(ctx, l.Root, l.Team, l.Member, l.Mode, l.Title)
	if err != nil {
		return "", "", err
	}
	head, err := workspace.Check(ctx, dir, l.Mode, commits)
	return dir, head, err
}

func (*gitDAGHost) Verify(ctx context.Context, dir, mode, base string) (string, error) {
	return workspace.Verify(ctx, dir, mode, base)
}

func gitDAGCommand(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = dir
	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, "GIT_") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in fixture %q: %v: %s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func gitDAGFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func gitDAGCommit(t *testing.T, dir, name, content string) string {
	t.Helper()
	gitDAGFile(t, dir, name, content)
	gitDAGCommand(t, dir, "add", "--", name)
	gitDAGCommand(t, dir, "commit", "-s", "-m", "Update "+name)
	return gitDAGCommand(t, dir, "rev-parse", "HEAD")
}

type gitDAGFixture struct {
	owner        client
	host         *gitDAGHost
	root         string
	base         string
	join         string
	workers      map[string]Launch
	dependencies map[string]string
}

func newGitDAG(t *testing.T) gitDAGFixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	tmp := t.TempDir()
	root, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(root, "repo")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	gitDAGCommand(t, root, "init", "--template=", "-b", "main")
	gitDAGCommand(t, root, "config", "user.name", "Agenta Test")
	gitDAGCommand(t, root, "config", "user.email", "agenta@example.invalid")
	gitDAGCommand(t, root, "config", "commit.gpgsign", "false")
	base := gitDAGCommit(t, root, "base.txt", "original content\n")

	host := &gitDAGHost{}
	b, err := Open(filepath.Join(tmp, "state.db"), host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	owner := client{t, b, Request{Root: "git-dag-owner", Directory: root}}
	delegated := owner.call("delegate", obj{
		"agent": "pi", "count": 2, "mode": "write",
		"plan": "# Independent changes\nWrite the two files independently, then combine the verified commits.",
		"tasks": []obj{
			{"key": "one", "task": "Write one.txt"},
			{"key": "two", "task": "Write two.txt"},
			{"key": "join", "task": "Combine results", "depends_on": []string{"one", "two"}},
		},
	})
	tasks := delegated["tasks"].(map[string]any)
	fixture := gitDAGFixture{
		owner: owner, host: host, root: root, base: base, join: tasks["join"].(string),
		workers: make(map[string]Launch), dependencies: make(map[string]string),
	}
	owner.tick()
	if len(host.launches) != 2 || len(host.attempts) != 2 {
		t.Fatalf("expected two independent worker launches, got %d launches and %d attempts", len(host.launches), len(host.attempts))
	}
	for i, launch := range host.launches {
		if launch.Dir == root || launch.Dir == host.launches[1-i].Dir {
			t.Fatalf("write assignments did not get independent checkouts: %q", launch.Dir)
		}
		if actual := gitDAGCommand(t, launch.Dir, "rev-parse", "HEAD"); actual != base {
			t.Fatalf("initial worker base: got %s, want %s", actual, base)
		}
		worker := owner.worker(launch)
		assignment := worker.take()
		if assignment["type"] != "task.assign" || assignment["task"] != launch.Task {
			t.Fatalf("unexpected worker assignment: %v", assignment)
		}
		readFullPlan(worker, assignment["plan_ref"])
		name := "two.txt"
		if launch.Task == tasks["one"] {
			name = "one.txt"
		}
		sha := gitDAGCommit(t, launch.Dir, name, "assigned change\n")
		fixture.workers[launch.Member] = launch
		fixture.dependencies[launch.Task] = sha
		result := worker.call("complete", obj{"text": "Tested " + name})
		fixture.assertResult(launch.Task, result, sha)
		if i == 0 {
			owner.tick()
			if j := fixture.joinState(); j["state"] != "waiting" || len(host.attempts) != 2 {
				t.Fatalf("join attempted before both tasks completed: %v", j)
			}
		}
	}
	owner.tick()
	if j := fixture.joinState(); j["state"] != "blocked" || !strings.Contains(j["reason"].(string), "not an ancestor") {
		t.Fatalf("join did not block before Git integration: %v", j)
	}
	if len(host.launches) != 2 || len(host.attempts) != 3 {
		t.Fatalf("unexpected launches or attempts after dependency block: %d, %d", len(host.launches), len(host.attempts))
	}
	return fixture
}

func (f gitDAGFixture) joinState() obj {
	return f.owner.call("read", obj{"ref": f.join})
}

func (f gitDAGFixture) assertResult(task string, result obj, sha string) {
	f.owner.t.Helper()
	if result["status"] != "done" {
		f.owner.t.Fatalf("task %s did not finish: %v", task, result)
	}
	got := f.owner.call("read", obj{"ref": result["ref"]})
	if got["commit"] != sha || got["task"] != task {
		f.owner.t.Fatalf("result = %v, want task %s at %s", got, task, sha)
	}
}

func (f gitDAGFixture) integrate() Launch {
	t := f.owner.t
	t.Helper()
	target := f.workers[f.host.attempts[2].Member]
	if got := gitDAGCommand(t, target.Dir, "rev-parse", "HEAD"); got != f.dependencies[target.Task] {
		t.Fatalf("blocked scheduler changed worker HEAD: got %s, want %s", got, f.dependencies[target.Task])
	}
	for task, sha := range f.dependencies {
		if task != target.Task {
			gitDAGCommand(t, target.Dir, "merge", "--no-edit", sha)
		}
	}
	return target
}

func (f gitDAGFixture) retry() {
	f.owner.call("retry", obj{"task": f.join})
	f.owner.tick()
}

func (f gitDAGFixture) assertAssigned(target Launch) client {
	t := f.owner.t
	t.Helper()
	expectedBase := gitDAGCommand(t, target.Dir, "rev-parse", "HEAD")
	if j := f.joinState(); j["state"] != "assigned" || j["worker"] != target.Member || j["base"] != expectedBase {
		t.Fatalf("join did not use the integrated base and original worker: %v", j)
	}
	if len(f.host.launches) != 2 {
		t.Fatalf("join opened a replacement worker: %v", f.host.launches)
	}
	worker := f.owner.worker(target)
	assignment := worker.take()
	if assignment["type"] != "task.assign" || assignment["task"] != f.join {
		t.Fatalf("unexpected join assignment: %v", assignment)
	}
	for _, sha := range f.dependencies {
		gitDAGCommand(t, target.Dir, "merge-base", "--is-ancestor", sha, expectedBase)
		if !strings.Contains(asJSON(assignment["context"]), sha) {
			t.Fatalf("join omitted prerequisite %s: %v", sha, assignment)
		}
	}
	return worker
}

func TestWriteDAGRequiresCleanIntegratedPrerequisites(t *testing.T) {
	f := newGitDAG(t)
	target := f.integrate()
	gitDAGFile(t, target.Dir, "base.txt", "unsaved user edits\n")
	f.retry()
	if j := f.joinState(); j["state"] != "blocked" || !strings.Contains(j["reason"].(string), "uncommitted changes") {
		t.Fatalf("join should stay blocked while its worktree is dirty: %v", j)
	}
	if got, err := os.ReadFile(filepath.Join(target.Dir, "base.txt")); err != nil || string(got) != "unsaved user edits\n" {
		t.Fatalf("integration preflight touched user changes: %q, %v", got, err)
	}
	if paths := gitDAGCommand(t, target.Dir, "diff", "--cached", "--name-only"); paths != "" {
		t.Fatalf("integration preflight staged user changes: %s", paths)
	}

	gitDAGFile(t, target.Dir, "base.txt", "original content\n")
	f.retry()
	worker := f.assertAssigned(target)
	sha := gitDAGCommit(t, target.Dir, "joined.txt", "verified result\n")
	f.assertResult(f.join, worker.call("complete", obj{"text": "Combined and tested both changes"}), sha)
	if main := gitDAGCommand(t, f.root, "rev-parse", "HEAD"); main != f.base {
		t.Fatalf("scheduler changed source main: got %s, want %s", main, f.base)
	}
}

func TestWriteDAGRefreshRetainsEditsAndUsesNewIntegratedBase(t *testing.T) {
	f := newGitDAG(t)
	target := f.integrate()
	f.retry()
	worker := f.assertAssigned(target)
	before := f.joinState()

	var revised Launch
	for member, launch := range f.workers {
		if member != target.Member {
			revised = launch
		}
	}
	sha := gitDAGCommit(t, revised.Dir, "revised.txt", "revised upstream change\n")
	f.owner.call("publish", obj{"task": revised.Task, "text": "Revised prerequisite", "commit": sha})
	held := f.joinState()
	if held["hold"] != true || held["base"] != before["base"] || asJSON(held["context"]) != asJSON(before["context"]) {
		t.Fatalf("upstream revision changed the active snapshot without refresh: before=%v, after=%v", before, held)
	}
	gitDAGFile(t, target.Dir, "base.txt", "preserve this stale draft\n")
	if _, err := worker.run("complete", obj{"text": "An outdated result"}); err == nil || !strings.Contains(err.Error(), "dependency changed") {
		t.Fatalf("stale completion should fail before examining the checkout: %v", err)
	}
	f.owner.bad("refresh", obj{"task": f.join})
	if got, err := os.ReadFile(filepath.Join(target.Dir, "base.txt")); err != nil || string(got) != "preserve this stale draft\n" {
		t.Fatalf("failed refresh altered the draft: %q, %v", got, err)
	}

	gitDAGFile(t, target.Dir, "base.txt", "original content\n")
	f.owner.bad("refresh", obj{"task": f.join})
	if j := f.joinState(); j["hold"] != true {
		t.Fatalf("refresh cleared hold despite missing revised prerequisite: %v", j)
	}

	gitDAGCommand(t, target.Dir, "merge", "--no-edit", sha)
	integrated := gitDAGCommand(t, target.Dir, "rev-parse", "HEAD")
	f.owner.call("refresh", obj{"task": f.join})
	j := f.joinState()
	if j["hold"] != false || j["base"] != integrated || !strings.Contains(asJSON(j["context"]), sha) {
		t.Fatalf("refresh did not adopt the verified integrated base %s and revised prerequisite %s: %v", integrated, sha, j)
	}
	final := gitDAGCommit(t, target.Dir, "joined.txt", "verified revised result\n")
	f.assertResult(f.join, worker.call("complete", obj{"text": "Combined and tested revised changes"}), final)
}
