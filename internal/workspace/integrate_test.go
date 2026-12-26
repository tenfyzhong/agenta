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

func TestIntegratePreservesWorkerCommitsAndIsIdempotent(t *testing.T) {
	root, base := integrationRepo(t)
	firstDir, first := integrationWorker(t, root, "first", map[string]string{"first": "one\n"})
	secondDir, second := integrationWorker(t, root, "second", map[string]string{"second": "two\n"})
	branch, head, err := Target(t.Context(), root)
	if err != nil || branch != integrationBranch || head != base {
		t.Fatalf("Target = %q, %q, %v", branch, head, err)
	}
	merged, err := Integrate(t.Context(), root, branch, head, []string{first, second})
	if err != nil {
		t.Fatal(err)
	}
	assertIntegrationHead(t, root, merged)
	assertIntegrationHead(t, firstDir, first)
	assertIntegrationHead(t, secondDir, second)
	if got := runGit(t, root, "show", "-s", "--format=%P%n%(trailers:key=Signed-off-by,valueonly,unfold)", merged); got != first+" "+second+"\nAgenta Test <agenta@example.invalid>" {
		t.Fatalf("merge parents or sign-off = %q", got)
	}
	for _, commit := range []string{first, second} {
		if err := Contains(t.Context(), root, branch, base, commit); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Integrate(t.Context(), root, branch, base, []string{first, second}); err != nil || got != merged {
		t.Fatalf("retry HEAD = %q, %v, want %q", got, err, merged)
	}
}

func TestIntegrateConflictLeavesEntireBatchUnapplied(t *testing.T) {
	root, base := integrationRepo(t)
	_, first := integrationWorker(t, root, "first", map[string]string{"tracked": "one\n", "first-only": "partial\n"})
	_, second := integrationWorker(t, root, "second", map[string]string{"tracked": "two\n"})
	if _, err := Integrate(t.Context(), root, integrationBranch, base, []string{first, second}); err == nil {
		t.Fatal("integrated conflicting worker commits")
	}
	assertIntegrationHead(t, root, base)
	if got := runGit(t, root, "status", "--porcelain"); got != "" {
		t.Fatalf("conflict changed root checkout: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(root, ".git", "MERGE_HEAD")); !os.IsNotExist(err) {
		t.Fatalf("conflict left merge state: %v", err)
	}
}

func TestIntegrateRejectsUnreviewedAncestors(t *testing.T) {
	root, base := integrationRepo(t)
	dir, parent := integrationWorker(t, root, "earlier", map[string]string{"hidden": "unreviewed\n"})
	writeFixture(t, filepath.Join(dir, "approved"), "reviewed\n")
	runGit(t, dir, "add", "approved")
	runGit(t, dir, "commit", "-s", "-m", "Approved change")
	child := runGit(t, dir, "rev-parse", "HEAD")
	if _, err := Integrate(t.Context(), root, integrationBranch, base, []string{child}); err == nil {
		t.Fatal("integrated an unreviewed ancestor")
	}
	assertIntegrationHead(t, root, base)
	if got, err := Integrate(t.Context(), root, integrationBranch, base, []string{child, parent}); err != nil || got != child {
		t.Fatalf("approved ancestry = %q, %v, want %q", got, err, child)
	}
}

func TestIntegrateRechecksBranchAndTargetBase(t *testing.T) {
	root, base := integrationRepo(t)
	_, worker := integrationWorker(t, root, "first", map[string]string{"first": "one\n"})
	runGit(t, root, "switch", "-c", "fix/wrong")
	if _, err := Integrate(t.Context(), root, integrationBranch, base, []string{worker}); err == nil {
		t.Fatal("integrated into the wrong branch")
	}
	assertIntegrationHead(t, root, base)
	runGit(t, root, "switch", "fix/root")
	runGit(t, root, "merge", "--ff-only", worker)
	if err := Contains(t.Context(), root, integrationBranch, base, worker); err != nil {
		t.Fatalf("manually merged commit is not recognized: %v", err)
	}
	if got, err := Integrate(t.Context(), root, integrationBranch, base, []string{worker}); err != nil || got != worker {
		t.Fatalf("manual merge retry = %q, %v, want %q", got, err, worker)
	}
	runGit(t, root, "reset", "--hard", base)
	if _, err := Integrate(t.Context(), root, integrationBranch, worker, []string{worker}); err == nil {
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
	if got, err := Integrate(t.Context(), linked, integrationBranch, base, []string{worker}); err != nil || got != merged {
		t.Fatalf("manual merge retry = %q, %v, want %q", got, err, merged)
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
			if _, err := Integrate(t.Context(), root, branch, base, []string{worker}); err == nil {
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
			if _, err := Integrate(t.Context(), root, integrationBranch, base, []string{worker}); err == nil {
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
	if _, err := Integrate(t.Context(), root, integrationBranch, base, []string{worker}); err == nil {
		t.Fatal("integration overwrote an ignored local file")
	}
	assertIntegrationHead(t, root, base)
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "private local contents\n" {
		t.Fatalf("ignored file = %q, %v", got, err)
	}
}
