package main

import (
	"context"
	"encoding/json"
	"github.com/tenfyzhong/agenta/internal/adapter/rex"
	"github.com/tenfyzhong/agenta/internal/bus"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateOneShotTicket(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "codex")
	if e := os.WriteFile(bin, []byte("#!/bin/sh\nexit 1\n"), 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("PATH", home)
	var argv []string
	h := host{home: home, binary: "/fake/agenta", launch: func(_ context.Context, l rex.Launch) (string, string, error) {
		if l.Session != "session:1" || l.Team != "查询性能优化方案" || l.Member != "Optimize Uploads" || l.Dir != home {
			t.Fatal("wrong Rex placement", l)
		}
		argv = l.Argv
		return "b1", "session:1", nil
	}}
	v := bus.Launch{Member: "a1", Team: "g1", Dir: home, Provider: "codex", Mode: "read", Token: "secret", Prompt: "Agenta delivery m1.", Title: "Optimize Uploads", SessionTitle: "查询性能优化方案", RexSession: "session:1"}
	if _, session, e := h.Start(context.Background(), v); e != nil || session != "session:1" {
		t.Fatal(e, session)
	}
	if strings.Contains(strings.Join(argv, " "), "secret") {
		t.Fatal("secret exposed in Rex argv")
	}
	ticket := argv[len(argv)-1]
	data, e := claim(home, ticket)
	if e != nil {
		t.Fatal(e)
	}
	if data.Token != v.Token || data.Executable != bin {
		t.Fatal("wrong ticket")
	}
	if _, e = claim(home, ticket); e == nil {
		t.Fatal("replay")
	}
	if _, e = claim(home, "../outside"); e == nil {
		t.Fatal("unsafe path")
	}
}

func TestWorkerResolvesUnpinnedProviderInShellPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENTA_MCP_URL", "http://127.0.0.1:2200/mcp")
	t.Setenv("PATH", dir)
	ticket := ticketData{Provider: "codex", Mode: "read", Prompt: "Agenta delivery m1."}
	if _, err := workerCommand(ticket, "/test/agenta"); err == nil {
		t.Fatal("missing provider accepted")
	}
	bin := filepath.Join(dir, "codex")
	if err := os.Symlink("/bin/sh", bin); err != nil {
		t.Fatal(err)
	}
	cmd, err := workerCommand(ticket, "/test/agenta")
	if err != nil || cmd.Path != bin {
		t.Fatalf("provider from the login shell = %v, %v", cmd, err)
	}
	t.Chdir(dir)
	t.Setenv("PATH", ".")
	if _, err := workerCommand(ticket, "/test/agenta"); err == nil {
		t.Fatal("accepted a provider from the current directory")
	}
}

func TestHooksOnlyDispatchPublicOutput(t *testing.T) {
	t.Setenv("AGENTA_TOKEN", "credential")
	var got map[string]any
	send := func(method string, p json.RawMessage) error {
		if method != "event" {
			t.Fatal(method)
		}
		return json.Unmarshal(p, &got)
	}
	e := relay("codex", strings.NewReader(`{"hook_event_name":"Stop","session_id":"s","turn_id":"t","last_assistant_message":"ok","private":"hidden"}`), send)
	if e != nil || got["text"] != "ok" || got["private"] != nil {
		t.Fatal(e, got)
	}
}

func TestTitledHookDelivery(t *testing.T) {
	for _, text := range []string{"Optimize SQL\nAgenta delivery m13. Call receive.", "private input\nUnrelated"} {
		var got map[string]string
		raw, _ := json.Marshal(map[string]string{"kind": "start", "text": text})
		err := relay("event", strings.NewReader(string(raw)), func(_ string, p json.RawMessage) error { return json.Unmarshal(p, &got) })
		if err != nil || (strings.HasPrefix(text, "Optimize") && got["text"] != text) || (strings.HasPrefix(text, "private") && got["text"] != "") {
			t.Fatal(err, got)
		}
	}
}

func TestIsolatedProviderExecutableAndConfig(t *testing.T) {
	for _, provider := range []string{"codex", "claude", "agy", "opencode", "pi", "omp"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("AGENTA_HOME", t.TempDir())
			t.Setenv("AGENTA_MCP_URL", "http://127.0.0.1:2200/mcp")
			t.Setenv("OPENCODE_CONFIG_CONTENT", `{"env":{"secret":"private-value"}}`)
			bin := "/pinned/" + provider
			cmd, e := workerCommand(ticketData{Provider: provider, Executable: bin, Mode: "read", Prompt: "Agenta delivery m1."}, "/usr/bin/agenta")
			if e != nil {
				t.Fatal(e)
			}
			if cmd.Path != bin || strings.Contains(strings.Join(cmd.Args, " "), "private-value") {
				t.Fatal(cmd.Path, cmd.Args)
			}
			if provider == "opencode" && (!strings.Contains(strings.Join(cmd.Env, " "), "private-value") || cmd.Args[1] != "--standalone") {
				t.Fatal("missing OpenCode config or standalone mode")
			}
		})
	}
}

func TestSharedReadCheckoutKeepsOriginalEdits(t *testing.T) {
	d := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = d
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + d, "GIT_CONFIG_NOSYSTEM=1"}
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(out))
		}
	}
	git("init", "-q")
	file := filepath.Join(d, "foo")
	change := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	change("initial")
	git("add", "foo")
	git("-c", "user.name=Fixture", "-c", "user.email=test@example.org", "commit", "-qm", "Initial")
	change("user edit")
	h := host{}
	dir, base, e := h.Prepare(t.Context(), bus.Launch{Root: d, Mode: "read"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = h.Verify(t.Context(), dir, "read", base); e != nil {
		t.Fatal(e)
	}
	change("other edit")
	if _, e = h.Verify(t.Context(), dir, "read", base); e == nil {
		t.Fatal("missed tracked drift")
	}
}

func TestManagedAntigravityRestrictsDesktopTool(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home := t.TempDir()
	for _, provider := range []string{"agy", "antigravity"} {
		cmd, err := workerCommand(ticketData{Provider: provider, Executable: "/test/agy", Mode: "read", Prompt: "Agenta delivery m1."}, "/test/agenta")
		if err != nil {
			t.Fatal(err)
		}
		cleanup, err := prepareWorkerSettings(cmd, home, provider)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		if cmd.Args[1] != "--settings" || filepath.Dir(cmd.Args[2]) != home || cmd.Args[len(cmd.Args)-1] != "Agenta delivery m1." {
			t.Fatal("missing per-worker Antigravity settings")
		}
		if _, err := os.Stat(cmd.Args[2]); err != nil {
			t.Fatal(err)
		}
		cleanup()
		if _, err := os.Stat(cmd.Args[2]); !os.IsNotExist(err) {
			t.Fatal("retained temporary Antigravity permissions")
		}
	}
}
