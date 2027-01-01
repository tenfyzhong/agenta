package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Transfer is a Git snapshot with the original assignment base.
type Transfer struct {
	Base, Commit string
}

func (s Transfer) verify(ctx context.Context, dir string) error {
	if !commitID(s.Base) || !commitID(s.Commit) {
		return errors.New("transfer requires an exact base and snapshot commit")
	}
	parents, err := git(ctx, dir, "rev-list", "--parents", "-n", "1", s.Commit)
	if err != nil {
		return err
	}
	fields := strings.Fields(parents)
	if len(fields) == 0 || fields[0] != s.Commit || (s.Commit != s.Base && (len(fields) != 2 || fields[1] != s.Base)) {
		return errors.New("checkpoint must be based directly on the original task base")
	}
	return nil
}

// PrepareTransfer seeds a fresh isolated worktree from an immutable checkpoint.
func PrepareTransfer(ctx context.Context, root, team, member, title string, snapshot Transfer) (string, error) {
	return prepare(ctx, root, team, member, "write", titleSlug(title), &snapshot)
}

// CaptureTransfer uses a temporary index. It includes tracked and non-ignored
// untracked changes while preserving the source HEAD, index and working files.
func CaptureTransfer(ctx context.Context, root, dir, base, reference string) (*Transfer, error) {
	if !validComponent(reference) || !commitID(base) {
		return nil, errors.New("invalid checkpoint ref or base")
	}
	source, err := repositoryAt(ctx, root)
	if err != nil {
		return nil, err
	}
	worker, err := repositoryAt(ctx, dir)
	if err != nil {
		return nil, err
	}
	if worker.common != source.common || worker.root == source.root {
		return nil, errors.New("checkpoint requires an isolated Agenta worktree")
	}
	lock, err := lockRepository(ctx, source.common)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	if _, _, err := ownedWorker(ctx, worker); err != nil {
		return nil, err
	}
	if err := checkpointableWorktree(ctx, worker); err != nil {
		return nil, err
	}
	head, err := Check(ctx, worker.root, "read", []string{base})
	if err != nil {
		return nil, err
	}
	temp, err := os.MkdirTemp("", "agenta-checkpoint-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	index := filepath.Join(temp, "index")
	tree, err := checkpointTree(ctx, worker.root, head, index)
	if err != nil {
		return nil, err
	}
	current, err := checkpointTree(ctx, worker.root, head, index)
	if err != nil {
		return nil, err
	}
	currentHead, err := git(ctx, worker.root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	if tree != current || currentHead != head {
		return nil, errors.New("worktree changed while capturing the checkpoint")
	}
	baseTree, err := CommitTree(ctx, worker.root, base)
	if err != nil {
		return nil, err
	}
	saved := &Transfer{Base: base, Commit: base}
	if tree == baseTree {
		return saved, nil
	}
	saved.Commit, err = git(ctx, worker.root, "-c", "user.name=Agenta", "-c", "user.email=agenta@localhost", "-c", "commit.gpgSign=false",
		"commit-tree", tree, "-p", base, "-m", "Agenta task checkpoint")
	if err != nil {
		return nil, err
	}
	if _, err := git(ctx, worker.root, "update-ref", "refs/agenta/checkpoints/"+reference, saved.Commit, ""); err != nil {
		return nil, err
	}
	return saved, nil
}

func checkpointableWorktree(ctx context.Context, worker checkout) error {
	for _, operation := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "sequencer"} {
		_, err := os.Lstat(filepath.Join(worker.admin, operation))
		if err == nil {
			return fmt.Errorf("finish %s before capturing a checkpoint", operation)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	out, err := git(ctx, worker.root, "ls-files", "--unmerged")
	if err != nil {
		return err
	}
	if out != "" {
		return errors.New("resolve the unmerged index before capturing a checkpoint")
	}
	return nil
}

func checkpointTree(ctx context.Context, dir, head, index string) (string, error) {
	run := func(args ...string) (string, error) {
		command := gitCommand(ctx, dir, args...)
		command.Env = append(command.Env, "GIT_INDEX_FILE="+index)
		out, err := command.Output()
		if err != nil {
			return "", fmt.Errorf("capture checkout with git %s: %w", args[0], err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run("read-tree", head); err != nil {
		return "", err
	}
	if _, err := run("add", "--all", "--", "."); err != nil {
		return "", err
	}
	return run("write-tree")
}
