package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
