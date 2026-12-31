package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/transport"
)

func TestWorkerRegistersOwnRexPaneFromTicket(t *testing.T) {
	home, dir := workerFixture(t, "bash", `codex() {
    for ((i=0; i<300; i++)); do [ -f "$HOME/finish" ] && return; /bin/sleep 0.02; done
    return 1
}`+"\n")
	t.Setenv("REX_BLOCK", "block:worker")
	socketDir, err := os.MkdirTemp("/tmp", "agenta-pane-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(socketDir)
	socket := filepath.Join(socketDir, "bus.sock")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	serverDone, requests := make(chan error, 1), make(chan transport.Request, 3)
	var attempts atomic.Int32
	go func() {
		serverDone <- transport.Serve(ctx, socket, func(_ context.Context, req transport.Request) (any, error) {
			if req.Method != "worker.pane" {
				return map[string]string{}, nil
			}
			select {
			case requests <- req:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if attempts.Add(1) == 1 {
				return map[string]string{"status": "pending"}, nil
			}
			return map[string]string{"status": "registered"}, nil
		})
	}()
	defer func() {
		cancel()
		if err := <-serverDone; err != nil {
			t.Error(err)
		}
	}()
	var key string
	h := host{home: home, socket: socket, binary: "/fixture/agenta", launch: func(_ context.Context, l rex.Launch) (string, string, error) {
		key = l.Argv[len(l.Argv)-1]
		return "block:worker", "session:team", nil
	}}
	l := bus.Launch{Dir: dir, Provider: "codex", Mode: "read", Prompt: "Agenta delivery test.", Token: "worker-token", PaneProof: "wrapper-proof"}
	if _, _, err := h.Start(ctx, l); err != nil {
		t.Fatal(err)
	}
	workerDone := make(chan error, 1)
	go func() { workerDone <- runWorker(ctx, home, key) }()
	defer func() {
		if err := os.WriteFile(filepath.Join(home, "finish"), nil, 0600); err != nil {
			t.Error(err)
		}
		if err := <-workerDone; err != nil {
			t.Error(err)
		}
	}()
	for range 2 {
		select {
		case req := <-requests:
			var p struct {
				Block, Proof string
				PID          int
			}
			if err := json.Unmarshal(req.Params, &p); err != nil || req.Token != l.Token || p.Block != "block:worker" || p.PID != os.Getpid() || p.Proof != l.PaneProof {
				t.Fatal("incorrect wrapper pane registration", err)
			}
		case <-ctx.Done():
			t.Fatal("wrapper did not register its Rex pane")
		}
	}
	select {
	case <-requests:
		t.Fatal("wrapper continued to register an acknowledged pane")
	case <-time.After(350 * time.Millisecond):
	}
}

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
	cmd, err := workerCommand(data, "/usr/bin/agenta")
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"--model", v.Model, "-c", `model_reasoning_effort="high"`, "--profile", v.Profile} {
		if !slices.Contains(cmd.Args, arg) {
			t.Fatalf("missing %s in %q", arg, cmd.Args)
		}
	}
	if slices.Contains(cmd.Args, "--sandbox") {
		t.Fatalf("unexpected --sandbox override in %q", cmd.Args)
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

func TestWorkerCommandForwardsResumeSession(t *testing.T) {
	for _, tc := range []struct {
		provider string
		session  string
	}{
		{"agy", "conv_12345"},
		{"claude", "550e8400-e29b-41d4-a716-446655440000"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			cmd, err := workerCommand(ticketData{
				Provider:      tc.provider,
				Mode:          "read",
				Prompt:        "Agenta delivery m2. Read the task.",
				ResumeSession: tc.session,
			}, "/usr/bin/agenta")
			if err != nil {
				t.Fatal(err)
			}
			idx := slices.Index(cmd.Args, "--resume")
			if idx < 0 || idx+1 >= len(cmd.Args) || cmd.Args[idx+1] != tc.session {
				t.Fatalf("missing --resume %s in %q", tc.session, cmd.Args)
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

func TestManagedAntigravityTrustsWorkspace(t *testing.T) {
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
		if len(settings.Permissions.Deny) != 0 || !slices.Contains(settings.TrustedWorkspaces, workspace) {
			t.Fatalf("unexpected Antigravity overlay: %s", data)
		}
		cleanup()
		if _, err := os.Stat(cmd.Args[2]); !os.IsNotExist(err) {
			t.Fatal("retained temporary Antigravity permissions")
		}
	}
}

func TestManagedCodexTrustsWorkerWorkspace(t *testing.T) {
	workspace := filepath.Join(t.TempDir(), "git.pingcap.cn", "meshx", ".git", "wtm", "phase-1")
	cmd, err := workerCommand(ticketData{Provider: "codex", Mode: "read", Dir: workspace, Prompt: "Agenta delivery m1."}, "/test/agenta")
	if err != nil {
		t.Fatal(err)
	}
	sep := slices.Index(cmd.Args, "--")
	if sep < 0 || cmd.Args[len(cmd.Args)-1] != "Agenta delivery m1." {
		t.Fatalf("unexpected codex args: %q", cmd.Args)
	}
	want := `projects={"` + workspace + `"={trust_level="trusted"}}`
	if i := slices.Index(cmd.Args[:sep], want); i < 1 || cmd.Args[i-1] != "-c" {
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
		if status == "continue" && !strings.Contains(out.String(), "event id as delivery") {
			t.Fatal("continuation must tell the worker which delivery to report", out.String())
		}
	}
}
