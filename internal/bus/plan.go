package bus

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tenfyzhong/agenta/internal/markdown"
)

// A plan ID is stable. Only its first version shares that ID as its ref.
// Later refs always name a single immutable version, never a moving head.
type planVersion struct {
	DiscussionSummary string            `json:"discussion_summary_ref,omitempty"`
	Sources           []string          `json:"sources,omitempty"`
	Title             string            `json:"title,omitempty"`
	Files             map[string]string `json:"files"`
	ID                string            `json:"plan_id"`
	Ref               string            `json:"plan_ref"`
	Version           int               `json:"version"`
	State             string            `json:"state"`
	Author            string            `json:"author,omitempty"`
	CreatedAt         int64             `json:"created_at,omitempty"`
	ApprovedBy        string            `json:"approved_by,omitempty"`
	ApprovedAt        int64             `json:"approved_at,omitempty"`
}

func (tx *transaction) stagePlan(draftID string, previous *planVersion) (*planVersion, error) {
	ref := id("p")
	v := &planVersion{ID: ref, Ref: ref, Version: 1, State: "draft", Author: tx.me.ID, CreatedAt: time.Now().Unix()}
	if previous != nil {
		v.ID, v.Version = previous.ID, previous.Version+1
		if previous.State == "draft" {
			previous.State = "superseded"
		}
	}
	tx.planDir = filepath.Join("plans", tx.ID, v.ID, fmt.Sprintf("v%d", v.Version))
	if err := tx.importPlan(v, draftID); err != nil {
		return nil, err
	}
	if tx.PlanVersions == nil {
		tx.PlanVersions = make(map[string]*planVersion)
	}

	tx.PlanVersions[ref] = v

	tx.dirty = true
	return v, nil
}

func (tx *transaction) approvePlan(v *planVersion) {
	if v.State == "approved" {
		return
	}
	for _, old := range tx.PlanVersions {
		if old.ID == v.ID && old.State == "approved" {
			old.State = "superseded"
		}
	}
	v.State, v.ApprovedBy, v.ApprovedAt = "approved", tx.me.ID, time.Now().Unix()
	tx.dirty = true
}

func (t *team) planPath(ref string) string {
	return t.Documents[ref].Path
}

// Files are private and flushed before their references and replay receipt
// become visible together. Never overwrite an existing published snapshot.
func (tx *transaction) commitFiles() error {
	if len(tx.files) == 0 {
		return tx.db.Commit()
	}
	root, err := os.OpenRoot(tx.home)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if dir := tx.planDir; dir != "" {
		if err := markdown.Dir(root, filepath.Dir(dir), true); err != nil {
			return err
		}
		if info, err := root.Lstat(dir); err == nil {
			if !info.IsDir() {
				return errors.New("invalid snapshot directory")
			}
			if err := root.Rename(dir, dir+".uncommitted-"+id("")); err != nil {
				return err
			}
		}
	}
	if dir := tx.stageDraft; dir != "" {
		for _, sub := range markdown.PlanDirectories() {
			if err := markdown.Dir(root, filepath.Join(dir, sub), true); err != nil {
				return err
			}
		}
	}
	var written []string
	committed := false
	defer func() {
		if !committed {
			for _, path := range written {
				_ = root.Remove(path)
			}
		}
	}()
	for path, body := range tx.files {
		if err := markdown.Dir(root, filepath.Dir(path), true); err != nil {
			return err
		}
		if path == tx.resultFile {
			// First publication of this execution, under the team write lock.
			if info, err := root.Lstat(path); err == nil && info.Mode().IsRegular() {
				if err := root.Rename(path, path+".uncommitted-"+id("")); err != nil {
					return err
				}
			}
		}
		f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		written = append(written, path)
		_, err = f.WriteString(body)
		if err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	if err := tx.db.Commit(); err != nil {
		return err
	}
	committed = true
	if tx.usedDraft != "" {
		_ = root.RemoveAll(tx.usedDraft)
	}
	return nil
}

func (tx *transaction) verifyFiles(refs []string) error {
	root, err := os.OpenRoot(tx.home)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, ref := range refs {
		d, ok := tx.Documents[ref]
		if !ok {
			return errors.New("unknown file reference")
		}
		if err := markdown.Verify(root, d.Path, d.Digest); err != nil {
			return fmt.Errorf("plan snapshot: %w", err)
		}
	}
	return nil
}

func (tx *transaction) checkPlan(ref string) error {
	v := tx.PlanVersions[ref]
	if v == nil {
		return errors.New("unknown plan reference")
	}
	refs := []string{ref}
	for _, r := range v.Files {
		if r != ref {
			refs = append(refs, r)
		}
	}
	return tx.verifyFiles(refs)
}
