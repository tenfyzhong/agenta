package setup

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/mcp"
)

const (
	setupParentToken = "client_native_fixture"
	setupWorkerToken = "credential_native_fixture"
)

func TestInstalledPiLoadsOneClickMCP(t *testing.T) {
	out := runNativeMCP(t, "pi", "", "mcp", "list", "--json")
	var result struct {
		Servers []struct {
			Name, State string
			Tools       []string
		}
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("decode Pi MCP discovery: %v", err)
	}
	if len(result.Servers) != 1 {
		t.Fatalf("Pi discovered %d MCP servers, want 1", len(result.Servers))
	}
	server := result.Servers[0]
	if server.Name != "agenta" || server.State != "connected" || !slices.Equal(server.Tools, []string{"agenta"}) {
		t.Fatal("Pi did not discover the authenticated Agenta tool")
	}
}

func TestInstalledOMPLoadsOneClickMCP(t *testing.T) {
	args := []string{"render-system", "--tool-prompts", "--no-project", "--no-skills", "--no-rules"}
	for _, scope := range []struct {
		name  string
		token string
	}{
		{"parent", ""},
		{"worker", setupWorkerToken},
	} {
		t.Run(scope.name, func(t *testing.T) {
			out := runNativeMCP(t, "omp", scope.token, args...)
			if !strings.Contains(string(out), "mcp__agenta_agenta") {
				t.Fatalf("OMP did not discover the Agenta tool using the %s credential", scope.name)
			}
		})
	}
}

func runNativeMCP(t *testing.T, name, workerToken string, args ...string) []byte {
	t.Helper()
	if os.Getenv("AGENTA_TEST_NATIVE") != "1" {
		t.Skip("set AGENTA_TEST_NATIVE=1 to exercise the installed CLI")
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	home := t.TempDir()
	config := filepath.Join(home, "config")
	agentDir := filepath.Join(home, "agent")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("PI_CONFIG_DIR", "")
	t.Setenv("OMP_PROFILE", "")
	t.Setenv("PI_PROFILE", "")
	var authorized atomic.Bool
	expected := setupParentToken
	if workerToken != "" {
		expected = workerToken
	}
	handler := mcp.NewHandler(func(_ context.Context, token string) mcp.Handler {
		if token != expected {
			return nil
		}
		authorized.Store(true)
		return func(context.Context, string, string, string, string, json.RawMessage) (any, error) {
			return map[string]string{"status": "ok"}, nil
		}
	})
	server := httptest.NewServer(handler)
	t.Cleanup(handler.Close)
	t.Cleanup(server.Close)
	if _, err := Configure([]string{name}, false, func(string) (Credential, error) {
		return Credential{URL: server.URL + "/mcp", Token: setupParentToken}, nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=" + path,
		"XDG_CONFIG_HOME=" + config,
		"XDG_DATA_HOME=" + filepath.Join(home, "data"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"XDG_STATE_HOME=" + filepath.Join(home, "state"),
		"PI_CODING_AGENT_DIR=" + agentDir,
		"PI_OFFLINE=1",
		"OMP_MCP_STARTUP_TIMEOUT_MS=5000",
	}
	if workerToken != "" {
		cmd.Env = append(cmd.Env, "AGENTA_TOKEN="+workerToken)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s MCP discovery: %v\n%s", name, err, out)
	}
	if !authorized.Load() {
		t.Fatalf("%s did not authenticate with the expected bearer", name)
	}
	return out
}
