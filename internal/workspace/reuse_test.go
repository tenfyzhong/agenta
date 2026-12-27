package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

const reuseBranch = "refs/heads/feature/reuse"

type workerReuseFixture struct {
	root, dir, base, original, applied, head, workerBranch string
}

func reuseCommit(t *testing.T, dir, file, contents string) string {
	t.Helper()
	writeFixture(t, filepath.Join(dir, file), contents)
	runGit(t, dir, "add", "-f", "--", file)
	runGit(t, dir, "commit", "-s", "-m", "Update "+file)
	return runGit(t, dir, "rev-parse", "HEAD")
}

func newWorkerReuseFixture(t *testing.T, rewritten, legacy bool) workerReuseFixture {
	t.Helper()
	root, base := repository(t)
	runGit(t, root, "switch", "-c", "feature/reuse")
	var dir string
	var err error
	if legacy {
		dir, err = Prepare(t.Context(), root, "team", "worker", "write")
	} else {
		dir, err = PrepareNamed(t.Context(), root, "team", "worker", "write", "Implement Worker Change")
	}
	if err != nil {
		t.Fatal(err)
	}
	original := reuseCommit(t, dir, "worker-result", "verified result\n")
	if rewritten {
		reuseCommit(t, root, "existing-feature", "previous change\n")
		runGit(t, root, "cherry-pick", original)
	} else {
		runGit(t, root, "merge", "--ff-only", original)
	}
	applied := runGit(t, root, "rev-parse", "HEAD")
	if (original != applied) != rewritten {
		t.Fatalf("worker commit rewritten = %v, want %v", original != applied, rewritten)
	}
	head := reuseCommit(t, root, "root-result", "later change\n")
	return workerReuseFixture{
		root: root, dir: dir, base: base, original: original, applied: applied, head: head,
		workerBranch: runGit(t, dir, "symbolic-ref", "HEAD"),
	}
}

func (f workerReuseFixture) sync(t *testing.T) error {
	t.Helper()
	return SyncWorker(t.Context(), f.root, f.dir, reuseBranch, f.original, f.applied)
}

func (f workerReuseFixture) assertRootUnchanged(t *testing.T) {
	t.Helper()
	assertReuseHead(t, f.root, reuseBranch, f.head)
	if main := runGit(t, f.root, "rev-parse", "refs/heads/main"); main != f.base {
		t.Fatalf("main changed to %s, want %s", main, f.base)
	}
	if status := runGit(t, f.root, "status", "--porcelain"); status != "" {
		t.Fatalf("root checkout is dirty: %q", status)
	}
}

func assertReuseHead(t *testing.T, dir, branch, head string) {
	t.Helper()
	if actual := runGit(t, dir, "symbolic-ref", "HEAD"); actual != branch {
		t.Fatalf("branch in %s = %s, want %s", dir, actual, branch)
	}
	if actual := runGit(t, dir, "rev-parse", "HEAD"); actual != head {
		t.Fatalf("HEAD in %s = %s, want %s", dir, actual, head)
	}
}

func TestSyncWorkerAdvancesACompletedCheckout(t *testing.T) {
	for _, tc := range []struct {
		name              string
		rewritten, legacy bool
	}{
		{name: "unchanged commit"},
		{name: "rebased commit", rewritten: true},
		{name: "legacy worktree", rewritten: true, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkerReuseFixture(t, tc.rewritten, tc.legacy)
			if err := f.sync(t); err != nil {
				t.Fatal(err)
			}
			assertReuseHead(t, f.dir, f.workerBranch, f.head)
			f.assertRootUnchanged(t)
			for _, path := range []string{"worker-result", "root-result"} {
				have, err := os.ReadFile(filepath.Join(f.dir, path))
				if err != nil {
					t.Fatal(err)
				}
				if want := runGit(t, f.root, "show", "HEAD:"+path) + "\n"; string(have) != want {
					t.Fatalf("%s = %q, want %q", path, have, want)
				}
			}
			if err := f.sync(t); err != nil {
				t.Fatalf("retry after synchronization: %v", err)
			}
		})
	}
}

func TestSyncWorkerLeavesLaterCommitsThatContainTheAppliedResult(t *testing.T) {
	f := newWorkerReuseFixture(t, false, false)
	later := reuseCommit(t, f.dir, "local-result", "another worker change\n")
	if err := f.sync(t); err != nil {
		t.Fatal(err)
	}
	assertReuseHead(t, f.dir, f.workerBranch, later)
	f.assertRootUnchanged(t)
}

func TestSyncWorkerRejectsEditsAndUnexpectedCommits(t *testing.T) {
	t.Run("dirty worker", func(t *testing.T) {
		f := newWorkerReuseFixture(t, true, false)
		path := filepath.Join(f.dir, "tracked")
		writeFixture(t, path, "unsaved edits\n")
		if err := f.sync(t); err == nil {
			t.Fatal("synchronized a dirty worker")
		}
		assertReuseHead(t, f.dir, f.workerBranch, f.original)
		if data, err := os.ReadFile(path); err != nil || string(data) != "unsaved edits\n" {
			t.Fatalf("tracked edits changed: %q, %v", data, err)
		}
		f.assertRootUnchanged(t)
	})
	t.Run("later unintegrated commit", func(t *testing.T) {
		f := newWorkerReuseFixture(t, true, false)
		later := reuseCommit(t, f.dir, "local-result", "unintegrated change\n")
		if err := f.sync(t); err == nil {
			t.Fatal("synchronized an unintegrated worker commit")
		}
		assertReuseHead(t, f.dir, f.workerBranch, later)
		f.assertRootUnchanged(t)
	})
	t.Run("ignored file collision", func(t *testing.T) {
		for _, tc := range []struct {
			name, ignored, incoming string
			rewritten               bool
		}{
			{name: "fast forward", ignored: "root-result", incoming: "root-result"},
			{name: "rebase", ignored: "root-result", incoming: "root-result", rewritten: true},
			{name: "rebase replacing directory", ignored: "root-result/local", incoming: "root-result", rewritten: true},
			{name: "rebase replacing ancestor file", ignored: "other-result", incoming: "other-result/tracked", rewritten: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newWorkerReuseFixture(t, tc.rewritten, false)
				if tc.incoming != "root-result" {
					if err := os.MkdirAll(filepath.Dir(filepath.Join(f.root, tc.incoming)), 0o700); err != nil {
						t.Fatal(err)
					}
					f.head = reuseCommit(t, f.root, tc.incoming, "later change\n")
				}
				if err := os.MkdirAll(filepath.Join(f.root, ".git", "info"), 0o700); err != nil {
					t.Fatal(err)
				}
				writeFixture(t, filepath.Join(f.root, ".git", "info", "exclude"), "/"+tc.ignored+"\n")
				path := filepath.Join(f.dir, tc.ignored)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				writeFixture(t, path, "private ignored content\n")
				if err := f.sync(t); err == nil {
					t.Fatal("synchronized a worker over an ignored file")
				}
				assertReuseHead(t, f.dir, f.workerBranch, f.original)
				if data, err := os.ReadFile(path); err != nil || string(data) != "private ignored content\n" {
					t.Fatalf("ignored file changed: %q, %v", data, err)
				}
				f.assertRootUnchanged(t)
			})
		}
	})
}

func TestSyncWorkerRejectsWrongRootAndUnownedBranches(t *testing.T) {
	f := newWorkerReuseFixture(t, true, false)
	if err := SyncWorker(t.Context(), f.root, f.dir, "refs/heads/main", f.original, f.applied); err == nil {
		t.Fatal("used a protected root branch")
	}
	if err := SyncWorker(t.Context(), f.root, f.dir, reuseBranch, f.original, f.original); err == nil {
		t.Fatal("used an applied commit missing from the root")
	}
	unmanaged := filepath.Join(f.root, ".git", "wtm", "agenta", "manual")
	runGit(t, f.root, "worktree", "add", "--lock", "-b", "agenta/manual", "--", unmanaged, f.original)
	if err := SyncWorker(t.Context(), f.root, unmanaged, reuseBranch, f.original, f.applied); err == nil {
		t.Fatal("moved an unmanaged worktree")
	}
	assertReuseHead(t, unmanaged, "refs/heads/agenta/manual", f.original)
	other := newWorkerReuseFixture(t, true, false)
	if err := SyncWorker(t.Context(), f.root, other.dir, reuseBranch, f.original, f.applied); err == nil {
		t.Fatal("moved a worktree from another repository")
	}
	assertReuseHead(t, other.dir, other.workerBranch, other.original)
	assertReuseHead(t, f.dir, f.workerBranch, f.original)
	f.assertRootUnchanged(t)
	other.assertRootUnchanged(t)
}
