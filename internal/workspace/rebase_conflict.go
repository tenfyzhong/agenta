package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

type rebaseConflict struct {
	Files        []string
	Index        string
	ResolvedTree string
}

func (b *rebaseBatch) applyInWorktree(ctx context.Context, tree checkout, original string) (string, *Conflict, error) {
	branch, head, err := Target(ctx, tree.root)
	if err != nil {
		return "", nil, err
	}
	if branch != "" {
		return "", nil, errors.New("Agenta rebase worktree is no longer detached")
	}
	active, err := realDirectoryExists(filepath.Join(tree.admin, "rebase-merge"))
	if err != nil {
		return "", nil, err
	}
	if active {
		return b.resumeConflict(ctx, tree, original, head)
	}
	if err := cleanRebaseCheckout(ctx, tree); err != nil {
		return "", nil, err
	}
	if b.state.Conflict != nil || (head != b.state.Head && head != original) {
		return b.finishedRebase(ctx, tree, original, head)
	}
	if err := rebaseGit(ctx, tree.root, "--merge", "--no-fork-point", "--no-update-refs", "--no-rebase-merges",
		"--no-autosquash", "--no-autostash", "--reapply-cherry-picks", "--empty=keep",
		"--onto", b.state.Head, b.parents[original], original); err != nil {
		if active, _ := realDirectoryExists(filepath.Join(tree.admin, "rebase-merge")); active {
			applied, conflict, resumeErr := b.resumeConflict(ctx, tree, original, "")
			if resumeErr != nil && conflict == nil {
				resumeErr = errors.Join(resumeErr, err)
			}
			return applied, conflict, resumeErr
		}
		return "", nil, err
	}
	return b.finishedRebase(ctx, tree, original, "")
}

func cleanRebaseCheckout(ctx context.Context, tree checkout) error {
	if err := integrationCheckoutReady(ctx, tree); err != nil {
		return err
	}
	return noUntrackedRebaseFiles(ctx, tree.root)
}

func noUntrackedRebaseFiles(ctx context.Context, dir string) error {
	other, err := git(ctx, dir, "ls-files", "--others", "-z")
	if err != nil {
		return err
	}
	if other != "" {
		return errors.New("Agenta rebase worktree contains untracked or ignored files")
	}
	return nil
}

func (b *rebaseBatch) finishedRebase(ctx context.Context, tree checkout, original, head string) (string, *Conflict, error) {
	details := b.conflictDetails(original)
	if head == "" {
		branch, tip, err := Target(ctx, tree.root)
		if err != nil {
			return "", details, err
		}
		if branch != "" {
			return "", details, errors.New("Agenta rebase worktree is no longer detached")
		}
		head = tip
	}
	if b.state.Conflict != nil {
		expected := b.state.Conflict.ResolvedTree
		actual, err := git(ctx, tree.root, "rev-parse", "--verify", "HEAD^{tree}")
		if err != nil {
			return "", details, err
		}
		if expected == "" || actual != expected {
			return "", details, errors.New("Agenta rebase no longer matches the verified conflict resolution")
		}
	}
	if err := cleanRebaseCheckout(ctx, tree); err != nil {
		return "", details, err
	}
	if b.state.Conflict != nil && head == b.state.Head {
		// Git can drop a conflict resolved to the current tree despite
		// --empty=keep. Record that verified resolution without losing its
		// author, message or sign-off.
		if _, err := git(ctx, tree.root, "commit", "--allow-empty", "-C", original); err != nil {
			return "", details, err
		}
		tip, err := git(ctx, tree.root, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil {
			return "", details, err
		}
		head = tip
	}
	if err := checkRebasedCommit(ctx, tree.root, b.state.Head, original, head); err != nil {
		return "", details, err
	}
	return head, nil, nil
}

func (b *rebaseBatch) resumeConflict(ctx context.Context, tree checkout, original, head string) (string, *Conflict, error) {
	if head == "" {
		branch, tip, err := Target(ctx, tree.root)
		if err != nil {
			return "", nil, err
		}
		if branch != "" {
			return "", nil, errors.New("Agenta rebase worktree is no longer detached")
		}
		head = tip
	}
	if err := b.verifyRebaseInProgress(ctx, tree, original, head); err != nil {
		return "", b.conflictDetails(original), err
	}
	files, err := unmergedPaths(ctx, tree.root)
	if err != nil {
		return "", nil, err
	}
	if b.state.Conflict == nil {
		if len(files) == 0 {
			return "", nil, errors.New("Git rebase stopped without an identifiable file conflict")
		}
		index, err := conflictIndex(ctx, tree.root, files)
		if err != nil {
			return "", nil, err
		}
		b.state.Conflict = &rebaseConflict{Files: files, Index: index}
		if err := b.save(); err != nil {
			return "", nil, err
		}
	}
	details := b.conflictDetails(original)
	if len(files) != 0 {
		return "", details, fmt.Errorf("worker commit %s has unresolved rebase conflicts", original)
	}
	if err := b.verifyResolution(ctx, tree.root); err != nil {
		return "", details, err
	}
	stagedTree, err := git(ctx, tree.root, "write-tree")
	if err != nil {
		return "", details, err
	}
	b.state.Conflict.ResolvedTree = stagedTree
	if err := b.save(); err != nil {
		return "", details, err
	}
	if err := rebaseGit(ctx, tree.root, "--continue"); err != nil {
		return "", details, err
	}
	return b.finishedRebase(ctx, tree, original, "")
}

func (b *rebaseBatch) verifyRebaseInProgress(ctx context.Context, tree checkout, original, head string) error {
	if head != b.state.Head {
		return errors.New("Agenta rebase worktree has an unexpected HEAD")
	}
	for name, expected := range map[string]string{
		"head-name": "detached HEAD", "onto": b.state.Head, "orig-head": original,
	} {
		data, err := readRebaseFile(filepath.Join(tree.admin, "rebase-merge", name))
		if err != nil || strings.TrimSpace(string(data)) != expected {
			return fmt.Errorf("Agenta rebase has unexpected Git state in %s", name)
		}
	}
	stopped, err := git(ctx, tree.root, "rev-parse", "--verify", "REBASE_HEAD")
	if err != nil || stopped != original {
		return errors.New("Agenta rebase stopped on an unexpected commit")
	}
	todo, err := readRebaseFile(filepath.Join(tree.admin, "rebase-merge", "git-rebase-todo"))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(todo), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			return errors.New("Agenta rebase has unexpected pending Git operations")
		}
	}
	return nil
}

func (b *rebaseBatch) verifyResolution(ctx context.Context, dir string) error {
	current, err := conflictIndex(ctx, dir, b.state.Conflict.Files)
	if err != nil {
		return err
	}
	if current != b.state.Conflict.Index {
		return errors.New("rebase resolution changed the staged contents of paths outside the conflict")
	}
	if _, err := git(ctx, dir, "diff", "--quiet", "--no-ext-diff", "--"); err != nil {
		return errors.New("stage all conflict resolutions and remove unrelated unstaged changes")
	}
	if err := noUntrackedRebaseFiles(ctx, dir); err != nil {
		return err
	}
	args := []string{"--literal-pathspecs", "diff", "--cached", "--check", "--"}
	_, err = git(ctx, dir, append(args, b.state.Conflict.Files...)...)
	if err != nil {
		return fmt.Errorf("check staged conflict resolution: %w", err)
	}
	return nil
}

func unmergedPaths(ctx context.Context, dir string) ([]string, error) {
	out, err := git(ctx, dir, "diff", "--name-only", "--diff-filter=U", "-z", "--")
	if err != nil || out == "" {
		return nil, err
	}
	paths := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for _, path := range paths {
		if path == "." || !filepath.IsLocal(path) || !utf8.ValidString(path) {
			return nil, errors.New("Git reported an invalid conflict path")
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func conflictIndex(ctx context.Context, dir string, files []string) (string, error) {
	out, err := git(ctx, dir, "ls-files", "--stage", "-z")
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	for _, entry := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		_, path, ok := strings.Cut(entry, "\t")
		if !ok {
			if entry == "" {
				continue
			}
			return "", errors.New("unexpected Git index entry")
		}
		if !slices.Contains(files, path) {
			_, _ = io.WriteString(digest, entry+"\x00")
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func rebaseGit(ctx context.Context, dir string, args ...string) error {
	command := gitCommand(ctx, dir, append([]string{"-c", "rerere.enabled=false", "rebase"}, args...)...)
	command.Env = append(command.Env, "GIT_EDITOR=true", "GIT_SEQUENCE_EDITOR=true")
	out, err := command.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("git rebase: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

const maxRebaseMetadata = 8 << 20

func privateRebasePath(root string, names ...string) (string, error) {
	for _, name := range names {
		root = filepath.Join(root, name)
		if err := os.Mkdir(root, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		info, err := os.Lstat(root)
		if err != nil {
			return "", err
		}
		if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			return "", errors.New("Agenta rebase metadata must be a private directory")
		}
	}
	return root, nil
}

func readRebaseFile(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("invalid Agenta rebase metadata file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxRebaseMetadata+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRebaseMetadata {
		return nil, errors.New("Agenta rebase metadata file is too large")
	}
	return data, nil
}

func loadRebaseState(path string, state *rebaseState) (bool, error) {
	data, err := readRebaseFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(data, state); err != nil {
		return false, fmt.Errorf("read Agenta rebase checkpoint: %w", err)
	}
	return true, nil
}

func (b *rebaseBatch) save() error {
	temp, err := os.CreateTemp(filepath.Dir(b.metadata), "state-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	writeErr := json.NewEncoder(temp).Encode(b.state)
	if writeErr == nil {
		writeErr = temp.Sync()
	}
	if err := errors.Join(writeErr, temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), b.metadata)
}
