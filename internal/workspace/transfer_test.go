package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTransferPreservesOriginalIndexAndCapturesWorkingTree(t *testing.T) {
	for _, mode := range []string{"clean", "staged", "working", "untracked", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			root, base := repository(t)
			original, err := PrepareNamed(t.Context(), root, "team", "original", "write", "Prepare patch")
			if err != nil {
				t.Fatal(err)
			}
			before := runGit(t, original, "rev-parse", "HEAD^{tree}")
			switch mode {
			case "staged":
				writeFixture(t, filepath.Join(original, "checkpoint-fixture"), "staged")
				runGit(t, original, "add", "--", "checkpoint-fixture")
			case "working":
				writeFixture(t, filepath.Join(original, "checkpoint-fixture"), "staged")
				runGit(t, original, "add", "--", "checkpoint-fixture")
				writeFixture(t, filepath.Join(original, "checkpoint-fixture"), "more recent")
			case "untracked":
				writeFixture(t, filepath.Join(original, "checkpoint-fixture"), "untracked")
			case "deleted":
				runGit(t, original, "rm", "--", "tracked")
			}
			status := runGit(t, original, "status", "--porcelain=v1")
			index := runGit(t, original, "write-tree")
			snapshot, err := CaptureTransfer(t.Context(), root, original, base, "checkpoint")
			if err != nil {
				t.Fatal(err)
			}
			if got := runGit(t, original, "status", "--porcelain=v1"); got != status || runGit(t, original, "write-tree") != index {
				t.Fatalf("source index or workspace changed: %q => %q", status, got)
			}
			if runGit(t, original, "rev-parse", "HEAD^{tree}") != before {
				t.Fatal("source HEAD changed")
			}
			writeFixture(t, filepath.Join(original, "checkpoint-fixture"), "work after capture")
			replacement, err := PrepareTransfer(t.Context(), root, "team", "replacement", "Finish patch", *snapshot)
			if err != nil {
				t.Fatal(err)
			}
			status = runGit(t, replacement, "status", "--porcelain=v1")
			if status != "" || runGit(t, replacement, "rev-parse", "HEAD") != snapshot.Commit {
				t.Fatalf("replacement has unexpected Git state: %q", status)
			}
			switch mode {
			case "staged", "working", "untracked":
				want := map[string]string{"staged": "staged", "working": "more recent", "untracked": "untracked"}[mode]
				if got := runGit(t, replacement, "show", "HEAD:checkpoint-fixture"); got != want {
					t.Fatalf("checkpoint contains %q, want %q", got, want)
				}
			case "deleted":
				if _, err := os.Lstat(filepath.Join(replacement, "tracked")); !os.IsNotExist(err) {
					t.Fatalf("deleted file was restored: %v", err)
				}
			case "clean":
				if snapshot.Commit != base {
					t.Fatalf("empty checkpoint created a candidate: %+v", snapshot)
				}
			}
			if again, err := PrepareTransfer(t.Context(), root, "team", "replacement", "Finish patch", *snapshot); err != nil || again != replacement {
				t.Fatalf("preparation did not reuse the replacement checkout: %v %s", err, again)
			}
		})
	}
}
