package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListenMCPUsesConfiguredPort(t *testing.T) {
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	target := probe.Addr().String()
	port := probe.Addr().(*net.TCPAddr).Port
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	writePortConfig(t, fmt.Sprintf("mcp_port = %d\n", port))
	listener, err := listenMCP()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	if got := listener.Addr().String(); got != target {
		t.Fatalf("listening on %s, want %s", got, target)
	}
}

func TestListenMCPRejectsInvalidConfigPort(t *testing.T) {
	for _, value := range []string{`"2200"`, "0", "65536", "-1", "1.5", "true", "[2200]"} {
		t.Run(value, func(t *testing.T) {
			path := writePortConfig(t, "mcp_port = "+value+"\n")
			listener, err := listenMCP()
			if err == nil {
				_ = listener.Close()
				t.Fatal("listened with invalid mcp_port")
			}
			if !strings.Contains(err.Error(), "mcp_port") || !strings.Contains(err.Error(), path) {
				t.Fatalf("error %q should identify mcp_port in %s", err, path)
			}
		})
	}
}

func TestListenMCPReportsPortConflict(t *testing.T) {
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	writePortConfig(t, fmt.Sprintf("mcp_port = %d\n", busy.Addr().(*net.TCPAddr).Port))
	listener, err := listenMCP()
	if err == nil {
		_ = listener.Close()
		t.Fatal("listened with an occupied port")
	}
	if !strings.Contains(err.Error(), "config.toml") || !strings.Contains(err.Error(), "mcp_port") {
		t.Fatalf("expected guidance for changing the port in config.toml, got %v", err)
	}
}

func writePortConfig(t *testing.T, contents string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AGENTA_MCP_PORT", "")
	dir = filepath.Join(dir, "agenta")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
