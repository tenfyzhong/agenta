package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// SyncWorker advances a clean Agenta worktree from its verified original
// commit to the root checkout that contains the verified applied commit.
func SyncWorker(ctx context.Context, root, dir, branch, original, applied string) error {
	if err := checkWorkingBranch(branch); err != nil {
		return err
	}
	root, err := canonicalDir(root)
	if err != nil {
		return err
	}
	dir, err = canonicalDir(dir)
	if err != nil {
		return err
	}
	source, err := repositoryAt(ctx, root)
	if err != nil {
		return err
	}
	lock, err := lockRepository(ctx, source.common)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	worker, err := repositoryAt(ctx, dir)
	if err != nil {
		return err
	}
	if worker.root != dir || worker.common != source.common || worker.admin == source.admin {
		return errors.New("worker must be a separate Agenta worktree for the root repository")
	}
	workerBranch, workerBase, err := verifyReusableWorker(ctx, worker)
	if err != nil {
		return err
	}
	if err := integrationCheckoutReady(ctx, worker); err != nil {
		return err
	}

	head, err := integrationHead(ctx, source.root, branch, workerBase)
	if err != nil {
		return err
	}
	if err := requireCommit(ctx, source.root, original, head); err != nil {
		return err
	}
	if err := requireCommit(ctx, source.root, applied, head); err != nil {
		return err
	}
	contains, err := isAncestor(ctx, source.root, applied, head)
	if err != nil {
		return err
	}
	if !contains {
		return fmt.Errorf("applied worker commit %s is not in the root working branch", applied)
	}

	actualBranch, tip, err := Target(ctx, dir)
	if err != nil {
		return err
	}
	if actualBranch != workerBranch {
		return errors.New("worker branch changed while checking reuse")
	}
	if tip != original {
		contains, err := isAncestor(ctx, dir, applied, tip)
		if err != nil {
			return err
		}
		if contains {
			return nil
		}
		return fmt.Errorf("worker HEAD %s differs from the verified original %s", tip, original)
	}
	if tip == head {
		return nil
	}
	fastForward, err := isAncestor(ctx, dir, tip, head)
	if err != nil {
		return err
	}
	if !fastForward {
		if err := protectRebasePaths(ctx, dir, tip, head); err != nil {
			return err
		}
	}
	if _, err := git(ctx, dir, "read-tree", "--dry-run", "-m", "-u", tip, head); err != nil {
		return fmt.Errorf("preflight worker synchronization: %w", err)
	}
	if err := integrationCheckoutReady(ctx, worker); err != nil {
		return err
	}
	if err := checkTarget(ctx, source.root, branch, head); err != nil {
		return err
	}
	if err := checkTarget(ctx, dir, workerBranch, original); err != nil {
		return err
	}
	if fastForward {
		_, err = git(ctx, dir, "merge", "--ff-only", "--no-squash", "--no-autostash", "--no-overwrite-ignore", "--no-edit", "--no-stat", "--", head)
	} else {
		// HEAD is the explicit upstream, so there are no local commits to
		// replay. Keep Git from updating any other refs during the move.
		_, err = git(ctx, dir, "rebase", "--merge", "--no-autostash", "--no-update-refs", "--no-fork-point", "--no-rebase-merges", "--onto", head, original)
	}
	if err != nil {
		return err
	}
	return checkTarget(ctx, dir, workerBranch, head)
}

// Git's rebase checkout may replace ignored files. Check paths that will
// become tracked, including a file that would replace an ignored directory.
func protectRebasePaths(ctx context.Context, dir, oldHead, newHead string) error {
	changes, err := git(ctx, dir, "diff", "--name-status", "-z", "--no-renames", "--diff-filter=ADT", oldHead, newHead, "--")
	if err != nil || changes == "" {
		return err
	}
	fields := strings.Split(strings.TrimSuffix(changes, "\x00"), "\x00")
	if len(fields)%2 != 0 || !strings.HasSuffix(changes, "\x00") {
		return errors.New("unexpected file list in worker rebase")
	}
	removed := make(map[string]bool)
	var added []string
	for i := 0; i+1 < len(fields); i += 2 {
		change, path := fields[i], fields[i+1]
		if !filepath.IsLocal(filepath.FromSlash(path)) {
			return errors.New("unexpected path in worker rebase")
		}
		if change == "D" || change == "T" {
			removed[path] = true
		}
		if change == "A" || change == "T" {
			added = append(added, path)
		}
	}
	for _, path := range added {
		if err := protectRebasePath(dir, path, removed); err != nil {
			return err
		}
	}
	return nil
}

func protectRebasePath(dir, path string, removed map[string]bool) error {
	location := dir
	parts := strings.Split(path, "/")
	for i, part := range parts {
		location = filepath.Join(location, part)
		info, err := os.Lstat(location)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			relative := strings.Join(parts[:i+1], "/")
			if removed[relative] {
				return nil
			}
			return fmt.Errorf("worker synchronization would overwrite %q", relative)
		}
	}
	return filepath.WalkDir(location, func(child string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(dir, child)
		if err != nil {
			return err
		}
		if !removed[filepath.ToSlash(relative)] {
			return fmt.Errorf("worker synchronization would overwrite %q", relative)
		}
		return nil
	})
}

// verifyReusableWorker confines branch movement to Agenta's owned worktrees.
func verifyReusableWorker(ctx context.Context, worker checkout) (branch, base string, err error) {
	branch, base, err = ownedWorker(ctx, worker)
	if err != nil {
		return "", "", err
	}
	_, err = Check(ctx, worker.root, "write", []string{base})
	return branch, base, err
}

func ownedWorker(ctx context.Context, worker checkout) (branch, base string, err error) {
	const notOwned = "worktree has no matching Agenta ownership record"
	parent := filepath.Join(worker.common, "wtm", "agenta")
	path, err := filepath.Rel(parent, worker.root)
	if err != nil || path == "." || !filepath.IsLocal(path) {
		return "", "", errors.New(notOwned)
	}
	marker := filepath.Join(worker.admin, ownerFile)
	info, err := os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 256 {
		return "", "", errors.New(notOwned)
	}
	record, err := os.ReadFile(marker)
	if err != nil {
		return "", "", err
	}
	fields := strings.Split(strings.TrimSuffix(string(record), "\n"), "\n")
	parts := strings.Split(filepath.ToSlash(path), "/")
	const prefix = "agenta/"
	branch = prefix + filepath.ToSlash(path)
	var owner string
	switch {
	case len(parts) == 2 && len(fields) == 2:
		if !validComponent(parts[0]) || !validComponent(parts[1]) {
			return "", "", errors.New(notOwned)
		}
	case len(parts) == 1 && len(fields) == 3:
		owner = fields[2]
		team, member, ok := strings.Cut(owner, "/")
		if !ok || !validComponent(team) || !validComponent(member) {
			return "", "", errors.New(notOwned)
		}
		reservations := filepath.Join(worker.common, "agenta-workers")
		teamDir := filepath.Join(reservations, team)
		name, err := readReservation(reservations, teamDir, filepath.Join(teamDir, member))
		if err != nil {
			return "", "", err
		}
		if name != path {
			return "", "", errors.New(notOwned)
		}
	default:
		return "", "", errors.New(notOwned)
	}
	base, err = worktreeOriginalBase(ctx, worker.root, worker.common, branch, owner)
	if err != nil {
		return "", "", err
	}
	return "refs/heads/" + branch, base, nil
}
