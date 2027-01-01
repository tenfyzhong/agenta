package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tenfyzhong/agenta/internal/board"
	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/workspace"
)

func TestOpenPlanReadOnlyUsesDefaultEditorAndProtectsCanonicalFile(t *testing.T) {
	home := t.TempDir()
	planPath := filepath.Join(home, "plans", "gteam1", "pplan1", "v1", "plan.md")
	if err := os.MkdirAll(filepath.Dir(planPath), 0o700); err != nil {
		t.Fatal(err)
	}
	const body = "# Implementation Plan\n\nStep 1: Verify read-only editor.\n"
	if err := os.WriteFile(planPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	binDir := t.TempDir()
	for _, name := range []string{"nvim", "vim", "vi", "nano", "less", "code", "custom-ed"} {
		p := filepath.Join(binDir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name     string
		visual   string
		editor   string
		wantBin  string
		wantArgs []string
	}{
		{
			name:     "VISUAL nvim with extra flag",
			visual:   "nvim -u NONE",
			editor:   "nano",
			wantBin:  filepath.Join(binDir, "nvim"),
			wantArgs: []string{"-u", "NONE", "-R", "-M", "--"},
		},
		{
			name:     "EDITOR vim",
			editor:   "vim",
			wantBin:  filepath.Join(binDir, "vim"),
			wantArgs: []string{"-R", "-M", "--"},
		},
		{
			name:     "EDITOR vi",
			editor:   "vi",
			wantBin:  filepath.Join(binDir, "vi"),
			wantArgs: []string{"-R", "--"},
		},
		{
			name:     "EDITOR nano",
			editor:   "nano",
			wantBin:  filepath.Join(binDir, "nano"),
			wantArgs: []string{"-v", "--"},
		},
		{
			name:     "EDITOR less",
			editor:   "less",
			wantBin:  filepath.Join(binDir, "less"),
			wantArgs: []string{"--"},
		},
		{
			name:     "EDITOR code adds wait",
			editor:   "code",
			wantBin:  filepath.Join(binDir, "code"),
			wantArgs: []string{"--wait"},
		},
		{
			name:     "EDITOR custom preserves read-only snapshot",
			editor:   "custom-ed --flag",
			wantBin:  filepath.Join(binDir, "custom-ed"),
			wantArgs: []string{"--flag"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VISUAL", tc.visual)
			t.Setenv("EDITOR", tc.editor)
			t.Setenv("PATH", binDir)
			cmd, cleanup, err := prepareReadOnlyPlanCommand(home, planPath, "")
			if err != nil {
				t.Fatalf("prepareReadOnlyPlanCommand: %v", err)
			}
			if cleanup == nil {
				t.Fatal("expected cleanup callback")
			}
			defer cleanup()
			if cmd.Path != tc.wantBin {
				t.Fatalf("cmd.Path = %q, want %q", cmd.Path, tc.wantBin)
			}
			if len(cmd.Args) < len(tc.wantArgs)+2 {
				t.Fatalf("unexpected args: %v", cmd.Args)
			}
			gotFlags := cmd.Args[1 : len(cmd.Args)-1]
			if !slices.Equal(gotFlags, tc.wantArgs) {
				t.Fatalf("flags = %v, want %v", gotFlags, tc.wantArgs)
			}
			copyPath := cmd.Args[len(cmd.Args)-1]
			if copyPath == planPath {
				t.Fatal("editor received canonical plan path instead of read-only copy")
			}
			if filepath.Base(copyPath) != "v1-plan.md" {
				t.Fatalf("copy filename = %q, want v1-plan.md", filepath.Base(copyPath))
			}
			info, err := os.Stat(copyPath)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o400 {
				t.Fatalf("copy mode = %o, want 400", perm)
			}
			data, err := os.ReadFile(copyPath)
			if err != nil || string(data) != body {
				t.Fatalf("copy body = %q (%v), want %q", string(data), err, body)
			}
			cleanup()
			if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
				t.Fatalf("cleanup did not remove copy %q: %v", copyPath, err)
			}
			if orig, err := os.ReadFile(planPath); err != nil || string(orig) != body {
				t.Fatalf("canonical plan changed: %q, %v", string(orig), err)
			}
		})
	}
}

func TestDashboardTaskOutputPreview(t *testing.T) {
	c := dashboardClient{home: t.TempDir()}
	t.Setenv("VISUAL", "/usr/bin/true")
	for _, rel := range []string{"artifacts/g/t/schema/f.md", "checkpoints/g/t/f/checkpoint.md"} {
		t.Run(rel, func(t *testing.T) {
			path := filepath.Join(c.home, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			body := []byte("Task output")
			if err := os.WriteFile(path, body, 0600); err != nil {
				t.Fatal(err)
			}
			doc := board.Document{Path: path, Digest: fmt.Sprintf("%x", sha256.Sum256(body))}
			if got, err := c.Preview(doc); err != nil || got != string(body) {
				t.Fatalf("preview %q: %v", got, err)
			}
			cmd, cleanup, err := c.OpenPlan(path, doc.Digest)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			info, err := os.Stat(cmd.Args[len(cmd.Args)-1])
			if err != nil || info.Mode().Perm() != 0400 {
				t.Fatalf("not read only: %v %v", info, err)
			}
			doc.Digest = "wrong"
			if _, err := c.Preview(doc); err == nil {
				t.Fatal("accepted changed file")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Preview(doc); err == nil {
				t.Fatal("accepted deleted file")
			}
		})
	}
}

func TestOpenPlanRejectsPathsOutsidePlansDirAndSymlinks(t *testing.T) {
	home := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	plansDir := filepath.Join(home, "plans", "gteam1", "pplan1")
	if err := os.MkdirAll(plansDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(plansDir, "plan.md")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", "/bin/cat")
	for _, candidate := range []string{
		"",
		"relative/plan.md",
		outside,
		filepath.Join(home, "plans", "..", "bus.sqlite"),
		linkPath,
		filepath.Join(plansDir, "missing.md"),
	} {
		cmd, cleanup, err := prepareReadOnlyPlanCommand(home, candidate, "")
		if cleanup != nil {
			cleanup()
		}
		if err == nil || cmd != nil {
			t.Fatalf("accepted invalid plan path %q: cmd=%v err=%v", candidate, cmd, err)
		}
	}
}

func TestOpenPlanProbesLoginShellWhenEditorUnset(t *testing.T) {
	home := t.TempDir()
	planPath := filepath.Join(home, "plans", "gteam1", "pplan1", "v1", "plan.md")
	if err := os.MkdirAll(filepath.Dir(planPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planPath, []byte("# Plan\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	customBin := t.TempDir()
	fakeNvim := filepath.Join(customBin, "nvim")
	if err := os.WriteFile(fakeNvim, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	fakeShell := filepath.Join(t.TempDir(), "sh")
	shellScript := "#!/bin/sh\nexport EDITOR=nvim\nexport PATH=\"" + customBin + ":/usr/bin:/bin\"\nshift\neval \"$1\"\n"
	if err := os.WriteFile(fakeShell, []byte(shellScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("AGENTA_LOGIN_SHELL", fakeShell)

	cmd, cleanup, err := prepareReadOnlyPlanCommand(home, planPath, "")
	if err != nil {
		t.Fatalf("prepareReadOnlyPlanCommand with login shell fallback: %v", err)
	}
	defer cleanup()
	if cmd.Path != fakeNvim {
		t.Fatalf("cmd.Path = %q, want %q", cmd.Path, fakeNvim)
	}
	var gotPath string
	for _, entry := range cmd.Env {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok {
			gotPath = value
		}
	}
	if !strings.Contains(gotPath, customBin) {
		t.Fatalf("cmd.Env PATH = %q, want %q included", gotPath, customBin)
	}
}

func TestLargeReadOnlyResult(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "results", "g", "t", "e", "result.md")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 150000)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VISUAL", "cat")
	if _, _, err := (dashboardClient{home: home}).OpenPlan(path, "wrong"); err == nil {
		t.Fatal("opened damaged result")
	}
	_, clean, err := prepareReadOnlyPlanCommand(home, path, "")
	if err != nil {
		t.Fatal(err)
	}
	clean()
}

type discussionPreviewHost struct {
	launches []bus.Launch
}

func (h *discussionPreviewHost) Target(context.Context, string) (string, string, error) {
	return "main", "base", nil
}
func (h *discussionPreviewHost) Prepare(_ context.Context, l bus.Launch, _ []string) (string, string, error) {
	return l.Root, "base", nil
}
func (h *discussionPreviewHost) Start(_ context.Context, l bus.Launch) (string, string, error) {
	h.launches = append(h.launches, l)
	return "block-" + l.Member, "session:" + l.Team, nil
}
func (h *discussionPreviewHost) Rename(context.Context, string, string) error { return nil }
func (h *discussionPreviewHost) Verify(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (h *discussionPreviewHost) Integrate(context.Context, string, string, string, []string) (workspace.Integration, error) {
	return workspace.Integration{}, nil
}
func (h *discussionPreviewHost) Contains(context.Context, string, string, string, string) error {
	return nil
}
func (h *discussionPreviewHost) CloseWorker(context.Context, string, string) error { return nil }
func (h *discussionPreviewHost) CleanupSession(context.Context, string, string, []string) (bool, error) {
	return true, nil
}
func (h *discussionPreviewHost) DestroyEmptySession(context.Context, string) (bool, error) {
	return true, nil
}
func (h *discussionPreviewHost) Wake(context.Context, string, string, string) error { return nil }

func TestDashboardClientPreviewAndOpenDiscussionDocuments(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "bus.sqlite")
	host := &discussionPreviewHost{}
	broker, err := bus.Open(dbPath, host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })

	call := func(req bus.Request, method string, params map[string]any) map[string]any {
		t.Helper()
		req.Method = method
		if params != nil {
			raw, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			req.Params = raw
		}
		res, err := broker.Handle(context.Background(), req)
		if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	rootReq := bus.Request{Root: "s1", Directory: home, MainAgent: "pi"}
	started := call(rootReq, "discuss.start", map[string]any{
		"title":      "Preview Discussion Docs",
		"topic":      "Verify real Preview and editor on all discussion document types.",
		"max_rounds": 2,
		"participants": []map[string]any{
			{"key": "arch", "agent": "pi"},
			{"key": "ops", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	teamID := started["team"].(string)
	if err := broker.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}

	completeTurn := func(l bus.Launch, stance, summary string) {
		t.Helper()
		wReq := bus.Request{Token: l.Token}
		call(wReq, "next", nil)
		rec := call(wReq, "receive", nil)
		evs := rec["events"].([]any)
		ev := evs[0].(map[string]any)
		for _, item := range ev["required"].([]any) {
			doc := item.(map[string]any)
			call(wReq, "plan.confirm", map[string]any{"ref": doc["ref"], "digest": doc["digest"]})
		}
		call(wReq, "complete", map[string]any{"delivery": ev["id"], "summary": summary, "stance": stance})
	}

	// Round 1 -> compiles round-1.md
	completeTurn(host.launches[0], "propose", "Use cache v1")
	completeTurn(host.launches[1], "concerns", "Need invalidation")
	if err := broker.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Round 2 -> compiles round-2.md + summary-r2.md (max_rounds)
	completeTurn(host.launches[0], "concerns", "Add TTL")
	completeTurn(host.launches[1], "concerns", "Still risky")

	// Continue -> creates guidance-r3.md
	call(rootReq, "discuss.continue", map[string]any{
		"discussion": discID,
		"guidance":   "Focus on single-node consistency.",
		"rounds":     1,
	})

	snap, err := broker.WatchDashboard(context.Background(), teamID, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	client := dashboardClient{home: home}
	t.Setenv("VISUAL", "/bin/cat")
	seenKinds := map[string]bool{}
	var sampleDoc board.Document
	for _, doc := range snap.Documents {
		if !strings.HasPrefix(doc.Kind, "discussion_") {
			continue
		}
		body, err := client.Preview(doc)
		if err != nil {
			t.Fatalf("Preview(%s %q): %v", doc.Kind, doc.Path, err)
		}
		if strings.TrimSpace(body) == "" {
			t.Fatalf("empty Preview body for %s", doc.Kind)
		}
		cmd, cleanup, err := prepareReadOnlyPlanCommand(home, doc.Path, doc.Digest)
		if err != nil {
			t.Fatalf("prepareReadOnlyPlanCommand(%s %q): %v", doc.Kind, doc.Path, err)
		}
		copyPath := cmd.Args[len(cmd.Args)-1]
		data, err := os.ReadFile(copyPath)
		if err != nil || string(data) != body {
			cleanup()
			t.Fatalf("read-only copy mismatch for %s: err=%v", doc.Kind, err)
		}
		cleanup()
		seenKinds[doc.Kind] = true
		sampleDoc = doc
	}
	for _, want := range []string{"discussion_topic", "discussion_round", "discussion_summary", "discussion_guidance"} {
		if !seenKinds[want] {
			t.Fatalf("missing discussion document kind %q in snapshot (seen=%v)", want, seenKinds)
		}
	}

	// Tampered digest, traversal, and symlink escape under discussions/ must still be rejected.
	if _, err := client.Preview(board.Document{Path: sampleDoc.Path, Digest: "bad-digest"}); err == nil {
		t.Fatal("accepted discussion document with wrong digest")
	}
	escapePath := filepath.Join(home, "discussions", "..", "bus.sqlite")
	if _, err := client.Preview(board.Document{Path: escapePath}); err == nil {
		t.Fatal("accepted traversal path from discussions/")
	}
	outside := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outside, []byte("# Secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(filepath.Dir(sampleDoc.Path), "escape.md")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Preview(board.Document{Path: linkPath}); err == nil {
		t.Fatal("accepted symlink inside discussions/")
	}
}
