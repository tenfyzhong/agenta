package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/tenfyzhong/agenta/internal/markdown"
)

const planUsage = "agenta plan import <directory|plan.md> [previous_ref] | agenta plan show <ref> [tasks/key.md|sections/key.md|sources/key.md|sources/scoped/key.md|sources/reference/key.md]"

func (local localPaths) plan(ctx context.Context, args []string, out io.Writer) error {
	if len(args) < 2 || len(args) > 3 {
		return errors.New("usage: " + planUsage)
	}
	origin, err := readOrigin()
	if err != nil {
		return err
	}
	call := func(method string, params any, v any) error {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		data, err := local.call(ctx, origin.request("", method, raw))
		if err != nil {
			return err
		}
		return json.Unmarshal(data, v)
	}
	switch args[0] {
	case "import":
		files, err := importFiles(args[1])
		if err != nil {
			return err
		}
		var draft struct {
			Directory string
			ID        string `json:"draft_id"`
		}
		if err := call("plan.prepare", map[string]string{"title": filepath.Base(filepath.Clean(args[1]))}, &draft); err != nil {
			return err
		}
		if err := writeDraft(draft.Directory, files); err != nil {
			return err
		}
		method := "plan.create"
		p := map[string]string{"draft_id": draft.ID}
		if len(args) == 3 {
			method = "plan.revise"
			p["plan_ref"] = args[2]
		}
		var result json.RawMessage
		if err := call(method, p, &result); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(result)
	case "show":
		ref := args[1]
		if len(args) == 3 {
			var v struct{ Files map[string]string }
			if err := call("read", map[string]string{"ref": ref}, &v); err != nil {
				return err
			}
			ref = v.Files[args[2]]
			if ref == "" {
				return fmt.Errorf("no such file %q", args[2])
			}
		}
		var after int64
		for {
			var page struct {
				Text   string
				Cursor int64
			}
			if err := call("read", map[string]any{"ref": ref, "view": "full", "after": after}, &page); err != nil {
				return err
			}
			if _, err := io.WriteString(out, page.Text); err != nil {
				return err
			}
			if page.Cursor == 0 {
				return nil
			}
			after = page.Cursor
		}
	}
	return errors.New("usage: " + planUsage)
}

func importFiles(src string) (map[string]string, error) {
	info, err := os.Lstat(src)
	if err != nil {
		return nil, err
	}
	dir := src
	if !info.IsDir() {
		if !info.Mode().IsRegular() || filepath.Ext(src) != ".md" {
			return nil, errors.New("expected a plan directory or a Markdown file")
		}
		dir = filepath.Dir(src)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if !info.IsDir() {
		body, err := markdown.Read(root, filepath.Base(src), "")
		if err != nil {
			return nil, err
		}
		return map[string]string{"plan.md": body}, nil
	}
	files := map[string]string{}
	err = markdown.WalkPlan(root, ".", func(name, body string) error { files[name] = body; return nil })
	return files, err
}

func writeDraft(dir string, files map[string]string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for name, body := range files {
		if err := root.WriteFile(name, []byte(body), 0600); err != nil {
			return err
		}
	}
	return nil
}
