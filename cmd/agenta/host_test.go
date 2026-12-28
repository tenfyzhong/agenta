package main

import (
	"context"
	"encoding/json"
	"github.com/tenfyzhong/agenta/internal/adapter/rex"
	"github.com/tenfyzhong/agenta/internal/bus"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
		if l.Session != "session:1" || l.Team != "Query performance review 🚀" || l.Member != "Optimize Uploads" || l.Dir != home {
			t.Fatal("wrong Rex placement", l)
		}
		argv = l.Argv
		return "b1", "session:1", nil
	}}
	v := bus.Launch{Member: "a1", Team: "g1", Dir: home, Provider: "codex", Mode: "read", Token: "secret", Prompt: "Agenta delivery m1.", Title: "Optimize Uploads", SessionTitle: "Query performance review 🚀", RexSession: "session:1"}
	v.Model, v.Effort, v.Profile = "custom-model", "high", "work"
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
	if data.Token != v.Token || data.Provider != v.Provider || data.Dir != home {
		t.Fatal("wrong ticket")
	}
	t.Setenv("AGENTA_MCP_URL", "http://127.0.0.1:2200/mcp")
	cmd, err := workerCommand(data, "/usr/bin/agenta")
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"--model", v.Model, "-c", `model_reasoning_effort="high"`, "--profile", v.Profile, "--sandbox", "read-only"} {
		if !slices.Contains(cmd.Args, arg) {
			t.Fatalf("missing %s in %q", arg, cmd.Args)
		}
	}
	if cmd.Args[len(cmd.Args)-1] != v.Prompt {
		t.Fatal("provider options must precede the prompt")
	}
	if _, e = claim(home, ticket); e == nil {
		t.Fatal("replay")
	}
	if _, e = claim(home, "../outside"); e == nil {
		t.Fatal("unsafe path")
	}
}

func TestStartPrefersTeamTitleForRexSession(t *testing.T) {
	home := t.TempDir()
	var got rex.Launch
	h := host{home: home, binary: "/fake/agenta", launch: func(_ context.Context, l rex.Launch) (string, string, error) {
		got = l
		return "block:1", "session:1", nil
	}}
	launch := bus.Launch{
		Member: "a1", Team: "g1", Dir: home, Provider: "codex", Mode: "read",
		Token: "secret", Prompt: "Agenta delivery m1.",
		TeamTitle: "MeshX Eval TestGen", SessionTitle: "Eval TestGen Implementation", Title: "Fix TestGen Review Findings",
	}
	if _, _, err := h.Start(context.Background(), launch); err != nil {
		t.Fatal(err)
	}
	if got.Team != "MeshX Eval TestGen" || got.Member != "Fix TestGen Review Findings" {
		t.Fatalf("Rex launch titles = (Team=%q, Member=%q), want (%q, %q)", got.Team, got.Member, launch.TeamTitle, launch.Title)
	}
}

func TestProviderOptionsKeepLaunchBoundaries(t *testing.T) {
	t.Setenv("AGENTA_HOME", t.TempDir())
	t.Setenv("AGENTA_MCP_URL", "http://127.0.0.1:2200/mcp")
	for _, provider := range []string{"codex", "claude", "agy", "pi", "omp", "opencode"} {
		t.Run(provider, func(t *testing.T) {
			data := ticketData{Provider: provider, Mode: "read", Prompt: "Agenta delivery m1.", Model: "test-model", Effort: "high"}
			cmd, err := workerCommand(data, "/usr/bin/agenta")
			if provider == "opencode" {
				if err == nil {
					t.Fatal("unsupported OpenCode model accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cmd.Args[0] != provider || !slices.Contains(cmd.Args, data.Model) || cmd.Args[len(cmd.Args)-1] != data.Prompt {
				t.Fatal(cmd.Args)
			}
		})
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
			cmd, e := workerCommand(ticketData{Provider: provider, Mode: "read", Prompt: "Agenta delivery m1."}, "/usr/bin/agenta")
			if e != nil {
				t.Fatal(e)
			}
			if cmd.Args[0] != provider || strings.Contains(strings.Join(cmd.Args, " "), "private-value") {
				t.Fatal(cmd.Args)
			}
			if provider == "opencode" && cmd.Args[1] != "--standalone" {
				t.Fatal("missing OpenCode standalone mode")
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

func TestManagedAntigravityRestrictsDesktopToolAndTrustsWorkspace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	home := t.TempDir()
	workspace := t.TempDir()
	for _, provider := range []string{"agy", "antigravity"} {
		cmd, err := workerCommand(ticketData{Provider: provider, Mode: "read", Dir: workspace, Prompt: "Agenta delivery m1."}, "/test/agenta")
		if err != nil {
			t.Fatal(err)
		}
		cleanup, err := prepareWorkerSettings(cmd, home, provider, workspace)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		if cmd.Args[1] != "--settings" || filepath.Dir(cmd.Args[2]) != home || cmd.Args[len(cmd.Args)-1] != "Agenta delivery m1." {
			t.Fatal("missing per-worker Antigravity settings")
		}
		data, err := os.ReadFile(cmd.Args[2])
		if err != nil {
			t.Fatal(err)
		}
		var settings struct {
			Permissions       struct{ Deny []string } `json:"permissions"`
			TrustedWorkspaces []string                `json:"trustedWorkspaces"`
		}
		if err := json.Unmarshal(data, &settings); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(settings.Permissions.Deny, "mcp(agenta/*)") || !slices.Contains(settings.TrustedWorkspaces, workspace) {
			t.Fatalf("unexpected Antigravity overlay: %s", data)
		}
		cleanup()
		if _, err := os.Stat(cmd.Args[2]); !os.IsNotExist(err) {
			t.Fatal("retained temporary Antigravity permissions")
		}
	}
}

func TestManagedCodexTrustsWorkerWorkspace(t *testing.T) {
	t.Setenv("AGENTA_MCP_URL", "http://127.0.0.1:2200/mcp")
	workspace := t.TempDir()
	cmd, err := workerCommand(ticketData{Provider: "codex", Mode: "read", Dir: workspace, Prompt: "Agenta delivery m1."}, "/test/agenta")
	if err != nil {
		t.Fatal(err)
	}
	sep := slices.Index(cmd.Args, "--")
	if sep < 0 || cmd.Args[len(cmd.Args)-1] != "Agenta delivery m1." {
		t.Fatalf("unexpected codex args: %q", cmd.Args)
	}
	want := `projects.` + `"` + workspace + `"` + `.trust_level="trusted"`
	if !slices.Contains(cmd.Args[:sep], want) {
		t.Fatalf("missing codex trust override %s in %q", want, cmd.Args)
	}
}

func TestRelayAntigravityContinuation(t *testing.T) {
	var got map[string]any
	err := relay("agy", strings.NewReader(`{"hookEventName":"Stop","conversationId":"s","terminationReason":"NO_TOOL_CALL","fullyIdle":true,"continuationActive":true}`), func(_ string, p json.RawMessage) error { return json.Unmarshal(p, &got) })
	if err != nil || got["continuation_active"] != true {
		t.Fatal(got, err)
	}
}

func TestStopResponseRequestsExplicitReport(t *testing.T) {
	t.Setenv("AGENTA_TOKEN", "credential")
	for _, status := range []string{"continue", "awaiting_result", "ignored"} {
		input := strings.NewReader(`{"hookEventName":"Stop","conversationId":"s","terminationReason":"NO_TOOL_CALL","fullyIdle":true}`)
		var out strings.Builder
		err := hook("agy", input, &out, func(_ string, p json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(map[string]string{"status": status})
		})
		if err != nil || strings.Contains(out.String(), "agenta call complete") != (status == "continue") {
			t.Fatal(err, out.String())
		}
	}
}
