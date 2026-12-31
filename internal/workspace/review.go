package workspace

import (
	"context"
	"errors"
	"fmt"
)

// CheckReviewCandidate describes a clean existing branch without modifying it.
// A branch review can span several commits, including unsigned commits.
func CheckReviewCandidate(ctx context.Context, dir, branch, base, head string) (string, error) {
	if base == head || !commitID(base) || !commitID(head) {
		return "", errors.New("review requires distinct full base and head commit SHAs")
	}
	current, tip, err := Target(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("inspect review candidate: %w", err)
	}
	if current == "" || branch != "" && current != branch || tip != head {
		return "", errors.New("review candidate must be HEAD of the selected branch")
	}
	verified, err := Check(ctx, dir, "write", []string{base})
	if err != nil {
		return "", fmt.Errorf("review candidate checkout: %w", err)
	}
	if verified != head {
		return "", errors.New("review candidate changed during verification")
	}
	if err := checkTarget(ctx, dir, current, head); err != nil {
		return "", fmt.Errorf("review candidate changed during verification: %w", err)
	}
	return current, nil
}
