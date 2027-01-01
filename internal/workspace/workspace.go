// Package workspace prepares and verifies Git worktrees used by team members.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const ownerFile = "agenta-owner"

type checkout struct {
	root   string
	common string
	admin  string
}

func canonicalDir(path string) (string, error) {
	if path == "" {
		return "", errors.New("workspace directory is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace %q is not a directory", dir)
	}
	return dir, nil
}

func gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	argv := append([]string{"--no-pager", "--no-replace-objects", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)
	cmd := exec.CommandContext(ctx, "git", argv...)
	cmd.Dir = dir
	// Select the repository through dir, even when an agent runs under a Git hook.
	for _, env := range os.Environ() {
		name, _, _ := strings.Cut(env, "=")
		switch name {
		case "GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
			"GIT_GRAFT_FILE", "GIT_SHALLOW_FILE", "GIT_CEILING_DIRECTORIES",
			"GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT":
			continue
		}
		cmd.Env = append(cmd.Env, env)
	}
	cmd.Env = append(cmd.Env, "LC_ALL=C", "GIT_OPTIONAL_LOCKS=0")
	return cmd
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := gitCommand(ctx, dir, args...)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func insideCheckout(ctx context.Context, dir string) (bool, error) {
	inside, err := git(ctx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return false, nil
		}
		return false, err
	}
	return inside == "true", nil
}

func repositoryAt(ctx context.Context, dir string) (checkout, error) {
	var result checkout
	for _, field := range []struct {
		flag string
		dest *string
	}{
		{"--show-toplevel", &result.root},
		{"--git-common-dir", &result.common},
		{"--git-dir", &result.admin},
	} {
		path, err := git(ctx, dir, "rev-parse", "--path-format=absolute", field.flag)
		if err != nil {
			return checkout{}, err
		}
		resolved, err := canonicalDir(path)
		if err != nil {
			return checkout{}, err
		}
		*field.dest = resolved
	}
	return result, nil
}

func validMode(mode string) bool {
	return mode == "read" || mode == "write"
}

func validComponent(s string) bool {
	if len(s) == 0 || len(s) > 64 || s[0] == '-' || s[0] == '_' {
		return false
	}
	for _, c := range s {
		valid := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !valid {
			return false
		}
	}
	return true
}

func gitExit(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

func checkoutStatus(ctx context.Context, dir string, untracked string) error {
	status, err := git(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files="+untracked, "--ignore-submodules=none")
	if err != nil {
		return err
	}
	if status != "" {
		return fmt.Errorf("workspace %q has uncommitted changes", dir)
	}
	return nil
}

func physicalSubdirectory(base string, components ...string) (string, error) {
	for _, component := range components {
		base = filepath.Join(base, component)
		if err := os.Mkdir(base, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		info, err := os.Lstat(base)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", fmt.Errorf("worktree parent %q must be a real directory", base)
		}
	}
	return base, nil
}

func lockRepository(ctx context.Context, common string) (*os.File, error) {
	path := filepath.Join(common, "agenta-workspace.lock")
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return lock, nil
		} else if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = lock.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = lock.Close()
			return nil, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func existingWorktree(ctx context.Context, dir, common, branch, owner string) error {
	base, err := worktreeOriginalBase(ctx, dir, common, branch, owner)
	if err != nil {
		return err
	}
	_, err = Check(ctx, dir, "write", []string{base})
	return err
}

func worktreeOriginalBase(ctx context.Context, dir, common, branch, owner string) (string, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("existing worktree path %q is not a real directory", dir)
	}
	tree, err := repositoryAt(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("inspect existing worktree: %w", err)
	}
	if tree.root != dir || tree.common != common || tree.admin == common {
		return "", fmt.Errorf("existing path %q is not an Agenta worktree for this repository", dir)
	}
	ref, err := git(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil || ref != "refs/heads/"+branch {
		return "", fmt.Errorf("existing worktree %q is not on %s", dir, branch)
	}
	marker := filepath.Join(tree.admin, ownerFile)
	info, err = os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 256 {
		return "", fmt.Errorf("existing worktree %q has no Agenta ownership record", dir)
	}
	owned, err := os.ReadFile(marker)
	if err != nil {
		return "", err
	}
	recordedBranch, recordedBase, ok := strings.Cut(strings.TrimSuffix(string(owned), "\n"), "\n")
	if ok && owner != "" {
		var recordedOwner string
		recordedBase, recordedOwner, ok = strings.Cut(recordedBase, "\n")
		ok = ok && recordedOwner == owner
	}
	if !ok || recordedBranch != branch || !commitID(recordedBase) {
		return "", fmt.Errorf("existing worktree %q has a different Agenta ownership record", dir)
	}
	return recordedBase, nil
}

// Prepare returns the shared read directory or creates a dedicated write worktree
// rooted at the source checkout's current commit. It never moves an existing ref.
func Prepare(ctx context.Context, root, team, member, mode string) (string, error) {
	return prepare(ctx, root, team, member, mode, "", nil)
}

// PrepareNamed uses a task title for a new write worktree. Existing worktrees
// retain their paths when the worker takes a new task.
func PrepareNamed(ctx context.Context, root, team, member, mode, title string) (string, error) {
	return prepare(ctx, root, team, member, mode, titleSlug(title), nil)
}

const maxWorktreeSlug = 36

func titleSlug(title string) string {
	words := strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
	if len(words) == 0 {
		return "worker"
	}
	if len(words[0]) > maxWorktreeSlug {
		return words[0][:maxWorktreeSlug]
	}
	name := words[0]
	for _, word := range words[1:] {
		if len(name)+1+len(word) > maxWorktreeSlug {
			break
		}
		name += "-" + word
	}
	return name
}

type worktreeLocation struct {
	path, branch, owner string
}

func realDirectoryExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("worktree parent %q must be a real directory", path)
	}
	return true, nil
}

// workerLocation runs under the repository lock. A reservation ties the
// readable name to the worker across retries, even when the next title differs.
func workerLocation(ctx context.Context, source checkout, parent, team, member, name string) (worktreeLocation, error) {
	legacyParent := filepath.Join(parent, team)
	legacy := worktreeLocation{
		path:   filepath.Join(legacyParent, member),
		branch: "agenta/" + team + "/" + member,
	}
	exists, err := realDirectoryExists(legacyParent)
	if err != nil {
		return worktreeLocation{}, err
	}
	if exists {
		if _, err := os.Lstat(legacy.path); !errors.Is(err, os.ErrNotExist) {
			return legacy, err
		}
	}

	const reservations = "agenta-workers"
	reservationRoot := filepath.Join(source.common, reservations)
	reservationDir := filepath.Join(reservationRoot, team)
	index := filepath.Join(reservationDir, member)
	location := func(slug string) worktreeLocation {
		return worktreeLocation{path: filepath.Join(parent, slug), branch: "agenta/" + slug, owner: team + "/" + member}
	}
	slug, err := readReservation(reservationRoot, reservationDir, index)
	if err != nil {
		return worktreeLocation{}, err
	}
	if slug != "" {
		return location(slug), nil
	}
	if name == "" {
		_, err := physicalSubdirectory(parent, team)
		return legacy, err
	}
	if _, err := physicalSubdirectory(source.common, reservations, team); err != nil {
		return worktreeLocation{}, err
	}
	for n := 1; n <= 1000; n++ {
		candidate := name
		if n > 1 {
			suffix := "-" + strconv.Itoa(n)
			candidate = strings.TrimRight(name[:min(len(name), maxWorktreeSlug-len(suffix))], "-") + suffix
		}
		selected := location(candidate)
		if _, err := os.Lstat(selected.path); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return worktreeLocation{}, err
		}
		// Also match child refs that conflict with creating this ref.
		existing, err := git(ctx, source.root, "for-each-ref", "--count=1", "--format=%(refname)", "refs/heads/"+selected.branch)
		if err != nil {
			return worktreeLocation{}, err
		}
		if existing == "" {
			return selected, writeReservation(index, candidate)
		}
	}
	return worktreeLocation{}, fmt.Errorf("no free Agenta worktree name for %q", name)
}

func readReservation(root, dir, path string) (string, error) {
	for _, parent := range []string{root, dir} {
		if exists, err := realDirectoryExists(parent); err != nil || !exists {
			return "", err
		}
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("invalid Agenta worktree reservation")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxWorktreeSlug+2))
	if err != nil {
		return "", err
	}
	slug := strings.TrimSuffix(string(data), "\n")
	if slug != titleSlug(slug) {
		return "", errors.New("invalid Agenta worktree reservation name")
	}
	return slug, nil
}

func writeReservation(path, name string) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".worktree-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	_, writeErr := fmt.Fprintln(temp, name)
	if err := errors.Join(writeErr, temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

func prepare(ctx context.Context, root, team, member, mode, name string, transferred *Transfer) (string, error) {
	if !validMode(mode) {
		return "", fmt.Errorf("invalid workspace mode %q", mode)
	}
	dir, err := canonicalDir(root)
	if err != nil || mode == "read" {
		return dir, err
	}
	if !validComponent(team) || !validComponent(member) {
		return "", errors.New("team and member must be path-safe names")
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

	parent, err := physicalSubdirectory(source.common, "wtm", "agenta")
	if err != nil {
		return "", err
	}
	location, err := workerLocation(ctx, source, parent, team, member, name)
	if err != nil {
		return "", err
	}
	target, branch := location.path, location.branch
	if transferred != nil {
		if err := transferred.verify(ctx, source.root); err != nil {
			return "", err
		}
	}
	if _, err := os.Lstat(target); err == nil {
		if err := existingWorktree(ctx, target, source.common, branch, location.owner); err != nil {
			return "", err
		}
		return target, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	base, err := git(ctx, dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	start := base
	if transferred != nil {
		base, start = transferred.Base, transferred.Commit
	}
	if _, err := git(ctx, dir, "worktree", "add", "--lock", "--reason", "Agenta session", "-b", branch, "--", target, start); err != nil {
		return "", err
	}
	worker, err := repositoryAt(ctx, target)
	if err != nil {
		return "", err
	}
	marker, err := os.OpenFile(filepath.Join(worker.admin, ownerFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	record := branch + "\n" + base
	if location.owner != "" {
		record += "\n" + location.owner
	}
	_, writeErr := fmt.Fprintln(marker, record)
	if err := errors.Join(writeErr, marker.Close()); err != nil {
		return "", err
	}
	return target, nil
}

func commitID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, c := range value {
		valid := c >= '0' && c <= '9' || c >= 'a' && c <= 'f'
		if !valid {
			return false
		}
	}
	return true
}

// Check returns the current commit after checking prerequisites. Write
// workspaces must be clean.
func Check(ctx context.Context, dir, mode string, commits []string) (string, error) {
	if !validMode(mode) {
		return "", fmt.Errorf("invalid workspace mode %q", mode)
	}
	canonical, err := canonicalDir(dir)
	if err != nil {
		return "", err
	}
	inside, err := insideCheckout(ctx, canonical)
	if err != nil {
		return "", err
	}
	if !inside {
		if mode == "read" && len(commits) == 0 {
			return "", nil
		}
		return "", errors.New("workspace must be a Git checkout")
	}

	head, err := git(ctx, canonical, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	if mode == "write" {
		if err := checkoutStatus(ctx, canonical, "all"); err != nil {
			return "", err
		}
	}
	for _, commit := range commits {
		if !commitID(commit) || len(commit) != len(head) {
			return "", fmt.Errorf("prerequisite %q must be a full commit SHA", commit)
		}
		kind, err := git(ctx, canonical, "cat-file", "-t", commit)
		if err != nil {
			return "", fmt.Errorf("inspect prerequisite %s: %w", commit, err)
		}
		if kind != "commit" {
			return "", fmt.Errorf("prerequisite %s is not a Git commit", commit)
		}
		if _, err := git(ctx, canonical, "merge-base", "--is-ancestor", commit, head); err != nil {
			if gitExit(err, 1) {
				return "", fmt.Errorf("prerequisite %s is not an ancestor of %s", commit, head)
			}
			return "", err
		}
	}
	return head, nil
}

// Verify checks the handoff without staging or changing files. Write handoffs
// must contain a clean, signed-off commit with base as its only parent.
func Verify(ctx context.Context, dir, mode, base string) (string, error) {
	head, err := Check(ctx, dir, mode, nil)
	if err != nil {
		return "", err
	}
	if mode == "read" {
		if head != base {
			return "", errors.New("shared workspace HEAD changed during a read task")
		}
		if head != "" {
			if err := checkoutStatus(ctx, dir, "no"); err != nil {
				return "", err
			}
		}
		return "", nil
	}
	if !commitID(base) || len(base) != len(head) {
		return "", errors.New("write task requires a full base commit SHA")
	}
	parents, err := git(ctx, dir, "rev-list", "--parents", "-n", "1", head)
	if err != nil {
		return "", err
	}
	if ids := strings.Fields(parents); len(ids) != 2 || ids[1] != base {
		return "", fmt.Errorf("write task must leave exactly one commit on top of %s", base)
	}
	trailers, err := git(ctx, dir, "log", "--no-show-signature", "-1", "--format=%(trailers:key=Signed-off-by,valueonly,unfold)", head, "--")
	if err != nil {
		return "", err
	}
	for _, trailer := range strings.Split(trailers, "\n") {
		if validSignoff(trailer) {
			return head, nil
		}
	}
	return "", fmt.Errorf("commit %s lacks a valid Signed-off-by trailer", head)
}

// CommitTree identifies content independently of amend metadata.
func CommitTree(ctx context.Context, dir, commit string) (string, error) {
	if !commitID(commit) {
		return "", errors.New("invalid candidate commit")
	}
	return git(ctx, dir, "rev-parse", "--verify", commit+"^{tree}")
}

func validSignoff(value string) bool {
	name, address, ok := strings.Cut(strings.TrimSpace(value), " <")
	if !ok || name == "" || !strings.HasSuffix(address, ">") {
		return false
	}
	email := strings.TrimSuffix(address, ">")
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Address == email
}
