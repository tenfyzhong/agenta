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

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPCommands(t *testing.T) {
	home := filepath.Join(t.TempDir(), "data")
	t.Setenv("AGENTA_HOME", home)
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("AGENTA_WORKSPACE", filepath.Join(home, "missing"))
	for _, args := range [][]string{{"help"}, {"mcp", "setup", "--help"}} {
		var out bytes.Buffer
		if err := run(t.Context(), args, nil, &out); err != nil {
			t.Fatal(err)
		}
		help := strings.ToLower(out.String())
		if !strings.Contains(help, "agenta mcp setup") || !strings.Contains(help, "global") ||
			strings.Contains(help, "mcp config") || strings.Contains(help, "mcp revoke") {
			t.Errorf("unexpected help for %v: %s", args, help)
		}
	}
	for _, op := range []string{"config", "revoke", "unknown"} {
		var out bytes.Buffer
		err := run(t.Context(), []string{"mcp", op}, nil, &out)
		if err == nil || !strings.Contains(err.Error(), "agenta mcp setup") || out.Len() != 0 {
			t.Errorf("mcp %s should only suggest setup, got %v", op, err)
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("MCP usage created service state")
	}
}

func TestSetupDryRunIgnoresWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AGENTA_WORKSPACE", filepath.Join(root, "missing"))
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("CODEX_HOME", root)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"mcp", "setup", "--dry-run", "codex"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(out.Bytes()) || strings.Contains(out.String(), `"workspace"`) {
		t.Fatalf("unexpected preview: %s", out.String())
	}
}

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
	setup := func(dir string) {
		t.Helper()
		cmd := command(ctx, "mcp", "setup", "all")
		cmd.Dir = dir
		cmd.Env = append(cmd.Env, "AGENTA_WORKSPACE="+filepath.Join(dir, "missing"))
		out, err := cmd.CombinedOutput()
		if err != nil || bytes.Contains(out, []byte("client_")) || !bytes.Contains(out, []byte(root)) {
			t.Fatalf("setup failed or disclosed credentials: %v", err)
		}
		var result struct {
			Workspace json.RawMessage
			Clients   []struct{ Changed bool }
		}
		if err := json.Unmarshal(out, &result); err != nil || result.Workspace != nil || len(result.Clients) != 6 {
			t.Fatalf("invalid global setup result: %s", out)
		}
		for _, client := range result.Clients {
			if client.Changed != (dir == root) {
				t.Errorf("unexpected setup changes: %s", out)
			}
		}
	}
	setup(root)
	first := readClaudeConfig(t, root)
	other := t.TempDir()
	setup(other)
	if readClaudeConfig(t, root) != first {
		t.Error("setup rotated an active token when switching directories")
	}
	parent := testMCPConnect(t, ctx, first)
	team := testMCPTeam(t, ctx, parent, "", root)
	out, err := command(ctx, "call", "read", `{"ref":"self"}`).Output()
	if err != nil || !bytes.Contains(out, []byte(team)) {
		t.Fatalf("wrong workspace or named session: %v", err)
	}
	if testMCPTeam(t, ctx, parent, "", other) == team {
		t.Fatal("two workspaces shared a team on a single connection")
	}
	if got := testMCPTeam(t, ctx, testMCPConnect(t, ctx, first), "", root); got != team {
		t.Fatal("lost the named team across connections")
	}
	for _, path := range []string{"", ".", binary, filepath.Join(root, "missing")} {
		args := map[string]any{"method": "read", "params": map[string]string{"ref": "self"}}
		if path != "" {
			args["workspace"] = path
		}
		res, err := parent.CallTool(ctx, &protocol.CallToolParams{Name: "agenta", Arguments: args})
		if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*protocol.TextContent).Text, "workspace") {
			t.Errorf("expected a workspace error for %q, got %+v, %v", path, res, err)
		}
	}
	for _, meta := range []protocol.Meta{{"cwd": root}, {"x-codex-turn-metadata": map[string]string{"cwd": root}}} {
		res, err := parent.CallTool(ctx, &protocol.CallToolParams{
			Name: "agenta", Meta: meta, Arguments: json.RawMessage(`{"method":"read","params":{"ref":"self"}}`),
		})
		if err != nil || res.IsError || !strings.Contains(res.Content[0].(*protocol.TextContent).Text, team) {
			t.Errorf("client cwd did not select the workspace: %+v, %v", res, err)
		}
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
