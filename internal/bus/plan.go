package bus

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxPlanBytes = 65536

type pendingPlan struct {
	ref  string
	body string
}

// A plan ID is stable. Only its first version shares that ID as its ref.
// Later refs always name a single immutable version, never a moving head.
type planVersion struct {
	ID         string `json:"plan_id"`
	Ref        string `json:"plan_ref"`
	Version    int    `json:"version"`
	State      string `json:"state"`
	Author     string `json:"author,omitempty"`
	CreatedAt  int64  `json:"created_at,omitempty"`
	ApprovedBy string `json:"approved_by,omitempty"`
	ApprovedAt int64  `json:"approved_at,omitempty"`
}

func (t *team) loadLegacyPlans() {
	// Older databases only have per-ref digests. Never infer a user's
	// approval from a historical attachment.
	if len(t.Plans) == 0 || t.PlanVersions != nil {
		return
	}
	t.PlanVersions = make(map[string]*planVersion, len(t.Plans))
	for ref := range t.Plans {
		t.PlanVersions[ref] = &planVersion{ID: ref, Ref: ref, Version: 1, State: "draft"}
	}
}

func (tx *transaction) stagePlan(body string, previous *planVersion) (*planVersion, error) {
	if len(body) > maxPlanBytes || strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("plan must be nonempty Markdown up to %d bytes", maxPlanBytes)
	}
	ref := id("p")
	v := &planVersion{ID: ref, Ref: ref, Version: 1, State: "draft", Author: tx.me.ID, CreatedAt: time.Now().Unix()}
	if previous != nil {
		v.ID, v.Version = previous.ID, previous.Version+1
		if previous.State == "draft" {
			previous.State = "superseded"
		}
	}
	if tx.Plans == nil {
		tx.Plans = make(map[string]string)
	}
	if tx.PlanVersions == nil {
		tx.PlanVersions = make(map[string]*planVersion)
	}
	tx.Plans[ref] = hash(body)
	tx.PlanVersions[ref] = v
	tx.plan = &pendingPlan{ref: ref, body: body}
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
	v := t.PlanVersions[ref]
	return filepath.Join("plans", t.ID, v.ID, fmt.Sprintf("v%d.md", v.Version))
}

// Write only after request validation and SQL staging. The bus cannot see a
// snapshot until its team and request receipt have been committed together.
func (tx *transaction) commitWithPlan() error {
	if tx.plan == nil {
		return tx.db.Commit()
	}
	root, err := os.OpenRoot(tx.home)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	path := tx.planPath(tx.plan.ref)
	if err := root.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create plan directory: %w", err)
	}
	// The team's SQLite write lock is held and stagePlan only allocates the
	// next version. A regular file already at this unpublished path can be
	// left by a crash between Sync and Commit. Preserve it off the live path.
	if v := tx.PlanVersions[tx.plan.ref]; v.Version > 1 {
		if info, e := root.Lstat(path); e == nil && info.Mode().IsRegular() {
			if err := root.Rename(path, path+".uncommitted-"+id("")); err != nil {
				return fmt.Errorf("preserve uncommitted plan: %w", err)
			}
		}
	}
	f, err := root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create plan snapshot: %w", err)
	}
	_, err = f.WriteString(tx.plan.body)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = tx.db.Commit()
	}
	if err != nil {
		_ = root.Remove(path)
		_ = root.Remove(filepath.Dir(path))
		return fmt.Errorf("save plan snapshot: %w", err)
	}
	return nil
}

func (tx *transaction) readPlan(ref string) (string, error) {
	digest, ok := tx.Plans[ref]
	if !ok || tx.PlanVersions[ref] == nil {
		return "", errors.New("unknown plan reference")
	}
	root, err := os.OpenRoot(tx.home)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	path := tx.planPath(ref)
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPlanBytes {
		return "", errors.New("plan snapshot missing or invalid")
	}
	data, err := root.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read plan snapshot: %w", err)
	}
	if hash(string(data)) != digest {
		return "", errors.New("plan snapshot changed since delegation")
	}
	return string(data), nil
}
