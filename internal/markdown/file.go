// Package markdown reads private Markdown snapshots shared by the bus and UI.
package markdown

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const MaxBytes = 8 << 20

// Dir refuses symlinks even when their targets are inside the data root.
func Dir(root *os.Root, dir string, create bool) error {
	if !filepath.IsLocal(dir) {
		return errors.New("invalid document directory")
	}
	path := "."
	for _, part := range strings.Split(filepath.Clean(dir), string(filepath.Separator)) {
		path = filepath.Join(path, part)
		info, err := root.Lstat(path)
		if create && errors.Is(err, os.ErrNotExist) {
			if err = root.Mkdir(path, 0700); err != nil {
				return err
			}
			continue
		}
		if err != nil || !info.IsDir() {
			return fmt.Errorf("invalid document directory %s", path)
		}
	}
	return nil
}

func Open(root *os.Root, path string) (*os.File, os.FileInfo, error) {
	if err := Dir(root, filepath.Dir(path), false); err != nil {
		return nil, nil, err
	}
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxBytes {
		return nil, nil, errors.New("invalid or missing Markdown file (limit 8 MiB)")
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, nil, err
	}
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		_ = f.Close()
		return nil, nil, errors.New("document replaced during open")
	}
	return f, current, nil
}

func ValidateBytes(b []byte) error {
	if len(b) > MaxBytes || !utf8.Valid(b) || len(bytes.TrimSpace(b)) == 0 || bytes.IndexByte(b, 0) >= 0 {
		return errors.New("expected nonempty UTF-8 Markdown up to 8 MiB")
	}
	return nil
}

func ValidateString(s string) error {
	if len(s) > MaxBytes || !utf8.ValidString(s) || len(strings.TrimSpace(s)) == 0 || strings.IndexByte(s, 0) >= 0 {
		return errors.New("expected nonempty UTF-8 Markdown up to 8 MiB")
	}
	return nil
}

func Body(f *os.File, digest string) (string, error) {
	b, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return "", err
	}
	if err := ValidateBytes(b); err != nil {
		return "", err
	}
	if digest != "" && fmt.Sprintf("%x", sha256.Sum256(b)) != digest {
		return "", errors.New("document snapshot changed since publication")
	}
	return string(b), nil
}

func Read(root *os.Root, path, digest string) (string, error) {
	f, _, err := Open(root, path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return Body(f, digest)
}

// Verify streams a previously validated snapshot without retaining its contents.
func Verify(root *os.Root, path, digest string) error {
	f, _, err := Open(root, path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, io.LimitReader(f, MaxBytes+1)); err != nil {
		return err
	}
	if fmt.Sprintf("%x", sum.Sum(nil)) != digest {
		return errors.New("document snapshot changed since publication")
	}
	return nil
}

var fileKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func ValidKey(key string) bool { return fileKey.MatchString(key) }

const (
	GlobalSources    = "sources"
	ScopedSources    = "sources/scoped"
	ReferenceSources = "sources/reference"
)

// PlanDirectories is shared by draft creation and directory imports.
func PlanDirectories() []string {
	return []string{"tasks", "sections", GlobalSources, ScopedSources, ReferenceSources}
}

// WalkPlan applies the same layout and size limits during CLI import and
// publication. The visitor receives only relative, validated document names.
func WalkPlan(root *os.Root, dir string, visit func(name, body string) error) error {
	if err := Dir(root, dir, false); err != nil {
		return err
	}
	dirs := PlanDirectories()
	total, count := 0, 0
	found := false
	err := fs.WalkDir(root.FS(), dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if entry.IsDir() && (name == "." || slices.Contains(dirs, name)) {
			return nil
		}
		parent := filepath.Dir(name)
		key := strings.TrimSuffix(filepath.Base(name), ".md")
		if !entry.Type().IsRegular() || filepath.Ext(name) != ".md" || !ValidKey(key) ||
			name != "plan.md" && !slices.Contains(dirs, parent) {
			return fmt.Errorf("unexpected plan entry %q", name)
		}
		count++
		if count > 256 {
			return errors.New("plan exceeds 256 files")
		}
		body, err := Read(root, path, "")
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		total += len(body)
		if total > 32<<20 {
			return errors.New("plan exceeds 32 MiB")
		}
		found = found || name == "plan.md"
		return visit(name, body)
	})
	if err != nil {
		return err
	}
	if !found {
		return errors.New("missing plan.md")
	}
	return nil
}
