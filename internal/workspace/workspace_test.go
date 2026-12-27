package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v: %s", args, dir, err, output)
	}
	return strings.TrimSpace(string(output))
}

func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func repository(t *testing.T) (root, head string) {
	t.Helper()
	root = tempDir(t)
	runGit(t, root, "init", "--template=", "-b", "main")
	runGit(t, root, "config", "user.name", "Agenta Test")
	runGit(t, root, "config", "user.email", "agenta@example.invalid")
	runGit(t, root, "config", "commit.gpgsign", "false")
	writeFixture(t, filepath.Join(root, "tracked"), "original\n")
	runGit(t, root, "add", "tracked")
	runGit(t, root, "commit", "-m", "Initial")
	return root, runGit(t, root, "rev-parse", "HEAD")
}

func TestPrepareReadSharesDirectory(t *testing.T) {
	ctx := context.Background()
	root := tempDir(t)
	alias := filepath.Join(tempDir(t), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	got, err := Prepare(ctx, alias, "team", "reader", "read")
	if err != nil || got != root {
		t.Fatalf("Prepare(read) = %q, %v, want %q", got, err, root)
	}
	if head, err := Check(ctx, got, "read", nil); err != nil || head != "" {
		t.Fatalf("non-Git Check = %q, %v", head, err)
	}
	if _, err := Check(ctx, got, "read", []string{strings.Repeat("a", 40)}); err == nil {
		t.Fatal("non-Git Check accepted a required commit")
	}
	if commit, err := Verify(ctx, got, "read", ""); err != nil || commit != "" {
		t.Fatalf("non-Git Verify = %q, %v", commit, err)
	}
}

func TestPrepareWriteUsesLinkedWorktreeHeadAndPreservesSource(t *testing.T) {
	ctx := context.Background()
	root, mainHead := repository(t)
	source := filepath.Join(tempDir(t), "source")
	runGit(t, root, "worktree", "add", "-b", "source", source, mainHead)
	writeFixture(t, filepath.Join(source, "tracked"), "source commit\n")
	runGit(t, source, "commit", "-am", "Source commit")
	sourceHead := runGit(t, source, "rev-parse", "HEAD")
	writeFixture(t, filepath.Join(source, "tracked"), "local uncommitted edit\n")

	want := filepath.Join(root, ".git", "wtm", "agenta", "team", "writer")
	dir, err := Prepare(ctx, source, "team", "writer", "write")
	if err != nil || dir != want {
		t.Fatalf("Prepare(write) = %q, %v, want %q", dir, err, want)
	}
	if got := runGit(t, dir, "branch", "--show-current"); got != "agenta/team/writer" {
		t.Fatalf("worker branch = %q", got)
	}
	if got := runGit(t, dir, "rev-parse", "HEAD"); got != sourceHead {
		t.Fatalf("worker HEAD = %q, want source %q", got, sourceHead)
	}
	if got := runGit(t, root, "worktree", "list", "--porcelain"); !strings.Contains(got, "locked Agenta session") {
		t.Fatalf("worker worktree is not protected from pruning: %s", got)
	}
	original, err := os.ReadFile(filepath.Join(source, "tracked"))
	if err != nil || string(original) != "local uncommitted edit\n" {
		t.Fatalf("source edit = %q, %v", original, err)
	}
	writeFixture(t, filepath.Join(dir, "tracked"), "worker commit\n")
	runGit(t, dir, "commit", "-as", "-m", "Implement")
	newHead := runGit(t, dir, "rev-parse", "HEAD")
	if got, err := Prepare(ctx, root, "team", "writer", "write"); got != dir || err != nil {
		t.Fatalf("repeat Prepare = %q, %v", got, err)
	}
	if got := runGit(t, dir, "rev-parse", "HEAD"); got != newHead {
		t.Fatalf("repeat Prepare changed HEAD to %q", got)
	}
}

func TestPrepareConcurrentCreatesOnlyOneWorktree(t *testing.T) {
	ctx := context.Background()
	root, _ := repository(t)
	type result struct {
		dir string
		err error
	}
	results := make(chan result, 8)
	var workers sync.WaitGroup
	start := make(chan struct{})
	for range cap(results) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			dir, err := Prepare(ctx, root, "team", "writer", "write")
			results <- result{dir, err}
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	want := filepath.Join(root, ".git", "wtm", "agenta", "team", "writer")
	for got := range results {
		if got.dir != want || got.err != nil {
			t.Fatalf("concurrent Prepare = %q, %v, want %q", got.dir, got.err, want)
		}
	}
	if got := runGit(t, root, "worktree", "list", "--porcelain"); strings.Count(got, "branch refs/heads/agenta/team/writer") != 1 {
		t.Fatalf("unexpected worktrees:\n%s", got)
	}
}

func TestPrepareNamedUsesTitleAndReusesWorker(t *testing.T) {
	ctx := t.Context()
	root, _ := repository(t)
	title := "Add batch re-import tests"
	dir, err := PrepareNamed(ctx, root, "team", "writer", "write", title)
	want := filepath.Join(root, ".git", "wtm", "agenta", "add-batch-re-import-tests")
	if err != nil || dir != want {
		t.Fatalf("PrepareNamed = %q, %v, want %q", dir, err, want)
	}
	if got := runGit(t, dir, "branch", "--show-current"); got != "agenta/add-batch-re-import-tests" {
		t.Fatalf("worker branch = %q", got)
	}
	got, err := PrepareNamed(ctx, root, "team", "writer", "write", "Fix the next feature")
	if err != nil || got != dir {
		t.Fatalf("repeat PrepareNamed = %q, %v, want %q", got, err, dir)
	}
	writeFixture(t, filepath.Join(dir, "untracked"), "preserve me")
	if _, err := PrepareNamed(ctx, root, "team", "writer", "write", "Another title"); err == nil {
		t.Fatal("repeat PrepareNamed accepted a dirty worktree")
	}
}

func TestPrepareNamedDisambiguatesOccupiedPathsAndRefs(t *testing.T) {
	ctx := t.Context()
	root, head := repository(t)
	// Git branch names can also be prefixes of existing references.
	runGit(t, root, "branch", "agenta/optimize-storage/existing", head)
	collision := filepath.Join(root, ".git", "wtm", "agenta", "optimize-storage-2")
	if err := os.MkdirAll(collision, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(collision, "valuable"), "preserve me")

	first, err := PrepareNamed(ctx, root, "team", "first", "write", "Optimize storage!")
	if err != nil || filepath.Base(first) != "optimize-storage-3" {
		t.Fatalf("first PrepareNamed = %q, %v", first, err)
	}
	second, err := PrepareNamed(ctx, root, "other-team", "second", "write", "Optimize storage")
	if err != nil || filepath.Base(second) != "optimize-storage-4" {
		t.Fatalf("second PrepareNamed = %q, %v", second, err)
	}
	if body, err := os.ReadFile(filepath.Join(collision, "valuable")); err != nil || string(body) != "preserve me" {
		t.Fatalf("existing directory changed: %q, %v", body, err)
	}
	if got := runGit(t, root, "rev-parse", "refs/heads/agenta/optimize-storage/existing"); got != head {
		t.Fatalf("existing ref changed to %q", got)
	}
}

func TestPrepareNamedAcceptsLegacyWorktree(t *testing.T) {
	ctx := t.Context()
	root, _ := repository(t)
	dir, err := Prepare(ctx, root, "team", "writer", "write")
	if err != nil {
		t.Fatal(err)
	}
	got, err := PrepareNamed(ctx, root, "team", "writer", "write", "Optimize retention")
	if err != nil || got != dir {
		t.Fatalf("PrepareNamed with legacy worktree = %q, %v, want %q", got, err, dir)
	}
}

func TestPrepareNamedBoundsAndSanitizesTitle(t *testing.T) {
	ctx := t.Context()
	root, _ := repository(t)
	title := "../" + strings.Repeat("Very long title ", 20) + "Archive 📁"
	dir, err := PrepareNamed(ctx, root, "team", "writer", "write", title)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(dir)
	parent := filepath.Join(root, ".git", "wtm", "agenta")
	if len(name) > 36 || filepath.Dir(dir) != parent || !strings.HasPrefix(name, "very-long-title") || !validComponent(name) {
		t.Fatalf("unexpected worktree path %q", dir)
	}
}

func TestPrepareNamedRejectsAnotherWorkersOwnership(t *testing.T) {
	ctx := t.Context()
	root, _ := repository(t)
	other, err := PrepareNamed(ctx, root, "other-team", "writer", "write", "Build archive")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PrepareNamed(ctx, root, "team", "writer", "write", "Optimize retention"); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, ".git", "agenta-workers", "team", "writer")
	writeFixture(t, index, filepath.Base(other)+"\n")
	if _, err := PrepareNamed(ctx, root, "team", "writer", "write", "Run migrations"); err == nil || !strings.Contains(err.Error(), "different Agenta ownership record") {
		t.Fatalf("reuse of another worker's worktree returned %v", err)
	}
}

func TestPrepareNamedConcurrentRetriesUseOneWorktree(t *testing.T) {
	ctx := t.Context()
	root, _ := repository(t)
	type result struct {
		dir string
		err error
	}
	results := make(chan result, 2)
	for _, title := range []string{"Build archive", "Run migrations"} {
		go func() {
			dir, err := PrepareNamed(ctx, root, "team", "writer", "write", title)
			results <- result{dir, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.dir == "" || first.dir != second.dir {
		t.Fatalf("concurrent PrepareNamed returned %+v and %+v", first, second)
	}
	list := runGit(t, root, "worktree", "list", "--porcelain")
	if strings.Count(list, "branch refs/heads/agenta/") != 1 {
		t.Fatalf("unexpected worktrees:\n%s", list)
	}
}

func TestPrepareRejectsUnownedOrDirtyWorktrees(t *testing.T) {
	ctx := context.Background()
	root, original := repository(t)
	runGit(t, root, "branch", "agenta/team/separate", original)
	if _, err := Prepare(ctx, root, "team", "separate", "write"); err == nil {
		t.Fatal("Prepare accepted a pre-existing branch")
	}
	target := filepath.Join(root, ".git", "wtm", "agenta", "team", "unowned")
	runGit(t, root, "worktree", "add", "-b", "agenta/team/unowned", target, original)
	if _, err := Prepare(ctx, root, "team", "unowned", "write"); err == nil {
		t.Fatal("Prepare accepted an unowned worktree")
	}

	dir, err := Prepare(ctx, root, "team", "writer", "write")
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "untracked"), "preserve me")
	if _, err := Prepare(ctx, root, "team", "writer", "write"); err == nil {
		t.Fatal("Prepare accepted a dirty worktree")
	}
	if _, err := Check(ctx, dir, "write", nil); err == nil {
		t.Fatal("Check accepted a dirty write worktree")
	}
	got, err := os.ReadFile(filepath.Join(dir, "untracked"))
	if err != nil || string(got) != "preserve me" {
		t.Fatalf("existing worktree contents = %q, %v", got, err)
	}
}

func TestPrepareRejectsInvalidNamesAndSymlinkParents(t *testing.T) {
	ctx := context.Background()
	root, _ := repository(t)
	for _, tc := range [][2]string{{"..", "worker"}, {"team", "../worker"}, {"team/other", "worker"}, {"team", "-worker"}} {
		if _, err := Prepare(ctx, root, tc[0], tc[1], "write"); err == nil {
			t.Fatalf("Prepare accepted unsafe names %q", tc)
		}
	}
	outside := tempDir(t)
	if err := os.Symlink(outside, filepath.Join(root, ".git", "wtm")); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(ctx, root, "team", "writer", "write"); err == nil {
		t.Fatal("Prepare followed a symlink outside the Git directory")
	}
	files, err := os.ReadDir(outside)
	if err != nil || len(files) != 0 {
		t.Fatalf("symlink target contents = %v, %v", files, err)
	}
}

func TestCheckRequiresFullCommitIDsThatAreAncestors(t *testing.T) {
	ctx := context.Background()
	root, base := repository(t)
	tree := runGit(t, root, "rev-parse", "HEAD^{tree}")
	unrelated := runGit(t, root, "commit-tree", tree, "-m", "Other root")
	runGit(t, root, "tag", "-a", "annotated", "-m", "Tag")
	tag := runGit(t, root, "rev-parse", "annotated")
	writeFixture(t, filepath.Join(root, "tracked"), "new\n")
	runGit(t, root, "commit", "-am", "Second")
	head := runGit(t, root, "rev-parse", "HEAD")
	if got, err := Check(ctx, root, "write", []string{base, head}); err != nil || got != head {
		t.Fatalf("Check(ancestors) = %q, %v, want %q", got, err, head)
	}
	for _, required := range []string{base[:8], "HEAD", "annotated", tag, tree, unrelated, strings.Repeat("a", len(base))} {
		if _, err := Check(ctx, root, "write", []string{required}); err == nil {
			t.Fatalf("Check accepted prerequisite %q", required)
		}
	}
}

func TestVerifyWriteRequiresOneSignedOffCommitAndNoEdits(t *testing.T) {
	ctx := context.Background()
	root, base := repository(t)
	dir, err := Prepare(ctx, root, "team", "writer", "write")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(ctx, dir, "write", base); err == nil {
		t.Fatal("Verify accepted an unchanged HEAD")
	}
	writeFixture(t, filepath.Join(dir, "tracked"), "worker changes\n")
	runGit(t, dir, "commit", "-am", "Unsigned")
	if _, err := Verify(ctx, dir, "write", base); err == nil {
		t.Fatal("Verify accepted an unsigned-off commit")
	}
	runGit(t, dir, "commit", "--amend", "--no-edit", "-s")
	signed := runGit(t, dir, "rev-parse", "HEAD")
	if got, err := Verify(ctx, dir, "write", base); got != signed || err != nil {
		t.Fatalf("Verify = %q, %v, want %q", got, err, signed)
	}
	writeFixture(t, filepath.Join(dir, "tracked"), "user edit\n")
	if _, err := Verify(ctx, dir, "write", base); err == nil {
		t.Fatal("Verify accepted a dirty worktree")
	}
	if got := runGit(t, dir, "diff", "--cached", "--name-only"); got != "" {
		t.Fatalf("Verify staged user edits: %q", got)
	}
	runGit(t, dir, "commit", "-as", "-m", "Second commit")
	if _, err := Verify(ctx, dir, "write", base); err == nil {
		t.Fatal("Verify accepted two commits")
	}
}

func TestVerifyWriteAcceptsGitSignoffWithCommaInName(t *testing.T) {
	ctx := context.Background()
	root, base := repository(t)
	dir, err := Prepare(ctx, root, "team", "writer", "write")
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, "tracked"), "worker changes\n")
	runGit(t, dir, "-c", "user.name=Developer, Agenta", "commit", "-as", "-m", "Signed off")
	head := runGit(t, dir, "rev-parse", "HEAD")
	if got, err := Verify(ctx, dir, "write", base); got != head || err != nil {
		t.Fatalf("Verify = %q, %v, want %q", got, err, head)
	}
}

func TestVerifyReadGuardsTrackedChangesAndHead(t *testing.T) {
	ctx := context.Background()
	root, base := repository(t)
	writeFixture(t, filepath.Join(root, "notes"), "existing untracked notes\n")
	if commit, err := Verify(ctx, root, "read", base); err != nil || commit != "" {
		t.Fatalf("read workspace with untracked files: Verify = %q, %v", commit, err)
	}
	writeFixture(t, filepath.Join(root, "tracked"), "shared checkout changes\n")
	if _, err := Verify(ctx, root, "read", base); err == nil {
		t.Fatal("Verify accepted tracked changes in the shared checkout")
	}
	runGit(t, root, "commit", "-am", "A user commit")
	if _, err := Verify(ctx, root, "read", base); err == nil {
		t.Fatal("Verify accepted a moved shared HEAD")
	}
}

func TestReadBaselineAcceptsExistingTrackedEdits(t *testing.T) {
	ctx := context.Background()
	root, head := repository(t)
	tracked := filepath.Join(root, "tracked")
	writeFixture(t, tracked, "pre-existing staged change\n")
	runGit(t, root, "add", "--", "tracked")
	writeFixture(t, tracked, "pre-existing unstaged change\n")

	baseline, err := ReadBaseline(ctx, root)
	if err != nil || baseline == "" || baseline == head || strings.Contains(baseline, "pre-existing") {
		t.Fatalf("ReadBaseline = %q, %v, want an opaque fingerprint", baseline, err)
	}
	if got, err := Check(ctx, root, "read", nil); got != head || err != nil {
		t.Fatalf("Check(read) = %q, %v, want the current commit %q", got, err, head)
	}
	writeFixture(t, filepath.Join(root, "notes"), "new untracked file\n")
	if err := VerifyRead(ctx, root, baseline); err != nil {
		t.Fatalf("VerifyRead rejected unchanged tracked edits: %v", err)
	}
	if current, err := ReadBaseline(ctx, root); current != baseline || err != nil {
		t.Fatalf("fingerprint changed with untracked files: %q, %v", current, err)
	}

	writeFixture(t, tracked, "changed unstaged content\n")
	if err := VerifyRead(ctx, root, baseline); err == nil {
		t.Fatal("VerifyRead accepted a changed unstaged diff")
	}
	writeFixture(t, tracked, "pre-existing unstaged change\n")
	runGit(t, root, "add", "--", "tracked")
	if err := VerifyRead(ctx, root, baseline); err == nil {
		t.Fatal("VerifyRead accepted changed staging with unchanged working file content")
	}
}

func TestReadBaselineDetectsBinaryAndHeadChanges(t *testing.T) {
	ctx := context.Background()
	root, _ := repository(t)
	blob := filepath.Join(root, "blob")
	writeFixture(t, blob, "\x00initial\x01")
	runGit(t, root, "add", "--", "blob")
	runGit(t, root, "commit", "-m", "Add binary fixture")
	writeFixture(t, blob, "\x00pre-existing\x02")
	baseline, err := ReadBaseline(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, blob, "\x00after\x03")
	if err := VerifyRead(ctx, root, baseline); err == nil {
		t.Fatal("VerifyRead accepted changed binary content")
	}

	writeFixture(t, blob, "\x00initial\x01")
	clean, err := ReadBaseline(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "commit", "--allow-empty", "-m", "Advance clean HEAD")
	if err := VerifyRead(ctx, root, clean); err == nil {
		t.Fatal("VerifyRead accepted a changed HEAD with identical diff")
	}
}

func TestReadBaselineHandlesNonGitAndUnbornCheckouts(t *testing.T) {
	ctx := context.Background()
	root := tempDir(t)
	baseline, err := ReadBaseline(ctx, root)
	if err != nil || baseline == "" {
		t.Fatalf("non-Git baseline = %q, %v", baseline, err)
	}
	writeFixture(t, filepath.Join(root, "notes"), "non-Git file\n")
	if err := VerifyRead(ctx, root, baseline); err != nil {
		t.Fatalf("non-Git VerifyRead: %v", err)
	}
	runGit(t, root, "init", "--template=", "-b", "main")
	gitBaseline, err := ReadBaseline(ctx, root)
	if err != nil || gitBaseline == baseline {
		t.Fatalf("unborn Git baseline = %q, %v", gitBaseline, err)
	}
	runGit(t, root, "add", "--", "notes")
	if err := VerifyRead(ctx, root, gitBaseline); err == nil {
		t.Fatal("VerifyRead accepted a newly staged file in an unborn checkout")
	}
}

func TestReadBaselineTracksSubmoduleEdits(t *testing.T) {
	ctx := context.Background()
	root, _ := repository(t)
	source, _ := repository(t)
	runGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", source, "sub")
	runGit(t, root, "commit", "-m", "Add submodule fixture")
	sub := filepath.Join(root, "sub")
	tracked := filepath.Join(sub, "tracked")
	writeFixture(t, tracked, "existing submodule draft\n")
	baseline, err := ReadBaseline(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(sub, "notes"), "untracked submodule notes\n")
	if err := VerifyRead(ctx, root, baseline); err != nil {
		t.Fatalf("VerifyRead rejected unchanged submodule draft: %v", err)
	}
	writeFixture(t, tracked, "changed submodule draft\n")
	if err := VerifyRead(ctx, root, baseline); err == nil {
		t.Fatal("VerifyRead accepted changed tracked content in the submodule")
	}
}
