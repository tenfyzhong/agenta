package markdown

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlanDirectoryContract(t *testing.T) {
	for _, name := range []string{"tasks/api.md", "sections/common.md", "tasks/.md", "tasks/key.with.dot.md", "extra.md", "other/x.md", "nested/tasks/api.md"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"plan.md", name} {
				if err := root.WriteFile(path, []byte("content"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			count := 0
			err = WalkPlan(root, ".", func(path, body string) error { count++; return nil })
			want := name == "tasks/api.md" || name == "sections/common.md"
			if (err == nil) != want || want && count != 2 {
				t.Fatal(name, count, err)
			}
		})
	}
}

func TestRejectInvalidMarkdown(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, body := range []string{" ", "\x00", "a\xff", strings.Repeat("a", MaxBytes+1)} {
		if err := root.WriteFile("plan.md", []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(root, "plan.md", ""); err == nil {
			t.Fatal("invalid document accepted")
		}
	}
}
