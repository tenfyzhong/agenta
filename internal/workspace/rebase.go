package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// Integration records the exact commits in the resulting target history.
type Integration struct {
	Verification *Verification
	Head         string
	Applied      map[string]string
	Conflict     *Conflict
}

// Verification is the exact detached checkout waiting for combined checks.
type Verification struct {
	Head string `json:"head"`
	Dir  string `json:"dir"`
}

var ErrVerificationRequired = errors.New("verify the combined checkout before integration")

// Conflict identifies the only paths that may be resolved in a worktree.
type Conflict struct {
	Dir    string   `json:"dir"`
	Files  []string `json:"files"`
	Commit string   `json:"commit"`
}

type rebaseState struct {
	Root, Start, Head string
	Applied           map[string]string
	Active            string
	Conflict          *rebaseConflict
	Published         *rebasePublication
}

type rebasePublication struct {
	Start, Head string
	Applied     map[string]string
	Cleanup     []rebaseCleanup
}

type rebaseCleanup struct {
	Key, Head string
}

type rebaseBatch struct {
	source   checkout
	dir      string
	metadata string
	state    rebaseState
	order    []string
	parents  map[string]string
}

// Rebase prepares a linear chain of approved worker changes in a private
// detached worktree, then fast-forwards the original checkout once.
func Rebase(ctx context.Context, dir, branch, base string, commits []string) (Integration, error) {
	return rebase(ctx, dir, branch, base, commits, nil)
}

// RebaseVerified uses the same checkpoint and repository lock as Rebase.
// A target advance changes the proposed tip and invalidates prior evidence.
func RebaseVerified(ctx context.Context, dir, branch, base string, commits []string, approved string) (Integration, error) {
	return rebase(ctx, dir, branch, base, commits, &approved)
}

func rebase(ctx context.Context, dir, branch, base string, commits []string, approved *string) (Integration, error) {
	if err := checkWorkingBranch(branch); err != nil {
		return Integration{}, err
	}
	dir, err := canonicalDir(dir)
	if err != nil {
		return Integration{}, err
	}
	source, err := repositoryAt(ctx, dir)
	if err != nil {
		return Integration{}, err
	}
	lock, err := lockRepository(ctx, source.common)
	if err != nil {
		return Integration{}, err
	}
	defer func() { _ = lock.Close() }()

	head, err := integrationHead(ctx, source.root, branch, base)
	if err != nil {
		return Integration{}, err
	}
	if len(commits) == 0 {
		return Integration{Head: head, Applied: map[string]string{}}, checkTarget(ctx, source.root, branch, head)
	}
	initial, err := loadRebaseBatch(ctx, source, branch, base, head, commits, "")
	if err != nil {
		return Integration{}, err
	}
	if initial.state.Published != nil {
		return initial.publishedResult(ctx, branch, head, commits, approved)
	}
	return initial.publish(ctx, branch, base, head, approved)
}

func (initial *rebaseBatch) publish(ctx context.Context, branch, base, head string, approved *string) (Integration, error) {
	batch := initial
	var applied map[string]string
	var cleanup []rebaseCleanup
	for {
		sameHistory, err := isAncestor(ctx, batch.source.root, batch.state.Start, head)
		if err != nil {
			return Integration{}, err
		}
		if !sameHistory {
			return Integration{}, errors.New("target checkout no longer contains the rebase starting tip")
		}
		if !batch.complete() {
			if err := integrationCheckoutReady(ctx, batch.source); err != nil {
				return Integration{}, err
			}
			// Record the starting tip before creating a private worktree. A
			// dirty checkout can be fixed before it has a checkpoint.
			if err := batch.save(); err != nil {
				return Integration{}, err
			}
			for !batch.complete() {
				original := batch.order[len(batch.state.Applied)]
				if conflict, err := batch.apply(ctx, original); err != nil {
					if conflict != nil {
						for worker, input := range applied {
							if conflict.Commit == input {
								conflict.Commit = worker
								break
							}
						}
					}
					return Integration{Conflict: conflict}, err
				}
			}
		}
		if applied == nil {
			applied = maps.Clone(batch.state.Applied)
		} else {
			for worker, input := range applied {
				applied[worker] = batch.state.Applied[input]
			}
		}
		cleanup = append(cleanup, rebaseCleanup{Key: batch.key(), Head: batch.state.Head})

		present, err := isAncestor(ctx, batch.source.root, batch.state.Head, head)
		if err != nil {
			return Integration{}, err
		}
		if approved != nil && (present || head == batch.state.Start) {
			if result, err := batch.verifyCandidate(ctx, *approved); err != nil {
				return result, err
			}
		}
		switch {
		case present:
			err = checkTarget(ctx, batch.source.root, branch, head)
		case head == batch.state.Start:
			err = publishRebase(ctx, batch.source, branch, head, batch.state.Head)
		default:
			// Another batch or a manual commit advanced the target. Replay
			// the verified resolutions onto that tip in a separate worktree.
			commits := make([]string, 0, len(batch.order))
			for _, original := range batch.order {
				commits = append(commits, batch.state.Applied[original])
			}
			batch, err = loadRebaseBatch(ctx, batch.source, branch, base, head, commits, batch.key())
			if err == nil {
				continue
			}
		}
		if err != nil {
			return Integration{}, err
		}
		initial.state.Published = &rebasePublication{
			Start: batch.state.Start, Head: batch.state.Head, Applied: applied, Cleanup: cleanup,
		}
		// Preserve the flattened mapping before removing any worktrees that
		// still retain intermediate commit objects.
		if err := initial.save(); err != nil {
			return Integration{}, err
		}
		return initial.state.Published.result(ctx, initial.source), nil
	}
}

func loadRebaseBatch(ctx context.Context, source checkout, branch, base, head string, commits []string, previous string) (*rebaseBatch, error) {
	checkoutID, err := filepath.Rel(source.common, source.admin)
	if err != nil {
		return nil, err
	}
	key, _ := json.Marshal([]any{checkoutID, branch, base, commits, previous})
	sum := sha256.Sum256(key)
	directory, err := privateRebasePath(source.common, "agenta-rebases", hex.EncodeToString(sum[:]))
	if err != nil {
		return nil, err
	}
	batch := &rebaseBatch{source: source, dir: filepath.Join(directory, "worktree"), metadata: filepath.Join(directory, "state.json")}
	exists, err := loadRebaseState(batch.metadata, &batch.state)
	if err != nil {
		return nil, err
	}
	if !exists {
		batch.state = rebaseState{Root: source.root, Start: head, Head: head, Applied: make(map[string]string)}
	} else if !commitID(batch.state.Start) || !commitID(batch.state.Head) || batch.state.Applied == nil {
		return nil, errors.New("invalid Agenta rebase checkpoint")
	} else if batch.state.Root != source.root {
		return nil, errors.New("target checkout moved to a different path during integration")
	}
	if batch.state.Published != nil {
		return batch, nil
	}
	if err := checkBatchAncestry(ctx, source.root, batch.state.Start, commits); err != nil {
		return nil, err
	}
	batch.order, batch.parents, err = rebaseOrder(ctx, source.root, commits)
	if err != nil {
		return nil, err
	}
	if err := batch.validate(ctx); err != nil {
		return nil, err
	}
	return batch, nil
}

func rebaseOrder(ctx context.Context, dir string, commits []string) ([]string, map[string]string, error) {
	parents := make(map[string]string, len(commits))
	for _, commit := range commits {
		if _, exists := parents[commit]; exists {
			continue
		}
		save, err := git(ctx, dir, "rev-list", "--parents", "-n", "1", commit)
		if err != nil {
			return nil, nil, err
		}
		ids := strings.Fields(save)
		if len(ids) != 2 || ids[0] != commit {
			return nil, nil, fmt.Errorf("worker commit %s must have exactly one parent", commit)
		}
		parents[commit] = ids[1]
	}
	var order []string
	seen := make(map[string]bool, len(commits))
	var visit func(string)
	visit = func(commit string) {
		parent, exists := parents[commit]
		if !exists || seen[commit] {
			return
		}
		seen[commit] = true
		visit(parent)
		order = append(order, commit)
	}
	for _, commit := range commits {
		visit(commit)
	}
	return order, parents, nil
}

func (b *rebaseBatch) complete() bool {
	return len(b.state.Applied) == len(b.order)
}

func (b *rebaseBatch) key() string {
	return filepath.Base(filepath.Dir(b.dir))
}

func (b *rebaseBatch) publishedResult(ctx context.Context, branch, head string, commits []string, approved *string) (Integration, error) {
	pub := b.state.Published
	if !commitID(pub.Start) || !commitID(pub.Head) || len(pub.Start) != len(head) || len(pub.Head) != len(head) {
		return Integration{}, errors.New("invalid Agenta rebase publication")
	}
	for _, pair := range [][2]string{{pub.Start, pub.Head}, {pub.Head, head}} {
		contains, err := isAncestor(ctx, b.source.root, pair[0], pair[1])
		if err != nil {
			return Integration{}, err
		}
		if !contains {
			return Integration{}, errors.New("target checkout no longer contains the published rebase")
		}
	}
	known := make(map[string]bool, len(commits))
	for _, original := range commits {
		applied := pub.Applied[original]
		if !commitID(original) || !commitID(applied) || len(applied) != len(head) {
			return Integration{}, errors.New("invalid Agenta rebase publication mapping")
		}
		if known[original] {
			continue
		}
		known[original] = true
		contains, err := isAncestor(ctx, b.source.root, applied, pub.Head)
		if err != nil || !contains {
			return Integration{}, errors.New("Agenta rebase publication does not contain the applied worker commit")
		}
	}
	if len(pub.Applied) != len(known) {
		return Integration{}, errors.New("invalid Agenta rebase publication mapping")
	}
	if err := checkTarget(ctx, b.source.root, branch, head); err != nil {
		return Integration{}, err
	}
	// An existing publication can come from outside this gated request.
	// Recover its exact final checkout even if cleanup has already run.
	if approved != nil {
		if len(pub.Cleanup) == 0 || pub.Cleanup[len(pub.Cleanup)-1].Head != pub.Head {
			return Integration{}, errors.New("missing final rebase checkout")
		}
		last, err := pub.Cleanup[len(pub.Cleanup)-1].batch(b.source)
		if err != nil {
			return Integration{}, err
		}
		if result, err := last.verifyCandidate(ctx, *approved); err != nil {
			return result, err
		}
	}
	return pub.result(ctx, b.source), nil
}

func (b *rebaseBatch) verifyCandidate(ctx context.Context, approved string) (Integration, error) {
	tree, err := b.worktree(ctx)
	if err != nil {
		return Integration{}, err
	}
	if err := checkTarget(ctx, tree.root, "", b.state.Head); err != nil {
		return Integration{}, err
	}
	if err := cleanRebaseCheckout(ctx, tree); err != nil {
		return Integration{}, err
	}
	if approved != b.state.Head {
		return Integration{Verification: &Verification{Head: b.state.Head, Dir: tree.root}}, ErrVerificationRequired
	}
	return Integration{}, nil
}

func (item rebaseCleanup) batch(source checkout) (*rebaseBatch, error) {
	if !commitID(item.Key) || len(item.Key) != sha256.Size*2 || !commitID(item.Head) {
		return nil, errors.New("invalid rebase checkout")
	}
	dir, err := privateRebasePath(source.common, "agenta-rebases", item.Key)
	if err != nil {
		return nil, err
	}
	return &rebaseBatch{source: source, dir: filepath.Join(dir, "worktree"), state: rebaseState{Head: item.Head}}, nil
}

func (pub *rebasePublication) result(ctx context.Context, source checkout) Integration {
	for _, item := range pub.Cleanup {
		if cleaner, err := item.batch(source); err == nil {
			cleaner.cleanup(ctx)
		}
	}
	return Integration{Head: pub.Head, Applied: maps.Clone(pub.Applied)}
}

func (b *rebaseBatch) validate(ctx context.Context) error {
	if len(b.state.Applied) > len(b.order) || (b.state.Active != "" && (b.complete() || b.state.Active != b.order[len(b.state.Applied)])) ||
		(b.state.Conflict != nil && b.state.Active == "") {
		return errors.New("invalid Agenta rebase checkpoint position")
	}
	head := b.state.Start
	for _, original := range b.order[:len(b.state.Applied)] {
		applied := b.state.Applied[original]
		if !commitID(applied) || len(applied) != len(head) {
			return errors.New("invalid Agenta rebase checkpoint commit")
		}
		contained, err := isAncestor(ctx, b.source.root, original, b.state.Start)
		if err != nil {
			return err
		}
		if contained && applied == original {
			continue
		}
		if err := checkRebasedCommit(ctx, b.source.root, head, original, applied); err != nil {
			return err
		}
		head = applied
	}
	if head != b.state.Head {
		return errors.New("invalid Agenta rebase checkpoint head")
	}
	return nil
}

func checkRebasedCommit(ctx context.Context, dir, onto, original, applied string) error {
	parent, err := git(ctx, dir, "rev-list", "--parents", "-n", "1", applied)
	if err != nil {
		return err
	}
	if parent != applied+" "+onto {
		return errors.New("rebased commit does not have the expected parent")
	}
	if original == applied {
		return nil
	}
	const format = "--format=%an%x00%ae%x00%aI%x00%B"
	before, err := git(ctx, dir, "show", "-s", format, original)
	if err != nil {
		return err
	}
	after, err := git(ctx, dir, "show", "-s", format, applied)
	if err != nil {
		return err
	}
	if before != after {
		return errors.New("rebased commit does not preserve the original author and message")
	}
	return nil
}

func (b *rebaseBatch) apply(ctx context.Context, original string) (*Conflict, error) {
	contained, err := isAncestor(ctx, b.source.root, original, b.state.Head)
	if err != nil {
		return nil, err
	}
	if b.state.Active == "" && contained {
		b.state.Applied[original] = original
		return nil, b.save()
	}
	tree, err := b.worktree(ctx)
	if err != nil {
		return nil, err
	}
	if b.state.Active == "" {
		if err := checkTarget(ctx, tree.root, "", b.state.Head); err != nil {
			return nil, fmt.Errorf("check Agenta rebase worktree: %w", err)
		}
		if err := cleanRebaseCheckout(ctx, tree); err != nil {
			return nil, err
		}
		b.state.Active = original
		if err := b.save(); err != nil {
			return nil, err
		}
	}
	applied, conflict, err := b.applyInWorktree(ctx, tree, original)
	if err != nil {
		return conflict, err
	}
	b.state.Head, b.state.Active, b.state.Conflict = applied, "", nil
	b.state.Applied[original] = applied
	return nil, b.save()
}

func (b *rebaseBatch) worktree(ctx context.Context) (checkout, error) {
	exists, err := realDirectoryExists(b.dir)
	if err != nil {
		return checkout{}, err
	}
	if !exists {
		if b.state.Conflict != nil {
			return checkout{}, errors.New("Agenta conflict worktree is missing")
		}
		if _, err := git(ctx, b.source.root, "worktree", "add", "--detach", "--lock", "--reason", b.lockReason(), "--", b.dir, b.state.Head); err != nil {
			return checkout{}, err
		}
	}
	tree, err := repositoryAt(ctx, b.dir)
	if err != nil {
		return checkout{}, err
	}
	if tree.root != b.dir || tree.common != b.source.common || tree.admin == tree.common {
		return checkout{}, errors.New("Agenta rebase path is not its linked worktree")
	}
	reason, err := readRebaseFile(filepath.Join(tree.admin, "locked"))
	if err != nil || strings.TrimSpace(string(reason)) != b.lockReason() {
		return checkout{}, errors.New("Agenta rebase worktree is not locked by its batch")
	}
	return tree, nil
}

func (b *rebaseBatch) lockReason() string {
	return "Agenta integration " + b.key()
}

func (b *rebaseBatch) cleanup(ctx context.Context) {
	exists, err := realDirectoryExists(b.dir)
	if err != nil || !exists {
		return
	}
	tree, err := b.worktree(ctx)
	if err != nil || checkTarget(ctx, b.dir, "", b.state.Head) != nil || cleanRebaseCheckout(ctx, tree) != nil {
		return
	}
	if _, err := git(ctx, b.source.root, "worktree", "unlock", "--", b.dir); err == nil {
		if _, err := git(ctx, b.source.root, "worktree", "remove", "--", b.dir); err != nil {
			_, _ = git(ctx, b.source.root, "worktree", "lock", "--reason", b.lockReason(), "--", b.dir)
		}
	}
}

func (b *rebaseBatch) conflictDetails(original string) *Conflict {
	if b.state.Conflict == nil {
		return nil
	}
	return &Conflict{Dir: b.dir, Files: slices.Clone(b.state.Conflict.Files), Commit: original}
}
