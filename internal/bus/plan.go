package bus

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxPlanBytes = 65536

type pendingPlan struct {
	ref  string
	body string
}

// A delegation shares one snapshot. Keep bodies out of queue state and receipts.
func (tx *transaction) preparePlan(body, ref *string) (string, error) {
	if ref != nil {
		if body != nil {
			return "", errors.New("specify plan or plan_ref, not both")
		}
		if _, err := tx.readPlan(*ref); err != nil {
			return "", err
		}
		return *ref, nil
	}
	if body == nil {
		return "", nil
	}
	if len(*body) > maxPlanBytes || strings.TrimSpace(*body) == "" {
		return "", fmt.Errorf("plan must be nonempty Markdown up to %d bytes", maxPlanBytes)
	}
	tx.plan = &pendingPlan{ref: id("p"), body: *body}
	if tx.Plans == nil {
		tx.Plans = make(map[string]string)
	}
	tx.Plans[tx.plan.ref] = hash(*body)
	return tx.plan.ref, nil
}

func (t *team) planPath(ref string) string {
	return filepath.Join("plans", t.ID, ref, "v1.md")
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
	if !ok {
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
