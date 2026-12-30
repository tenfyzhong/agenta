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
	if l.SyncFrom != "" {
		if err := workspace.SyncWorker(ctx, l.Root, dir, l.SyncBranch, l.SyncFrom, l.SyncTo); err != nil {
			return "", "", err
		}
	}
	head, err := workspace.Check(ctx, dir, l.Mode, commits)
	return dir, head, err
}

func (*gitDAGHost) Verify(ctx context.Context, dir, mode, base string) (string, error) {
	return workspace.Verify(ctx, dir, mode, base)
}

func (*gitDAGHost) Target(ctx context.Context, dir string) (branch, head string, err error) {
	return workspace.WriteTarget(ctx, dir)
}

func (*gitDAGHost) Integrate(ctx context.Context, dir, branch, base string, commits []string) (workspace.Integration, error) {
	return workspace.Rebase(ctx, dir, branch, base, commits)
}

func (*gitDAGHost) Contains(ctx context.Context, dir, branch, base, commit string) error {
	return workspace.Contains(ctx, dir, branch, base, commit)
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
	applied      map[string]string
}

const gitDAGWorkingBranch = "feature/task-dag"

func newGitDAGRepo(t *testing.T) gitDAGFixture {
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
	gitDAGCommand(t, root, "switch", "-c", gitDAGWorkingBranch)

	host := &gitDAGHost{}
	b, err := Open(filepath.Join(tmp, "state.db"), host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	owner := client{t, b, Request{Root: "git-dag-owner", Directory: root}}
	return gitDAGFixture{
		owner: owner, host: host, root: root, base: base,
		workers: make(map[string]Launch), dependencies: make(map[string]string),
	}
}

func newGitDAG(t *testing.T) gitDAGFixture {
	t.Helper()
	fixture := newGitDAGRepo(t)
	owner, host, root, base := fixture.owner, fixture.host, fixture.root, fixture.base
	delegated := owner.call("delegate", obj{
		"agent": "pi", "count": 2, "mode": "write",
		"plan_ref": owner.approved("# Independent changes\nWrite the two files independently, then combine the verified commits."),
		"tasks": []obj{
			{"key": "one", "task": "Write one.txt"},
			{"key": "two", "task": "Write two.txt"},
			{"key": "join", "task": "Combine results", "depends_on": []string{"one", "two"}},
		},
	})
	tasks := delegated["tasks"].(map[string]any)
	fixture.join = tasks["join"].(string)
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
		fixture.complete(worker, launch.Task, assignment["id"], "Tested "+name)
		if i == 0 {
			owner.tick()
			if j := fixture.joinState(); j["state"] != "waiting" || len(host.attempts) != 2 {
				t.Fatalf("join attempted before both tasks completed: %v", j)
			}
			if got := gitDAGCommand(t, root, "rev-parse", "HEAD"); got != base {
				t.Fatalf("integration ran while another worker was assigned: got %s, want %s", got, base)
			}
			fixture.assertNoResults()
		}
	}
	return fixture
}

func (f gitDAGFixture) joinState() obj {
	return f.owner.call("read", obj{"ref": f.join})
}

func (f gitDAGFixture) complete(worker client, task string, delivery any, text string) {
	f.owner.t.Helper()
	result := worker.call("complete", obj{"summary": text, "delivery": delivery})
	if result["status"] != "pending_integration" || result["task"] != task {
		f.owner.t.Fatalf("task %s did not wait for integration: %v", task, result)
	}
	if info := f.owner.call("read", obj{"ref": task}); info["state"] != "pending_integration" {
		f.owner.t.Fatalf("task %s did not persist pending integration: %v", task, info)
	}
	f.assertNoResults()
	f.assertMain()
}

func (f gitDAGFixture) assertNoResults() {
	f.owner.t.Helper()
	for _, item := range events(f.owner.call("receive", nil)) {
		if event := item.(obj); event["type"] == "task.result" {
			f.owner.t.Fatalf("result arrived before integration: %v", event)
		}
	}
}

func (f gitDAGFixture) assertMain() {
	t := f.owner.t
	t.Helper()
	if base := gitDAGCommand(t, f.root, "rev-parse", "refs/heads/main"); base != f.base {
		t.Fatalf("scheduler changed main: got %s, want %s", base, f.base)
	}
	if branch := gitDAGCommand(t, f.root, "branch", "--show-current"); branch != gitDAGWorkingBranch {
		t.Fatalf("scheduler switched the root checkout to %q", branch)
	}
}

func (f gitDAGFixture) assertIntegrated(expected map[string]string) map[string]string {
	t := f.owner.t
	t.Helper()
	f.assertMain()
	if got := gitDAGCommand(t, f.root, "status", "--porcelain"); got != "" {
		t.Fatalf("integration left the parent checkout dirty: %q", got)
	}
	head := gitDAGCommand(t, f.root, "rev-parse", "HEAD")
	if merges := gitDAGCommand(t, f.root, "rev-list", "--merges", f.base+".."+head); merges != "" {
		t.Fatalf("integration should add only linear commits, got merges %q", merges)
	}
	applied := make(map[string]string)
	for _, item := range events(f.owner.call("receive", nil)) {
		event := item.(obj)
		if event["type"] != "task.result" {
			continue
		}
		task := event["task"].(string)
		sha, exists := expected[task]
		if !exists || applied[task] != "" {
			t.Fatalf("unexpected result event: %v", event)
		}
		if event["integration_head"] != head {
			t.Fatalf("result event does not identify the parent HEAD %s: %v", head, event)
		}
		got := f.owner.call("read", obj{"ref": event["ref"]})
		if got["commit"] != sha || got["task"] != task {
			t.Fatalf("result = %v, want task %s at %s", got, task, sha)
		}
		appliedSHA, ok := event["applied_commit"].(string)
		if !ok || appliedSHA == "" {
			t.Fatalf("result did not report its applied commit: %v", event)
		}
		if info := f.owner.call("read", obj{"ref": task}); info["state"] != "done" || info["applied_commit"] != appliedSHA {
			t.Fatalf("integrated task %s did not finish: %v", task, info)
		}
		gitDAGCommand(t, f.root, "merge-base", "--is-ancestor", appliedSHA, head)
		applied[task] = appliedSHA
	}
	if len(applied) != len(expected) {
		t.Fatalf("received results for %v, want all tasks in %v", applied, expected)
	}
	return applied
}

func (f *gitDAGFixture) integratePrerequisites() {
	f.owner.t.Helper()
	f.owner.tick()
	f.applied = f.assertIntegrated(f.dependencies)
}

func (f gitDAGFixture) retry() {
	f.owner.call("retry", obj{"task": f.join})
	f.owner.tick()
}

func (f gitDAGFixture) assertAssigned(target Launch) (client, obj) {
	t := f.owner.t
	t.Helper()
	expectedBase := gitDAGCommand(t, f.root, "rev-parse", "HEAD")
	if head := gitDAGCommand(t, target.Dir, "rev-parse", "HEAD"); head != expectedBase {
		t.Fatalf("reused worker HEAD = %s, want current root HEAD %s", head, expectedBase)
	}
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
	for task, applied := range f.applied {
		gitDAGCommand(t, target.Dir, "merge-base", "--is-ancestor", applied, expectedBase)
		if !strings.Contains(asJSON(assignment["context"]), applied) {
			t.Fatalf("join omitted applied prerequisite %s at %s: %v", task, applied, assignment)
		}
	}
	return worker, assignment
}

func TestWriteDAGRebasesAndReanchorsReusedWorker(t *testing.T) {
	f := newGitDAG(t)
	target := f.host.launches[0]
	other := f.host.launches[1]
	rootChange := gitDAGCommit(t, f.root, "parent.txt", "parent work in progress\n")
	f.integratePrerequisites()
	gitDAGCommand(t, f.root, "merge-base", "--is-ancestor", rootChange, "HEAD")
	for task, original := range f.dependencies {
		if f.applied[task] == original {
			t.Fatalf("task %s retained its divergent worker commit %s", task, original)
		}
	}
	if got := gitDAGCommand(t, other.Dir, "rev-parse", "HEAD"); got != f.dependencies[other.Task] {
		t.Fatalf("idle worker HEAD = %s, want preserved original %s", got, f.dependencies[other.Task])
	}
	worker, assignment := f.assertAssigned(target)
	sha := gitDAGCommit(t, target.Dir, "joined.txt", "verified result\n")
	f.complete(worker, f.join, assignment["id"], "Combined and tested both changes")
	f.owner.tick()
	f.assertIntegrated(map[string]string{f.join: sha})
}

func TestWriteDAGRequiresCleanIntegratedPrerequisites(t *testing.T) {
	f := newGitDAG(t)
	target := f.host.launches[0]
	gitDAGFile(t, target.Dir, "base.txt", "unsaved user edits\n")
	f.integratePrerequisites()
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
	worker, assignment := f.assertAssigned(target)
	sha := gitDAGCommit(t, target.Dir, "joined.txt", "verified result\n")
	f.complete(worker, f.join, assignment["id"], "Combined and tested both changes")
	f.owner.tick()
	f.assertIntegrated(map[string]string{f.join: sha})
}

func TestWriteDAGRefreshRetainsEditsAndUsesNewIntegratedBase(t *testing.T) {
	f := newGitDAG(t)
	target := f.host.launches[0]
	f.integratePrerequisites()
	worker, assignment := f.assertAssigned(target)
	before := f.joinState()

	var revised Launch
	for member, launch := range f.workers {
		if member != target.Member {
			revised = launch
		}
	}
	sha := gitDAGCommit(t, revised.Dir, "revised.txt", "revised upstream change\n")
	if _, err := f.owner.run("publish", obj{"task": revised.Task, "text": "Unmerged prerequisite", "commit": sha}); err == nil {
		t.Fatal("publish accepted a prerequisite outside the root branch")
	}
	gitDAGCommand(t, f.root, "cherry-pick", sha)
	sha = gitDAGCommand(t, f.root, "rev-parse", "HEAD")
	f.owner.call("publish", obj{"task": revised.Task, "text": "Revised prerequisite", "commit": sha})
	held := f.joinState()
	if held["hold"] != true || held["base"] != before["base"] || asJSON(held["context"]) != asJSON(before["context"]) {
		t.Fatalf("upstream revision changed the active snapshot without refresh: before=%v, after=%v", before, held)
	}
	gitDAGFile(t, target.Dir, "base.txt", "preserve this stale draft\n")
	if _, err := worker.run("complete", obj{"summary": "An outdated result", "delivery": assignment["id"]}); err == nil || !strings.Contains(err.Error(), "dependency changed") {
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

	gitDAGCommand(t, target.Dir, "merge", "--ff-only", gitDAGWorkingBranch)
	integrated := gitDAGCommand(t, target.Dir, "rev-parse", "HEAD")
	f.owner.call("refresh", obj{"task": f.join})
	j := f.joinState()
	if j["hold"] != false || j["base"] != integrated || !strings.Contains(asJSON(j["context"]), sha) {
		t.Fatalf("refresh did not adopt the verified integrated base %s and revised prerequisite %s: %v", integrated, sha, j)
	}
	final := gitDAGCommit(t, target.Dir, "joined.txt", "verified revised result\n")
	f.complete(worker, f.join, assignment["id"], "Combined and tested revised changes")
	f.owner.tick()
	f.assertIntegrated(map[string]string{f.join: final})
}

func TestWriteIntegrationRetriesAfterRootIsClean(t *testing.T) {
	f := newGitDAGRepo(t)
	delegated := f.owner.call("delegate", obj{
		"agent": "pi", "mode": "write", "task": "Write worker.txt",
		"plan_ref": f.owner.approved("# Worker output\nAdd worker.txt and verify its contents."),
	})
	task := delegated["task"].(string)
	f.owner.tick()
	if len(f.host.launches) != 1 {
		t.Fatalf("expected one worker launch, got %v", f.host.launches)
	}
	launch := f.host.launches[0]
	worker := f.owner.worker(launch)
	assignment := worker.take()
	if assignment["type"] != "task.assign" || assignment["task"] != task {
		t.Fatalf("unexpected worker assignment: %v", assignment)
	}
	readFullPlan(worker, assignment["plan_ref"])
	sha := gitDAGCommit(t, launch.Dir, "worker.txt", "verified worker output\n")
	f.complete(worker, task, assignment["id"], "Verified worker.txt")

	gitDAGFile(t, f.root, "base.txt", "unsaved parent edits\n")
	f.owner.tick()
	if info := f.owner.call("read", obj{"ref": task}); info["state"] != "integration_blocked" || !strings.Contains(info["reason"].(string), "uncommitted") {
		t.Fatalf("dirty parent checkout should block integration: %v", info)
	}
	if got, err := os.ReadFile(filepath.Join(f.root, "base.txt")); err != nil || string(got) != "unsaved parent edits\n" {
		t.Fatalf("blocked integration altered parent edits: %q, %v", got, err)
	}
	if got := gitDAGCommand(t, f.root, "status", "--porcelain"); got != "M base.txt" {
		t.Fatalf("blocked integration changed the parent index or checkout: %q", got)
	}
	if got := gitDAGCommand(t, f.root, "rev-parse", "HEAD"); got != f.base {
		t.Fatalf("blocked integration advanced parent HEAD: got %s, want %s", got, f.base)
	}
	f.assertNoResults()
	f.assertMain()

	gitDAGFile(t, f.root, "base.txt", "original content\n")
	f.owner.tick()
	if info := f.owner.call("read", obj{"ref": task}); info["state"] != "integration_blocked" {
		t.Fatalf("blocked integration retried without a request: %v", info)
	}
	if result := f.owner.call("integrate", obj{"task": task}); result["state"] != "pending_integration" {
		t.Fatalf("integration retry did not return the verified task to the queue: %v", result)
	}
	f.owner.tick()
	f.assertIntegrated(map[string]string{task: sha})
	if len(f.host.launches) != 1 {
		t.Fatalf("integration retry replaced the worker: %v", f.host.launches)
	}
}

func TestWriteRebaseConflictResolvesInIsolatedWorktree(t *testing.T) {
	f := newGitDAGRepo(t)
	task := f.owner.call("delegate", obj{
		"agent": "pi", "mode": "write", "task": "Revise base content",
		"plan_ref": f.owner.approved("# Worker output\nUpdate base.txt and verify its contents."),
	})["task"].(string)
	f.owner.tick()
	if len(f.host.launches) != 1 {
		t.Fatalf("expected one worker launch, got %v", f.host.launches)
	}
	launch := f.host.launches[0]
	worker := f.owner.worker(launch)
	assignment := worker.take()
	readFullPlan(worker, assignment["plan_ref"])
	original := gitDAGCommit(t, launch.Dir, "base.txt", "worker content\n")
	f.complete(worker, task, assignment["id"], "Verified the worker revision")

	rootHead := gitDAGCommit(t, f.root, "base.txt", "parent content\n")
	f.owner.tick()
	event := f.owner.take()
	conflict, ok := event["conflict"].(obj)
	if event["type"] != "task.rebase_conflict" || event["task"] != task || !ok {
		t.Fatalf("root did not receive the rebase conflict: %v", event)
	}
	stage, ok := conflict["dir"].(string)
	if !ok || !filepath.IsAbs(stage) || stage == f.root || stage == launch.Dir ||
		asJSON(conflict["files"]) != `["base.txt"]` || conflict["commit"] != original {
		t.Fatalf("incomplete or unsafe rebase conflict: %v", conflict)
	}
	info := f.owner.call("read", obj{"ref": task})
	if info["state"] != "integration_blocked" || asJSON(info["conflict"]) != asJSON(conflict) {
		t.Fatalf("task does not retain the same conflict information: %v", info)
	}
	if got := gitDAGCommand(t, stage, "rev-parse", "REBASE_HEAD"); got != original {
		t.Fatalf("isolated checkout is rebasing %s, want %s", got, original)
	}
	if got := gitDAGCommand(t, stage, "diff", "--name-only", "--diff-filter=U"); got != "base.txt" {
		t.Fatalf("isolated checkout did not retain the conflict: %q", got)
	}
	worker.bad("integrate", obj{"task": task})
	f.assertNoResults()
	f.owner.tick()
	if info := f.owner.call("read", obj{"ref": task}); info["state"] != "integration_blocked" || asJSON(info["conflict"]) != asJSON(conflict) {
		t.Fatalf("waiting for the root to resolve the conflict changed the task: %v", info)
	}

	gitDAGFile(t, stage, "base.txt", "parent and worker content\n")
	gitDAGCommand(t, stage, "add", "--", "base.txt")
	if got := gitDAGCommand(t, f.root, "rev-parse", "HEAD"); got != rootHead {
		t.Fatalf("resolving the staged rebase advanced the root from %s to %s", rootHead, got)
	}
	if got := gitDAGCommand(t, f.root, "status", "--porcelain"); got != "" {
		t.Fatalf("resolving the staged rebase changed the root checkout: %q", got)
	}
	if got := gitDAGCommand(t, launch.Dir, "rev-parse", "HEAD"); got != original {
		t.Fatalf("resolving the staged rebase changed the worker from %s to %s", original, got)
	}
	f.assertMain()
	f.assertNoResults()

	if result := f.owner.call("integrate", obj{"task": task}); result["state"] != "pending_integration" {
		t.Fatalf("root could not queue the resolution: %v", result)
	}
	f.assertNoResults()
	f.owner.tick()
	applied := f.assertIntegrated(map[string]string{task: original})
	if applied[task] == original || applied[task] != gitDAGCommand(t, f.root, "rev-parse", "HEAD") {
		t.Fatalf("root did not report the rewritten resolution: %v", applied)
	}
	if parent := gitDAGCommand(t, f.root, "rev-parse", "HEAD^"); parent != rootHead {
		t.Fatalf("resolved commit parent = %s, want %s", parent, rootHead)
	}
	if got := gitDAGCommand(t, f.root, "show", "HEAD:base.txt"); got != "parent and worker content" {
		t.Fatalf("root does not contain the reviewed resolution: %q", got)
	}
	if info := f.owner.call("read", obj{"ref": task}); info["conflict"] != nil {
		t.Fatalf("finished task still needs conflict resolution: %v", info)
	}
	if result := f.owner.call("integrate", obj{"task": task}); result["state"] != "done" {
		t.Fatalf("completed conflict resolution is not idempotent: %v", result)
	}
}

func TestManualWriteHandoffSyncsRebasedCheckout(t *testing.T) {
	f := newGitDAGRepo(t)
	root := f.owner
	plan := root.approved("Write independent files.")
	root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "parallel", "plan_ref": plan})
	first := root.call("delegate", obj{"agent": "agy", "mode": "write", "task": "first", "plan_ref": plan})
	second := root.call("delegate", obj{"queue": first["queue"], "task": "next", "plan_ref": plan})
	root.tick()
	other, initial := f.host.launches[0], f.host.launches[1]
	parallel := assignedWriter(root, other)
	writer := assignedWriter(root, initial)
	original := gitDAGCommit(t, initial.Dir, "first.txt", "first")
	writer.call("complete", obj{"summary": "first ready"})
	root.tick()
	gitDAGCommit(t, other.Dir, "parallel.txt", "parallel")
	parallel.call("complete", obj{"summary": "parallel ready"})
	if err := root.b.update(t.Context(), initial.Team, func(tx *transaction) error {
		a := tx.member(initial.Member)
		if a.Active != second["task"] || a.ExitAfter == 0 {
			t.Fatal("pending write did not schedule the handoff")
		}
		a.ExitAfter, tx.dirty = 1, true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	root.tick()
	root.tick()
	if len(f.host.launches) != 3 {
		t.Fatal("missing relaunch", root.call("read", obj{"ref": second["task"]}))
	}
	next := f.host.launches[2]
	head := gitDAGCommand(t, f.root, "rev-parse", "HEAD")
	if head == original || head == f.base || next.Task != second["task"] || next.Dir != initial.Dir ||
		gitDAGCommand(t, next.Dir, "rev-parse", "HEAD") != head {
		t.Fatal("worker must start at the integrated root tip")
	}
	for _, name := range []string{"first.txt", "parallel.txt"} {
		gitDAGCommand(t, next.Dir, "show", "HEAD:"+name)
	}
}

func TestWriteIntegrationKeepsRootStableDuringRead(t *testing.T) {
	f := newGitDAGRepo(t)
	write := f.owner.call("delegate", obj{
		"agent": "pi", "mode": "write", "task": "Write worker.txt",
		"plan_ref": f.owner.approved("# Worker output\nAdd worker.txt and verify its contents."),
	})["task"].(string)
	read := f.owner.call("delegate", obj{"agent": "pi", "task": "Read base.txt"})["task"].(string)
	f.owner.tick()
	if len(f.host.launches) != 2 {
		t.Fatalf("expected a reader and a writer, got %v", f.host.launches)
	}
	var reader client
	var sha string
	for _, launch := range f.host.launches {
		worker := f.owner.worker(launch)
		delivery := worker.take()
		if delivery["type"] != "task.assign" || delivery["task"] != launch.Task {
			t.Fatalf("unexpected worker assignment: %v", delivery)
		}
		switch launch.Task {
		case write:
			readFullPlan(worker, delivery["plan_ref"])
			sha = gitDAGCommit(t, launch.Dir, "worker.txt", "worker result\n")
			f.complete(worker, write, delivery["id"], "Verified worker output")
		case read:
			reader = worker
			if launch.Dir != f.root {
				t.Fatalf("reader must share the root checkout, got %q", launch.Dir)
			}
		default:
			t.Fatalf("unexpected launch: %v", launch)
		}
	}
	if reader.b == nil || sha == "" {
		t.Fatalf("expected one reader and one writer, got %v", f.host.launches)
	}

	f.owner.tick()
	if got := f.owner.call("read", obj{"ref": write}); got["state"] != "pending_integration" {
		t.Fatalf("a running read should defer integration: %v", got)
	}
	if got := gitDAGCommand(t, f.root, "rev-parse", "HEAD"); got != f.base {
		t.Fatalf("parent HEAD moved while reader was active: got %s, want %s", got, f.base)
	}
	f.assertNoResults()
	reader.call("complete", obj{"summary": "Reviewed base.txt"})
	if got := f.owner.take(); got["type"] != "task.result" || got["task"] != read {
		t.Fatalf("unexpected read result: %v", got)
	}
	f.owner.tick()
	f.assertIntegrated(map[string]string{write: sha})
}
