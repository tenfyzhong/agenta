package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Target returns the full local branch ref and HEAD commit for the checkout.
// A detached checkout has an empty branch ref.
func Target(ctx context.Context, dir string) (branch, head string, err error) {
	if dir == "" {
		return "", "", errors.New("workspace directory is required")
	}
	branch, err = git(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil && !gitExit(err, 1) {
		return "", "", err
	}
	if branch != "" && !strings.HasPrefix(branch, "refs/heads/") {
		return "", "", errors.New("Git HEAD does not point to a local branch")
	}
	head, err = git(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", "", err
	}
	return branch, head, nil
}

// WriteTarget captures a destination before creating any write workers.
func WriteTarget(ctx context.Context, dir string) (string, string, error) {
	branch, head, err := Target(ctx, dir)
	if err == nil {
		err = checkWorkingBranch(branch)
	}
	return branch, head, err
}

func checkWorkingBranch(branch string) error {
	switch branch {
	case "", "refs/heads/main", "refs/heads/master":
		return errors.New("automatic integration requires a working branch other than main or master")
	}
	return nil
}

// Contains verifies that the recorded target contains the exact worker commit.
// It also works when the user manually integrates into a protected branch.
func Contains(ctx context.Context, dir, branch, base, commit string) error {
	head, err := integrationHead(ctx, dir, branch, base)
	if err != nil {
		return err
	}
	if err := requireCommit(ctx, dir, commit, head); err != nil {
		return err
	}
	contains, err := isAncestor(ctx, dir, commit, head)
	if err != nil {
		return err
	}
	if !contains {
		return fmt.Errorf("worker commit %s is not in the target history", commit)
	}
	return checkTarget(ctx, dir, branch, head)
}

// Integrate stages the complete batch as Git objects before fast-forwarding
// the target checkout once. Conflicts leave the checkout and refs unchanged.
func Integrate(ctx context.Context, dir, branch, base string, commits []string) (string, error) {
	if err := checkWorkingBranch(branch); err != nil {
		return "", err
	}
	dir, err := canonicalDir(dir)
	if err != nil {
		return "", err
	}
	source, err := repositoryAt(ctx, dir)
	if err != nil {
		return "", err
	}
	lock, err := lockRepository(ctx, source.common)
	if err != nil {
		return "", err
	}
	defer func() { _ = lock.Close() }()

	head, err := integrationHead(ctx, source.root, branch, base)
	if err != nil {
		return "", err
	}
	if err := integrationCheckoutReady(ctx, source); err != nil {
		return "", err
	}
	if err := checkBatchAncestry(ctx, source.root, head, commits); err != nil {
		return "", err
	}
	result := head
	for _, commit := range commits {
		result, err = integrateCommit(ctx, source.root, result, commit)
		if err != nil {
			return "", err
		}
	}
	if result == head {
		return head, checkTarget(ctx, source.root, branch, head)
	}
	// Check for paths Git would overwrite, including ignored local files.
	if _, err := git(ctx, source.root, "read-tree", "--dry-run", "-m", "-u", head, result); err != nil {
		return "", fmt.Errorf("preflight integration: %w", err)
	}
	if err := integrationCheckoutReady(ctx, source); err != nil {
		return "", err
	}
	if err := checkTarget(ctx, source.root, branch, head); err != nil {
		return "", err
	}
	if _, err := git(ctx, source.root, "merge", "--ff-only", "--no-squash", "--no-autostash", "--no-overwrite-ignore", "--no-edit", "--no-stat", "--", result); err != nil {
		return "", err
	}
	return result, checkTarget(ctx, source.root, branch, result)
}

func integrationHead(ctx context.Context, dir, branch, base string) (string, error) {
	actual, head, err := Target(ctx, dir)
	if err != nil {
		return "", err
	}
	if branch != actual {
		return "", fmt.Errorf("Git checkout is on %q, expected %q", actual, branch)
	}
	if err := requireCommit(ctx, dir, base, head); err != nil {
		return "", err
	}
	contains, err := isAncestor(ctx, dir, base, head)
	if err != nil {
		return "", err
	}
	if !contains {
		return "", fmt.Errorf("recorded base %s is not in the target history", base)
	}
	return head, nil
}

func checkTarget(ctx context.Context, dir, branch, head string) error {
	actual, tip, err := Target(ctx, dir)
	if err != nil {
		return err
	}
	if branch != actual || head != tip {
		return errors.New("target checkout changed during integration")
	}
	return nil
}

func integrationCheckoutReady(ctx context.Context, source checkout) error {
	for _, operation := range []string{
		"MERGE_HEAD", "MERGE_AUTOSTASH", "CHERRY_PICK_HEAD", "REVERT_HEAD",
		"rebase-merge", "rebase-apply", "sequencer", "BISECT_LOG", "SQUASH_MSG",
		"index.lock", "HEAD.lock",
	} {
		if _, err := os.Lstat(filepath.Join(source.admin, operation)); err == nil {
			return fmt.Errorf("target checkout has an unfinished Git operation (%s)", operation)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return checkoutStatus(ctx, source.root, "all")
}

func requireCommit(ctx context.Context, dir, commit, head string) error {
	if !commitID(commit) || len(commit) != len(head) {
		return errors.New("integration requires full Git commit IDs")
	}
	kind, err := git(ctx, dir, "cat-file", "-t", commit)
	if err != nil {
		return err
	}
	if kind != "commit" {
		return fmt.Errorf("%s is not a Git commit", commit)
	}
	return nil
}

func isAncestor(ctx context.Context, dir, older, newer string) (bool, error) {
	if older == newer {
		return true, nil
	}
	_, err := git(ctx, dir, "merge-base", "--is-ancestor", older, newer)
	if gitExit(err, 1) {
		return false, nil
	}
	return err == nil, err
}

func checkBatchAncestry(ctx context.Context, dir, head string, commits []string) error {
	if len(commits) == 0 {
		return nil
	}
	eligible := make(map[string]bool, len(commits))
	for _, commit := range commits {
		if eligible[commit] {
			continue
		}
		if err := requireCommit(ctx, dir, commit, head); err != nil {
			return err
		}
		eligible[commit] = true
	}
	args := []string{"rev-list", "--max-count=" + strconv.Itoa(len(eligible)+1)}
	args = append(args, commits...)
	args = append(args, "--not", head, "--")
	reachable, err := git(ctx, dir, args...)
	if err != nil {
		return err
	}
	for _, commit := range strings.Fields(reachable) {
		if !eligible[commit] {
			return fmt.Errorf("worker history contains an unapproved commit %s", commit)
		}
	}
	return nil
}

func integrateCommit(ctx context.Context, dir, head, worker string) (string, error) {
	contained, err := isAncestor(ctx, dir, worker, head)
	if err != nil || contained {
		return head, err
	}
	fastForward, err := isAncestor(ctx, dir, head, worker)
	if err != nil || fastForward {
		return worker, err
	}
	tree, err := git(ctx, dir, "merge-tree", "--write-tree", "--no-messages", head, worker)
	if gitExit(err, 1) {
		return "", fmt.Errorf("worker commit %s conflicts with the target or another worker", worker)
	} else if err != nil {
		return "", err
	}
	if !commitID(tree) || len(tree) != len(head) {
		return "", errors.New("unexpected Git merge tree")
	}
	ident, err := git(ctx, dir, "var", "GIT_COMMITTER_IDENT")
	if err != nil {
		return "", err
	}
	emailEnd := strings.LastIndex(ident, "> ")
	if emailEnd < 0 || !validSignoff(ident[:emailEnd+1]) {
		return "", errors.New("configure a Git committer name and email for automatic integration")
	}
	return git(ctx, dir, "commit-tree", tree, "-p", head, "-p", worker,
		"-m", "Integrate Agenta worker commit "+worker[:12], "-m", "Signed-off-by: "+ident[:emailEnd+1])
}
