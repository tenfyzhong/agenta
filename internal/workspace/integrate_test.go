package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const integrationBranch = "refs/heads/fix/root"

func integrationRepo(t *testing.T) (string, string) {
	t.Helper()
	root, head := repository(t)
	runGit(t, root, "switch", "-c", strings.TrimPrefix(integrationBranch, "refs/heads/"))
	return root, head
}

func integrationWorker(t *testing.T, root, member string, files map[string]string) (dir, head string) {
	t.Helper()
	dir, err := PrepareNamed(t.Context(), root, "team", member, "write", "Implement "+member)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		writeFixture(t, filepath.Join(dir, name), content)
		runGit(t, dir, "add", "-f", "--", name)
	}
	runGit(t, dir, "commit", "-s", "-m", "Implement "+member)
	return dir, runGit(t, dir, "rev-parse", "HEAD")
}

func assertIntegrationHead(t *testing.T, dir, want string) {
	t.Helper()
	if got := runGit(t, dir, "rev-parse", "HEAD"); got != want {
		t.Fatalf("%s HEAD = %s, want %s", dir, got, want)
	}
}

func TestRebasePreservesWorkerHistoryAndIsIdempotent(t *testing.T) {
	root, base := integrationRepo(t)
	firstDir, first := integrationWorker(t, root, "first", map[string]string{"first": "one\n"})
	secondDir, second := integrationWorker(t, root, "second", map[string]string{"second": "two\n"})
	branch, head, err := Target(t.Context(), root)
	if err != nil || branch != integrationBranch || head != base {
		t.Fatalf("Target = %q, %q, %v", branch, head, err)
	}
	merged, err := Rebase(t.Context(), root, branch, head, []string{first, second})
	if err != nil {
		t.Fatal(err)
	}
	assertIntegrationHead(t, root, merged.Head)
	assertIntegrationHead(t, firstDir, first)
	assertIntegrationHead(t, secondDir, second)
	if merged.Applied[first] != first || merged.Applied[second] != merged.Head || merged.Head == second {
		t.Fatalf("incorrect applied commit mapping: %+v", merged)
	}
	if got := runGit(t, root, "show", "-s", "--format=%P%n%(trailers:key=Signed-off-by,valueonly,unfold)", merged.Head); got != first+"\nAgenta Test <agenta@example.invalid>" {
		t.Fatalf("rebased parent or sign-off = %q", got)
	}
	for _, commit := range []string{first, second} {
		if err := Contains(t.Context(), root, branch, base, merged.Applied[commit]); err != nil {
			t.Fatal(err)
		}
	}
	if worktrees := runGit(t, root, "worktree", "list", "--porcelain"); strings.Contains(worktrees, "agenta-rebases") {
		t.Fatalf("temporary worktree remains after a clean rebase:\n%s", worktrees)
	}
	writeFixture(t, filepath.Join(root, "follow-up"), "new root work\n")
	runGit(t, root, "add", "follow-up")
	runGit(t, root, "commit", "-s", "-m", "Follow-up work after integration")
	advanced := runGit(t, root, "rev-parse", "HEAD")
	if got, err := Rebase(t.Context(), root, branch, base, []string{first, second}); err != nil || got.Head != merged.Head || got.Applied[second] != merged.Applied[second] {
		t.Fatalf("retry result = %+v, %v, want %+v", got, err, merged)
	}
	assertIntegrationHead(t, root, advanced)
}

func TestIntegrateConflictLeavesEntireBatchUnapplied(t *testing.T) {
	root, base := integrationRepo(t)
	_, first := integrationWorker(t, root, "first", map[string]string{"tracked": "one\n", "first-only": "partial\n"})
	_, second := integrationWorker(t, root, "second", map[string]string{"tracked": "two\n"})
	result, err := Rebase(t.Context(), root, integrationBranch, base, []string{first, second})
	if err == nil || result.Conflict == nil || result.Conflict.Commit != second || strings.Join(result.Conflict.Files, ",") != "tracked" {
		t.Fatalf("conflict result = %+v, %v", result, err)
	}
	assertIntegrationHead(t, root, base)
	if got := runGit(t, root, "status", "--porcelain"); got != "" {
		t.Fatalf("conflict changed root checkout: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(root, ".git", "MERGE_HEAD")); !os.IsNotExist(err) {
		t.Fatalf("conflict left merge state: %v", err)
	}
	conflictDir := result.Conflict.Dir
	if got := runGit(t, conflictDir, "rev-parse", "REBASE_HEAD"); got != second {
		t.Fatalf("conflict REBASE_HEAD = %q, want %q", got, second)
	}
	// Staging the unresolved file must not let conflict markers through.
	runGit(t, conflictDir, "add", "tracked")
	if refused, err := Rebase(t.Context(), root, integrationBranch, base, []string{first, second}); err == nil || refused.Conflict == nil {
		t.Fatalf("accepted staged conflict markers: %+v, %v", refused, err)
	}
	writeFixture(t, filepath.Join(conflictDir, "tracked"), "resolved both changes\n")
	runGit(t, conflictDir, "add", "tracked")
	writeFixture(t, filepath.Join(conflictDir, "first-only"), "unrelated edit\n")
	runGit(t, conflictDir, "add", "first-only")
	if refused, err := Rebase(t.Context(), root, integrationBranch, base, []string{first, second}); err == nil || refused.Conflict == nil {
		t.Fatalf("accepted unrelated staging: %+v, %v", refused, err)
	}
	assertIntegrationHead(t, root, base)
	runGit(t, conflictDir, "restore", "--source=HEAD", "--staged", "--worktree", "--", "first-only")
	resolved, err := Rebase(t.Context(), root, integrationBranch, base, []string{first, second})
	if err != nil || resolved.Conflict != nil || resolved.Applied[second] != resolved.Head {
		t.Fatalf("resolved batch = %+v, %v", resolved, err)
	}
	assertIntegrationHead(t, root, resolved.Head)
	if got, err := os.ReadFile(filepath.Join(root, "tracked")); err != nil || string(got) != "resolved both changes\n" {
		t.Fatalf("resolved checkout content = %q, %v", got, err)
	}
	if _, err := os.Lstat(conflictDir); !os.IsNotExist(err) {
		t.Fatalf("clean, resolved worktree still exists: %v", err)
	}
}

func TestRebaseKeepsAnEmptyConflictResolution(t *testing.T) {
	root, base := integrationRepo(t)
	_, first := integrationWorker(t, root, "first", map[string]string{"tracked": "one\n"})
	_, second := integrationWorker(t, root, "second", map[string]string{"tracked": "two\n"})
	commits := []string{first, second}
	blocked, err := Rebase(t.Context(), root, integrationBranch, base, commits)
	if err == nil || blocked.Conflict == nil {
		t.Fatalf("no Git conflict: %+v, %v", blocked, err)
	}
	writeFixture(t, filepath.Join(blocked.Conflict.Dir, "tracked"), "one\n")
	runGit(t, blocked.Conflict.Dir, "add", "tracked")
	resolved, err := Rebase(t.Context(), root, integrationBranch, base, commits)
	if err != nil || resolved.Applied[second] != resolved.Head || resolved.Head == first {
		t.Fatalf("resolved batch = %+v, %v", resolved, err)
	}
	if got := runGit(t, root, "show", "-s", "--format=%P%n%(trailers:key=Signed-off-by,valueonly,unfold)", resolved.Head); got != first+"\nAgenta Test <agenta@example.invalid>" {
		t.Fatalf("empty resolution parent or sign-off = %q", got)
	}
}

func TestRebaseRefusesToResumeAfterCheckoutMoves(t *testing.T) {
	root, base := integrationRepo(t)
	_, first := integrationWorker(t, root, "first", map[string]string{"tracked": "one\n"})
	_, second := integrationWorker(t, root, "second", map[string]string{"tracked": "two\n"})
	commits := []string{first, second}
	blocked, err := Rebase(t.Context(), root, integrationBranch, base, commits)
	if err == nil || blocked.Conflict == nil {
		t.Fatalf("no Git conflict: %+v, %v", blocked, err)
	}
	moved := filepath.Join(tempDir(t), "relocated repo")
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if _, err := Rebase(t.Context(), moved, integrationBranch, base, commits); err == nil || !strings.Contains(err.Error(), "different path") {
		t.Fatalf("rebase unexpectedly resumed from a moved target: %v", err)
	}
	assertIntegrationHead(t, moved, base)
}

func TestRebaseResumeTracksTargetFastForward(t *testing.T) {
	root, base := integrationRepo(t)
	_, first := integrationWorker(t, root, "first", map[string]string{"tracked": "first worker\n"})
	_, second := integrationWorker(t, root, "second", map[string]string{"tracked": "second worker\n"})
	commits := []string{first, second}
	blocked, err := Rebase(t.Context(), root, integrationBranch, base, commits)
	if err == nil || blocked.Conflict == nil || blocked.Conflict.Commit != second {
		t.Fatalf("first conflict = %+v, %v", blocked, err)
	}
	writeFixture(t, filepath.Join(blocked.Conflict.Dir, "tracked"), "resolved old batch\n")
	runGit(t, blocked.Conflict.Dir, "add", "tracked")
	writeFixture(t, filepath.Join(root, "tracked"), "newly integrated\n")
	runGit(t, root, "commit", "-as", "-m", "Advance the target during resolution")
	advanced := runGit(t, root, "rev-parse", "HEAD")

	rerouted, err := Rebase(t.Context(), root, integrationBranch, base, commits)
	if err == nil || rerouted.Conflict == nil || rerouted.Conflict.Commit != first ||
		rerouted.Conflict.Dir == blocked.Conflict.Dir {
		t.Fatalf("conflict on newer target = %+v, %v", rerouted, err)
	}
	assertIntegrationHead(t, root, advanced)
	writeFixture(t, filepath.Join(rerouted.Conflict.Dir, "tracked"), "first worker\n")
	runGit(t, rerouted.Conflict.Dir, "add", "tracked")
	merged, err := Rebase(t.Context(), root, integrationBranch, base, commits)
	if err != nil || merged.Head == "" || merged.Applied[first] == first || merged.Applied[second] != merged.Head {
		t.Fatalf("resolved rebased batch = %+v, %v", merged, err)
	}
	assertIntegrationHead(t, root, merged.Head)
	if got := runGit(t, root, "rev-list", "--reverse", advanced+"..HEAD"); got != merged.Applied[first]+"\n"+merged.Applied[second] {
		t.Fatalf("unexpected commits after newer target %q", got)
	}
	if got := runGit(t, root, "worktree", "list", "--porcelain"); strings.Contains(got, "agenta-rebases") {
		t.Fatalf("rebasing left a completed integration worktree:\n%s", got)
	}
	if got, err := Rebase(t.Context(), root, integrationBranch, base, commits); err != nil ||
		got.Head != merged.Head || got.Applied[first] != merged.Applied[first] || got.Applied[second] != merged.Applied[second] {
		t.Fatalf("retry result = %+v, %v, want %+v", got, err, merged)
	}
}

func TestIntegrateRejectsUnreviewedAncestors(t *testing.T) {
	root, base := integrationRepo(t)
	dir, parent := integrationWorker(t, root, "earlier", map[string]string{"hidden": "unreviewed\n"})
	writeFixture(t, filepath.Join(dir, "approved"), "reviewed\n")
	runGit(t, dir, "add", "approved")
	runGit(t, dir, "commit", "-s", "-m", "Approved change")
	child := runGit(t, dir, "rev-parse", "HEAD")
	if _, err := Rebase(t.Context(), root, integrationBranch, base, []string{child}); err == nil {
		t.Fatal("integrated an unreviewed ancestor")
	}
	assertIntegrationHead(t, root, base)
	if got, err := Rebase(t.Context(), root, integrationBranch, base, []string{child, parent}); err != nil || got.Head != child || got.Applied[parent] != parent {
		t.Fatalf("approved ancestry = %+v, %v, want %q", got, err, child)
	}
}

func TestIntegrateRechecksBranchAndTargetBase(t *testing.T) {
	root, base := integrationRepo(t)
	_, worker := integrationWorker(t, root, "first", map[string]string{"first": "one\n"})
	runGit(t, root, "switch", "-c", "fix/wrong")
	if _, err := Rebase(t.Context(), root, integrationBranch, base, []string{worker}); err == nil {
		t.Fatal("integrated into the wrong branch")
	}
	assertIntegrationHead(t, root, base)
	runGit(t, root, "switch", "fix/root")
	runGit(t, root, "merge", "--ff-only", worker)
	if err := Contains(t.Context(), root, integrationBranch, base, worker); err != nil {
		t.Fatalf("manually merged commit is not recognized: %v", err)
	}
	if got, err := Rebase(t.Context(), root, integrationBranch, base, []string{worker}); err != nil || got.Head != worker || got.Applied[worker] != worker {
		t.Fatalf("manual merge retry = %+v, %v, want %q", got, err, worker)
	}
	runGit(t, root, "reset", "--hard", base)
	if _, err := Rebase(t.Context(), root, integrationBranch, worker, []string{worker}); err == nil {
		t.Fatal("integrated after the branch lost the recorded base")
	}
	if err := Contains(t.Context(), root, integrationBranch, worker, base); err == nil {
		t.Fatal("accepted manual integration against a lost base")
	}
	assertIntegrationHead(t, root, base)
}

func TestIntegrateRecognizesManualMergeInLinkedTarget(t *testing.T) {
	root, base := repository(t)
	linked := filepath.Join(tempDir(t), "working checkout")
	runGit(t, root, "worktree", "add", "-b", "fix/root", linked, base)
	_, worker := integrationWorker(t, linked, "first", map[string]string{"first": "one\n"})
	writeFixture(t, filepath.Join(linked, "tracked"), "parent implementation\n")
	runGit(t, linked, "commit", "-as", "-m", "Root implementation")
	runGit(t, linked, "merge", "--no-ff", "--no-edit", worker)
	merged := runGit(t, linked, "rev-parse", "HEAD")
	if err := Contains(t.Context(), linked, integrationBranch, base, worker); err != nil {
		t.Fatalf("manual merge not recognized: %v", err)
	}
	if got, err := Rebase(t.Context(), linked, integrationBranch, base, []string{worker}); err != nil || got.Head != merged || got.Applied[worker] != worker {
		t.Fatalf("manual merge retry = %+v, %v, want %q", got, err, merged)
	}
	assertIntegrationHead(t, root, base)
}

func TestContainsRequiresExactWorkerCommit(t *testing.T) {
	root, base := integrationRepo(t)
	_, worker := integrationWorker(t, root, "first", map[string]string{"first": "one\n"})
	writeFixture(t, filepath.Join(root, "tracked"), "concurrent root implementation\n")
	runGit(t, root, "commit", "-as", "-m", "Root implementation")
	runGit(t, root, "cherry-pick", worker)
	if err := Contains(t.Context(), root, integrationBranch, base, worker); err == nil {
		t.Fatal("a cherry-picked equivalent was accepted as the exact worker commit")
	}
}

func TestRejectIneligibleDelegationTargets(t *testing.T) {
	root, base := integrationRepo(t)
	if branch, head, err := WriteTarget(t.Context(), root); err != nil || branch != integrationBranch || head != base {
		t.Fatal(branch, head, err)
	}
	runGit(t, root, "switch", "--detach", base)
	if _, _, err := WriteTarget(t.Context(), root); err == nil {
		t.Fatal("delegated a detached write")
	}
	runGit(t, root, "switch", "main")
	if _, _, err := WriteTarget(t.Context(), root); err == nil {
		t.Fatal("delegated a protected write")
	}
}
func TestIntegrateProtectsMainMasterAndDetached(t *testing.T) {
	for _, test := range []struct {
		name, branch string
		args         []string
	}{
		{"main", "refs/heads/main", nil},
		{"master", "refs/heads/master", []string{"switch", "-c", "master"}},
		{"detached", "", []string{"switch", "--detach"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, base := repository(t)
			if len(test.args) != 0 {
				runGit(t, root, test.args...)
			}
			_, worker := integrationWorker(t, root, "first", map[string]string{"first": "one\n"})
			branch, head, err := Target(t.Context(), root)
			if err != nil || branch != test.branch || head != base {
				t.Fatalf("Target = %q, %q, %v", branch, head, err)
			}
			if _, err := Rebase(t.Context(), root, branch, base, []string{worker}); err == nil {
				t.Fatal("integrated into a protected checkout")
			}
			assertIntegrationHead(t, root, base)
			if err := Contains(t.Context(), root, branch, base, base); err != nil {
				t.Fatalf("protected checkout can't verify its existing ancestor: %v", err)
			}
			if err := Contains(t.Context(), root, branch, base, worker); err == nil {
				t.Fatal("accepted a verified commit not in the root history")
			}
		})
	}
}

func TestIntegrateRejectsDirtyOrInProgressCheckout(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*testing.T, string, string)
	}{
		{"tracked edits", func(t *testing.T, root, _ string) {
			writeFixture(t, filepath.Join(root, "tracked"), "user edit\n")
		}},
		{"staged edits", func(t *testing.T, root, _ string) {
			writeFixture(t, filepath.Join(root, "tracked"), "user edit\n")
			runGit(t, root, "add", "tracked")
		}},
		{"untracked files", func(t *testing.T, root, _ string) {
			writeFixture(t, filepath.Join(root, "untracked"), "user file\n")
		}},
		{"merge in progress", func(t *testing.T, root, worker string) {
			writeFixture(t, filepath.Join(root, ".git", "MERGE_HEAD"), worker+"\n")
		}},
		{"rebase in progress", func(t *testing.T, root, _ string) {
			if err := os.Mkdir(filepath.Join(root, ".git", "rebase-merge"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, base := integrationRepo(t)
			_, worker := integrationWorker(t, root, "first", map[string]string{"first": "one\n"})
			test.mutate(t, root, worker)
			before := runGit(t, root, "status", "--porcelain")
			if _, err := Rebase(t.Context(), root, integrationBranch, base, []string{worker}); err == nil {
				t.Fatal("integrated into a blocked checkout")
			}
			assertIntegrationHead(t, root, base)
			if got := runGit(t, root, "status", "--porcelain"); got != before {
				t.Fatalf("changed the checkout from %q to %q", before, got)
			}
		})
	}
}

func TestIntegratePreservesIgnoredFileThatWouldBeOverwritten(t *testing.T) {
	root, base := integrationRepo(t)
	if err := os.MkdirAll(filepath.Join(root, ".git", "info"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(root, ".git", "info", "exclude"), "ignored-local\n")
	_, worker := integrationWorker(t, root, "first", map[string]string{"ignored-local": "worker\n"})
	path := filepath.Join(root, "ignored-local")
	writeFixture(t, path, "private local contents\n")
	if _, err := Rebase(t.Context(), root, integrationBranch, base, []string{worker}); err == nil {
		t.Fatal("integration overwrote an ignored local file")
	}
	assertIntegrationHead(t, root, base)
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "private local contents\n" {
		t.Fatalf("ignored file = %q, %v", got, err)
	}
}
