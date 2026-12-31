package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestJointVerificationPinsExactCombinedHead(t *testing.T) {
	root, base := integrationRepo(t)
	_, a := integrationWorker(t, root, "a", map[string]string{"a": "one\n"})
	_, b := integrationWorker(t, root, "b", map[string]string{"b": "two\n"})
	candidates := []string{a, b}
	verify := func(approved string) (Integration, error) {
		return RebaseVerified(t.Context(), root, integrationBranch, base, candidates, approved)
	}
	pending := func(approved string) *Verification {
		t.Helper()
		r, err := verify(approved)
		if !errors.Is(err, ErrVerificationRequired) || r.Verification == nil {
			t.Fatalf("no gate: %+v, %v", r, err)
		}
		return r.Verification
	}
	check := pending("")
	assertIntegrationHead(t, root, base)
	for _, name := range []string{"a", "b"} {
		if _, err := os.Stat(filepath.Join(check.Dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, wrong := range []string{base, a, b} {
		if got := pending(wrong); *got != *check {
			t.Fatalf("wrong approval mutated candidate: %+v", got)
		}
		assertIntegrationHead(t, root, base)
	}
	writeFixture(t, filepath.Join(check.Dir, "a"), "dirty\n")
	if _, err := verify(check.Head); err == nil {
		t.Fatal("dirty verification checkout accepted")
	}
	assertIntegrationHead(t, root, base)
	runGit(t, check.Dir, "restore", "a")
	writeFixture(t, filepath.Join(root, "other"), "change\n")
	runGit(t, root, "add", "other")
	runGit(t, root, "commit", "-s", "-m", "Advance target")
	next := pending(check.Head)
	if next.Head == check.Head {
		t.Fatal("reused stale head")
	}
	got, err := verify(next.Head)
	if err != nil || got.Head != next.Head {
		t.Fatalf("publish = %+v %v", got, err)
	}
	assertIntegrationHead(t, root, next.Head)
	if _, err := verify(next.Head); err != nil {
		t.Fatal(err)
	}
}

func TestVerificationRequiresEvidenceForExistingPublication(t *testing.T) {
	for _, path := range []string{"external", "recovered"} {
		t.Run(path, func(t *testing.T) {
			root, base := integrationRepo(t)
			_, worker := integrationWorker(t, root, "a", map[string]string{"a": "one\n"})
			verify := func(approval string) (Integration, error) {
				return RebaseVerified(t.Context(), root, integrationBranch, base, []string{worker}, approval)
			}
			staged, err := verify("")
			if !errors.Is(err, ErrVerificationRequired) || staged.Verification == nil {
				t.Fatal(staged, err)
			}
			head := staged.Verification.Head
			if path == "external" {
				runGit(t, root, "merge", "--ff-only", head)
			} else {
				if _, err := Rebase(t.Context(), root, integrationBranch, base, []string{worker}); err != nil {
					t.Fatal(err)
				}
			}
			for _, approval := range []string{"", base} {
				r, err := verify(approval)
				if !errors.Is(err, ErrVerificationRequired) || r.Verification == nil || r.Verification.Head != head {
					t.Fatalf("missing gate on existing publication: %+v %v", r, err)
				}
				assertIntegrationHead(t, r.Verification.Dir, head)
				assertIntegrationHead(t, root, head)
			}
			r, err := verify(head)
			if err != nil || r.Head != head || r.Applied[worker] == "" {
				t.Fatal(r, err)
			}
		})
	}
}
