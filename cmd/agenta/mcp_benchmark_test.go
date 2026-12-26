package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

// BenchmarkMCP measures the HTTP client against a running Agenta daemon.
// Both cases exclude compilation, daemon startup and token provisioning.
func BenchmarkMCP(b *testing.B) {
	root := b.TempDir()
	binary := filepath.Join(root, "agenta")
	if out, err := exec.CommandContext(b.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		b.Fatalf("build agenta: %v\n%s", err, out)
	}
	command := func(ctx context.Context, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = root
		cmd.Env = append(daemonEnvironment(os.Environ(), filepath.Join(root, "data")),
			"AGENTA_MCP_PORT=0", "XDG_CONFIG_HOME="+filepath.Join(root, "config"))
		return cmd
	}
	b.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := command(ctx, "stop").Run(); err != nil {
			b.Error(err)
		}
	})
	config := testMCPSetup(b, command(b.Context(), "mcp", "setup", "claude"), root)
	connect := func(b *testing.B) *protocol.ClientSession {
		b.Helper()
		s, err := config.connect(b.Context())
		if err != nil {
			b.Fatal(err)
		}
		return s
	}
	call := func(b *testing.B, s *protocol.ClientSession) {
		b.Helper()
		result, err := s.CallTool(b.Context(), &protocol.CallToolParams{
			Name: "agenta", Arguments: json.RawMessage(`{"method":"help"}`),
		})
		if err != nil || result.IsError || len(result.Content) == 0 {
			b.Fatalf("call Agenta help: %v", err)
		}
	}
	b.Run("ConnectCallClose", func(b *testing.B) {
		for b.Loop() {
			session := connect(b)
			call(b, session)
			if err := session.Close(); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("WarmCall", func(b *testing.B) {
		session := connect(b)
		defer func() { _ = session.Close() }()
		call(b, session)
		for b.Loop() {
			call(b, session)
		}
	})
}
