package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetupDesktopClients(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	root, err := os.MkdirTemp("/tmp", "agenta-setup-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	binary := filepath.Join(root, "agenta")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	command := func(ctx context.Context, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Env = []string{"HOME=" + root, "AGENTA_HOME=" + filepath.Join(root, "data"), "AGENTA_MCP_PORT=0", "PATH=" + root, "AGENTA_SESSION=testing"}
		cmd.Dir = root
		return cmd
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = command(stop, "stop").Run()
	})
	dry, err := command(ctx, "mcp", "setup", "--dry-run", "all").Output()
	if err != nil || !bytes.Contains(dry, []byte("codex")) || !bytes.Contains(dry, []byte("opencode")) {
		t.Fatalf("preview setup: %v", err)
	}
	for _, name := range []string{"data", ".codex", ".claude.json", ".gemini", ".config", ".pi", ".omp"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("dry run touched %s", name)
		}
	}
	setup := func() []byte {
		t.Helper()
		out, err := command(ctx, "mcp", "setup", "all").CombinedOutput()
		if err != nil || bytes.Contains(out, []byte("client_")) || !bytes.Contains(out, []byte(root)) {
			t.Fatalf("setup failed or disclosed credentials: %v", err)
		}
		return out
	}
	setup()
	file := filepath.Join(root, ".claude.json")
	client := func() mcpTestConfig {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			MCPServers map[string]struct {
				URL     string
				Headers map[string]string
			}
		}
		if err = json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		s := doc.MCPServers["agenta"]
		return mcpTestConfig{URL: s.URL, Token: strings.TrimPrefix(s.Headers["Authorization"], "Bearer ")}
	}
	first := client()
	parent := testMCPConnect(t, ctx, first)
	team := testMCPTeam(t, ctx, parent, "")
	out, err := command(ctx, "call", "read", `{"ref":"self"}`).Output()
	if err != nil || !bytes.Contains(out, []byte(team)) {
		t.Fatalf("wrong workspace or named session: %v", err)
	}
	setup()
	if client() != first {
		t.Fatal("setup unnecessarily rotated an active token")
	}
	if err := command(ctx, "mcp", "revoke").Run(); err != nil {
		t.Fatal(err)
	}
	setup()
	if client().Token == first.Token {
		t.Fatal("setup did not replace revoked credential")
	}
	if got := testMCPTeam(t, ctx, testMCPConnect(t, ctx, client()), ""); got != team {
		t.Fatal("lost the named team after token rotation")
	}
}

func TestWorkerCannotSetUpClients(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENTA_HOME", filepath.Join(t.TempDir(), "data"))
	t.Setenv("AGENTA_TOKEN", "managed-worker")
	var out bytes.Buffer
	err := run(t.Context(), []string{"mcp", "setup", "all"}, nil, &out)
	if err == nil || !strings.Contains(err.Error(), "worker") || out.Len() != 0 {
		t.Fatalf("expected worker rejection, got %v", err)
	}
}
