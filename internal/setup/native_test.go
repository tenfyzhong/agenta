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

	"github.com/tenfyzhong/agenta"
	"go.yaml.in/yaml/v3"
)

func TestInstalledHostNativePlugin(t *testing.T) {
	// Exercise the PR checkout, including changes not yet on GitHub main.
	t.Setenv("AGENTA_PLUGIN_SOURCE", "checkout")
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
				verifyNativeSubscriptions(t, ctx, host, home)
			}
			for _, dry := range []bool{true, false, false} {
				result, err := Uninstall(ctx, []string{host}, dry)
				if err != nil || len(result.Clients) != 1 {
					t.Fatalf("native uninstall %s: %+v %v", host, result, err)
				}
				if args != nil {
					raw, err := runPluginCommand(ctx, home, host, args...)
					if err != nil || strings.Contains(string(raw), "agenta") != dry {
						t.Fatalf("native inventory after uninstall dry=%t: %s %v", dry, raw, err)
					}
				}
			}
			if _, err := os.Stat(filepath.Join(home, "state", "bus.sqlite")); !os.IsNotExist(err) {
				t.Fatal("setup started daemon")
			}
		})
	}
}

func verifyNativeSkill(t *testing.T, ctx context.Context, host, home string) {
	t.Helper()
	// Limit YAML decoding to the front matter of the SKILL.md the installer ships.
	header, _, ok := bytes.Cut(agenta.Skill, []byte("\n---\n"))
	if !ok {
		t.Fatal("missing bundled skill front matter delimiter")
	}
	var skill struct{ Name, Description string }
	if err := yaml.Unmarshal(header, &skill); err != nil {
		t.Fatalf("read bundled skill metadata: %v", err)
	}
	if skill.Name != pluginName || strings.TrimSpace(skill.Description) == "" {
		t.Fatalf("invalid bundled skill metadata: %+v", skill)
	}
	t.Setenv("PI_OFFLINE", "1")
	if host == "omp" {
		raw, err := runPluginCommand(ctx, home, host, "render-system", "--no-project", "--no-rules")
		if err != nil {
			t.Fatalf("render OMP system prompt: %v", err)
		}
		if !strings.Contains(string(raw), skill.Description) {
			t.Fatalf("OMP did not render the installed skill description %q", skill.Description)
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
			if strings.Contains(c.Name, skill.Name) && strings.Contains(c.Description, skill.Description) {
				return
			}
		}
		t.Fatalf("native %s did not discover the installed Skill: %s", host, lines.Bytes())
	}
	_ = cmd.Wait()
	t.Fatalf("native %s failed to list loaded commands: %v %s", host, lines.Err(), diagnostic.String())
}

// Observe the callbacks registered by the installed extension in a real
// host process. No command-line extension flags or model calls are used.
func verifyNativeSubscriptions(t *testing.T, ctx context.Context, host, home string) {
	t.Helper()
	t.Setenv("AGENTA_TOKEN", "")
	dir := filepath.Join(home, "config/agenta/plugins", packageDir)
	idle := "agent_settled"
	if host == "omp" {
		dir = filepath.Join(home, ".omp/plugins/node_modules/agenta")
		idle = "agent_end"
	}
	path := filepath.Join(dir, "extensions", host+".ts")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	events := filepath.Join(home, "subscribed")
	t.Setenv("AGENTA_TEST_EVENTS", events)
	hook := `import {appendFileSync} from 'node:fs';
function observe(api) {
    return new Proxy(api, {get(target, key) {
        if (key !== 'on') return target[key];
        return (event, handler) => {
            const result = target.on(event, handler);
            appendFileSync(process.env.AGENTA_TEST_EVENTS, event + '\n');
            return result;
        };
    }});
}
`
	source := hook + strings.Replace(string(original), "attachRoot(api,", "attachRoot(observe(api),", 1)
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.WriteFile(path, original, 0600); err != nil {
			t.Error(err)
		}
	}()
	cmd := exec.CommandContext(ctx, host, "--mode", "rpc", "--session-dir", filepath.Join(home, "sessions"))
	cmd.Dir = home
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var body []byte
	for time.Now().Before(deadline) {
		body, _ = os.ReadFile(events)
		if strings.Contains(string(body), "session_shutdown") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	for _, event := range []string{"session_start", "message_end", idle, "session_shutdown"} {
		if strings.Count(string(body), event+"\n") != 1 {
			t.Fatalf("expected a single %s subscription in %s, got %q: %s", event, host, body, diagnostic.String())
		}
	}
}
