package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

func readHead(ctx context.Context, dir string) (string, error) {
	head, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if gitExit(err, 1) {
		return "", nil
	}
	return head, err
}

func readDiffDigest(ctx context.Context, dir string, staged bool, head string) ([]byte, error) {
	args := []string{
		"diff", "--binary", "--full-index", "--no-color", "--no-ext-diff", "--no-textconv",
		"--no-renames", "--no-relative", "--ignore-submodules=untracked", "--submodule=diff",
	}
	if staged {
		args = append(args, "--cached")
		if head != "" {
			args = append(args, head)
		}
	}
	cmd := gitCommand(ctx, dir, append(args, "--")...)
	digest := sha256.New()
	cmd.Stdout = digest
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if staged {
			return nil, fmt.Errorf("fingerprint staged Git changes: %w", err)
		}
		return nil, fmt.Errorf("fingerprint unstaged Git changes: %w", err)
	}
	return digest.Sum(nil), nil
}

// ReadBaseline fingerprints the tracked checkout state without staging files
// or retaining diff content. Untracked files do not affect the fingerprint.
func ReadBaseline(ctx context.Context, dir string) (string, error) {
	dir, err := canonicalDir(dir)
	if err != nil {
		return "", err
	}
	inside, err := insideCheckout(ctx, dir)
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	_, _ = fmt.Fprintln(digest, "agenta-read-baseline-v1")
	if !inside {
		_, _ = fmt.Fprintln(digest, "non-git")
		return hex.EncodeToString(digest.Sum(nil)), nil
	}
	head, err := readHead(ctx, dir)
	if err != nil {
		return "", err
	}
	_, _ = fmt.Fprintln(digest, "git", head)
	for _, staged := range []bool{true, false} {
		diff, err := readDiffDigest(ctx, dir, staged, head)
		if err != nil {
			return "", err
		}
		digest.Write(diff)
	}
	end, err := readHead(ctx, dir)
	if err != nil {
		return "", err
	}
	if head != end {
		return "", errors.New("shared workspace HEAD changed while checking the read baseline")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// VerifyRead accepts a shared checkout when its tracked state matches baseline,
// including any staged or unstaged changes that already existed.
func VerifyRead(ctx context.Context, dir, baseline string) error {
	if baseline == "" {
		return errors.New("read task requires a workspace baseline")
	}
	current, err := ReadBaseline(ctx, dir)
	if err != nil {
		return err
	}
	if current != baseline {
		return errors.New("shared workspace HEAD or tracked changes differ from the read baseline")
	}
	return nil
}
