package setup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInstalledHostNativePlugin(t *testing.T) {
	if os.Getenv("AGENTA_TEST_NATIVE") != "1" {
		t.Skip("set AGENTA_TEST_NATIVE=1 to use installed host CLIs")
	}
	for _, host := range Clients() {
		t.Run(host, func(t *testing.T) {
			if _, err := exec.LookPath(host); err != nil {
				t.Skipf("%s unavailable: %v", host, err)
			}
			home := t.TempDir()
			if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
			t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, ".pi", "agent"))
			t.Setenv("PI_CONFIG_DIR", "")
			t.Setenv("OMP_PROFILE", "")
			t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
			t.Setenv("AGENTA_HOME", filepath.Join(home, "state"))
			t.Setenv("OPENCODE_CONFIG_DIR", "")
			t.Setenv("OPENCODE_CONFIG", "")
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			for range 2 {
				r, err := Configure(ctx, []string{host}, false)
				if err != nil || len(r) != 1 {
					t.Fatalf("native install: %v %v", r, err)
				}
			}
			args := []string{"plugin", "list"}
			switch host {
			case "agy", "claude", "codex":
				args = append(args, "--json")
			case "pi":
				args = []string{"list"}
			case "opencode":
				args = nil
			}
			if args != nil {
				raw, err := runPluginCommand(ctx, home, host, args...)
				if err != nil || !strings.Contains(string(raw), "agenta") {
					t.Fatalf("native plugin list: %s %v", raw, err)
				}
			}
			if host == "pi" || host == "omp" {
				verifyNativeSkill(t, ctx, host, home)
			}
			if _, err := os.Stat(filepath.Join(home, "state", "bus.sqlite")); !os.IsNotExist(err) {
				t.Fatal("setup started daemon")
			}
		})
	}
}

func verifyNativeSkill(t *testing.T, ctx context.Context, host, home string) {
	t.Helper()
	t.Setenv("PI_OFFLINE", "1")
	if host == "omp" {
		raw, err := runPluginCommand(ctx, home, host, "render-system", "--no-project", "--no-rules")
		if err != nil || !strings.Contains(string(raw), "Delegate tasks to agy (Antigravity)") {
			t.Fatalf("OMP did not discover the installed Skill: %v", err)
		}
		return
	}
	args := []string{"--mode", "rpc", "--offline", "--session-dir", filepath.Join(home, "sessions")}
	args = append(args, "--no-context-files")
	cmd := exec.CommandContext(ctx, host, args...)
	cmd.Dir = home
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if _, err := io.WriteString(in, "{\"id\":\"skills\",\"type\":\"get_commands\"}\n"); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 4096), 2<<20)
	for lines.Scan() {
		var frame struct {
			ID   string
			Data struct {
				Commands []struct{ Name, Description string }
			}
		}
		if json.Unmarshal(lines.Bytes(), &frame) != nil || frame.ID != "skills" {
			continue
		}
		for _, c := range frame.Data.Commands {
			if strings.Contains(c.Name, "agenta") && strings.Contains(c.Description, "Antigravity") {
				return
			}
		}
		t.Fatalf("native %s did not discover the installed Skill: %s", host, lines.Bytes())
	}
	_ = cmd.Wait()
	t.Fatalf("native %s failed to list loaded commands: %v %s", host, lines.Err(), diagnostic.String())
}
