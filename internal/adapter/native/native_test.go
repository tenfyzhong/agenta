package native

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestCommandStartsNativeTUI(t *testing.T) {
	const binary = "/a path/agenta"
	const prompt = "Agenta delivery abc123. Read the task."
	for _, tc := range []struct {
		provider string
		mode     string
		want     []string
	}{
		{"codex", "read", []string{"codex", prompt}},
		{"codex", "write", []string{"codex", prompt}},
		{"claude", "read", []string{"claude", "--permission-mode", "plan", prompt}},
		{"claude", "write", []string{"claude", "--permission-mode", "manual", prompt}},
		{"agy", "read", []string{"agy", "--mode", "plan", "--sandbox", "--prompt-interactive", prompt}},
		{"antigravity", "write", []string{"agy", "--prompt-interactive", prompt}},
	} {
		t.Run(tc.provider+"/"+tc.mode, func(t *testing.T) {
			argv, err := Command(tc.provider, binary, prompt, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			var present []string
			for _, value := range argv {
				if slices.Contains(tc.want, value) {
					present = append(present, value)
				}
			}
			if !slices.Equal(present, tc.want) || argv[0] != tc.want[0] {
				t.Fatalf("unexpected argv: %q", argv)
			}
			if tc.provider == "codex" {
				for _, arg := range argv {
					if arg == "-s" || strings.HasPrefix(arg, "--sandbox") || strings.HasPrefix(arg, "sandbox_mode=") || strings.HasPrefix(arg, "default_permissions=") {
						t.Errorf("%s worker overrides Codex configuration with %q", tc.mode, arg)
					}
				}
			}
			if tc.provider == "codex" && strings.Contains(strings.Join(argv, " "), "mcp_servers.") {
				t.Fatalf("Codex must use the worker CLI without injecting MCP: %q", argv)
			}
			for _, flag := range []string{"--print", "--dangerously-bypass-hook-trust", "--dangerously-skip-permissions"} {
				if slices.Contains(argv, flag) {
					t.Fatalf("unsafe or non-interactive flag in %q", argv)
				}
			}
		})
	}
}

func TestCommandScopesNativeHooks(t *testing.T) {
	const binary = "/work with 'quotes'/agenta"
	const direct = `exec '/work with '\''quotes'\''/agenta' hook `
	command, err := Command("claude", binary, "Agenta delivery a1.", "write")
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	i := slices.Index(command, "--settings")
	if i < 0 || json.Unmarshal([]byte(command[i+1]), &settings) != nil {
		t.Fatalf("missing inline settings in %q", command)
	}
	for _, name := range []string{"UserPromptSubmit", "Stop", "StopFailure", "SessionEnd"} {
		if got := settings.Hooks[name]; len(got) != 1 || len(got[0].Hooks) != 1 ||
			got[0].Hooks[0].Type != "command" || got[0].Hooks[0].Command != direct+"claude" {
			t.Errorf("invalid %s hook: %#v", name, got)
		}
	}
}

func TestCodexHooksSurviveBinaryPathChanges(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "agenta 'v2' $HOME")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\ncat\n"), 0700); err != nil {
		t.Fatal(err)
	}
	command, err := Command("codex", binary, "Agenta delivery a1.", "read")
	if err != nil {
		t.Fatal(err)
	}
	previous, err := Command("codex", "/opt/agenta/v1/bin/agenta", "Agenta delivery a1.", "read")
	if err != nil || !slices.Equal(command, previous) {
		t.Fatalf("Codex hook definitions changed with binary path: %v", err)
	}
	var settings struct {
		Hooks map[string][]hookGroup `toml:"hooks"`
	}
	for _, arg := range command {
		if strings.HasPrefix(arg, "hooks.") {
			if err := toml.Unmarshal([]byte(arg), &settings); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, event := range []string{"UserPromptSubmit", "Stop", "Interrupt", "SessionEnd"} {
		groups := settings.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 || groups[0].Hooks[0].Type != "command" {
			t.Fatalf("invalid %s hook: %v", event, groups)
		}
		for _, shell := range []string{"sh", "fish"} {
			t.Run(event+"/"+shell, func(t *testing.T) {
				checkCodexHook(t, shell, binary, event, groups[0].Hooks[0].Command)
			})
		}
	}
}

func checkCodexHook(t *testing.T, shell, binary, event, command string) {
	t.Helper()
	program, err := exec.LookPath(shell)
	if err != nil {
		t.Skip(shell + " is unavailable")
	}
	dir := filepath.Dir(binary)
	for _, path := range []string{binary, filepath.Base(binary), ""} {
		cmd := exec.CommandContext(t.Context(), program, "-lc", command)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "AGENTA_BIN=" + path, "PATH=" + dir + ":/usr/bin:/bin"}
		cmd.Stdin = strings.NewReader(event)
		out, err := cmd.Output()
		if path == binary {
			if err != nil || string(out) != "hook\ncodex\n"+event {
				t.Errorf("%s: %v %q", event, err, out)
			}
		} else if err == nil || len(out) != 0 {
			t.Errorf("%s accepted invalid executable %q", event, path)
		}
	}
}

func TestCommandPreservesTitledPrompt(t *testing.T) {
	const title = "Optimize sources and governance (phase 1)"
	const prompt = title + "\nAgenta delivery abc123. Read the task."
	for _, provider := range []string{"codex", "claude", "claude-code", "agy"} {
		t.Run(provider, func(t *testing.T) {
			argv, err := Command(provider, "/bin/agenta", prompt, "read")
			if err != nil {
				t.Fatal(err)
			}
			if argv[len(argv)-1] != prompt {
				t.Fatalf("initial prompt changed in %q", argv)
			}
			name := slices.Index(argv, "--name")
			if provider == "claude" || provider == "claude-code" {
				if name < 0 || name+1 >= len(argv)-2 || argv[name+1] != title {
					t.Fatalf("Claude session display name missing from %q", argv)
				}
			} else if name != -1 || slices.Contains(argv, "--title") {
				t.Fatalf("unexpected display name argument for %s in %q", provider, argv)
			}
		})
	}
}

func TestCommandLeavesUntitledClaudePromptUnnamed(t *testing.T) {
	for _, prompt := range []string{"Agenta delivery abc123. Read the task.", "Ordinary session 🌐\nAgenta delivery abc123. Read the task.", "Review the sources"} {
		argv, err := Command("claude", "/bin/agenta", prompt, "read")
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(argv, "--name") || argv[len(argv)-1] != prompt {
			t.Fatalf("untitled prompt changed in %q", argv)
		}
	}
}

func TestCommandRejectsInvalidInputs(t *testing.T) {
	for _, tc := range [][4]string{
		{"unknown", "/a/agenta", "hello", "read"},
		{"codex", "agenta", "hello", "read"},
		{"codex", "/a/agenta", "", "read"},
		{"codex", "/a/agenta", "hello", "unsafe"},
		{"codex", "/a/agenta", "hello", ""},
	} {
		if _, err := Command(tc[0], tc[1], tc[2], tc[3]); err == nil {
			t.Errorf("accepted invalid input %q", tc)
		}
	}
}

func TestCommandWithResume(t *testing.T) {
	const binary = "/a path/agenta"
	const prompt = "Discuss architecture\nAgenta delivery abc123. Read the task."

	for _, tc := range []struct {
		provider string
		mode     string
		session  string
		want     []string
	}{
		{"agy", "read", "conv-123_ABC", []string{"agy", "--mode", "plan", "--sandbox", "--resume", "conv-123_ABC", "--prompt-interactive", prompt}},
		{"antigravity", "write", "conv-456", []string{"agy", "--resume", "conv-456", "--prompt-interactive", prompt}},
		{"claude", "read", "550e8400-e29b-41d4-a716-446655440000", []string{"claude", "--resume", "550e8400-e29b-41d4-a716-446655440000", "--permission-mode", "plan", prompt}},
		{"claude-code", "write", "123e4567-e89b-12d3-a456-426614174000", []string{"claude", "--resume", "123e4567-e89b-12d3-a456-426614174000", "--permission-mode", "manual", prompt}},
	} {
		t.Run(tc.provider+"/"+tc.mode, func(t *testing.T) {
			argv, err := CommandWithResume(tc.provider, binary, prompt, tc.mode, tc.session)
			if err != nil {
				t.Fatal(err)
			}
			var present []string
			for _, value := range argv {
				if slices.Contains(tc.want, value) {
					present = append(present, value)
				}
			}
			if !slices.Equal(present, tc.want) || argv[0] != tc.want[0] || argv[len(argv)-1] != prompt {
				t.Fatalf("unexpected argv: %q", argv)
			}
			if strings.HasPrefix(tc.provider, "claude") {
				if !slices.Contains(argv, "--settings") {
					t.Fatalf("missing hooks settings on resumed claude command: %q", argv)
				}
				if slices.Contains(argv, "--name") {
					t.Fatalf("resumed claude command should not overwrite session name: %q", argv)
				}
			}
		})
	}

	// Reject unsupported provider or invalid resume session IDs (including non-UUID Claude names/search terms).
	for _, tc := range []struct {
		provider string
		session  string
	}{
		{"codex", "thread-1"},
		{"agy", "-badflag"},
		{"agy", "bad id"},
		{"agy", "bad/path"},
		{"agy", "bad\nid"},
		{"claude", "-badflag"},
		{"claude", "bad id"},
		{"claude", "bad\x00id"},
		{"claude", "sess_01"},
		{"claude", "my.session.name"},
		{"claude", "550e8400-e29b-41d4-a716-44665544000"},
	} {
		if _, err := CommandWithResume(tc.provider, binary, prompt, "read", tc.session); err == nil {
			t.Errorf("CommandWithResume(%q, %q) unexpectedly succeeded", tc.provider, tc.session)
		}
	}
}

func TestTrustArgsScopesCodexWorkspaceTrust(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "git.pingcap.cn", "meshx", ".git", "wtm", "real project")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, `link."quoted"\path=1`)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	args, err := TrustArgs("codex", link)
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 2 || args[0] != "-c" || !strings.HasPrefix(args[1], "projects=") {
		t.Fatalf("expected a single projects override, got %q", args)
	}
	var config struct {
		Projects map[string]map[string]string `toml:"projects"`
	}
	if err := toml.Unmarshal([]byte(args[1]), &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Projects) != 2 || config.Projects[link]["trust_level"] != "trusted" || config.Projects[resolved]["trust_level"] != "trusted" {
		t.Fatalf("unexpected workspace trust: %v", config.Projects)
	}
	if args, err := TrustArgs("claude", target); err != nil || len(args) != 0 {
		t.Fatalf("TrustArgs(claude) = %q, %v", args, err)
	}
	if args, err := TrustArgs("agy", target); err != nil || len(args) != 0 {
		t.Fatalf("TrustArgs(agy) = %q, %v", args, err)
	}
	for _, bad := range []string{"relative/dir", "/bad\npath"} {
		if _, err := TrustArgs("codex", bad); err == nil {
			t.Errorf("accepted invalid workspace %q", bad)
		}
	}
}

func TestDecodePublicLifecycle(t *testing.T) {
	for _, tc := range []struct {
		provider string
		payload  string
		want     Event
	}{
		{"codex", `{"hook_event_name":"UserPromptSubmit","session_id":"cs","turn_id":"ct","prompt":"Agenta delivery a1. First","last_assistant_message":"old"}`, Event{Kind: "start", Session: "cs", Turn: "ct", Text: "Agenta delivery a1. First"}},
		{"codex", `{"hook_event_name":"Stop","session_id":"cs","turn_id":"ct","last_assistant_message":"public","reasoning":"private"}`, Event{Kind: "stop", Session: "cs", Turn: "ct", Text: "public"}},
		{"codex", `{"hook_event_name":"Interrupt","session_id":"cs","turn_id":"ct","last_assistant_message":"old"}`, Event{Kind: "interrupt", Session: "cs", Turn: "ct", Text: ""}},
		{"codex", `{"hook_event_name":"SessionEnd","session_id":"cs","reason":"exit"}`, Event{Kind: "exit", Session: "cs", Turn: "", Text: ""}},
		{"codex", `{"hook_event_name":"SubagentStop","session_id":"cs","turn_id":"ct","last_assistant_message":"child"}`, Event{Kind: "ignore"}},
		{"claude", `{"hook_event_name":"UserPromptSubmit","session_id":"ls","prompt":"Agenta delivery a2."}`, Event{Kind: "start", Session: "ls", Turn: "", Text: "Agenta delivery a2."}},
		{"claude-code", `{"hook_event_name":"Stop","session_id":"ls","last_assistant_message":"answer"}`, Event{Kind: "stop", Session: "ls", Turn: "", Text: "answer"}},
		{"claude", `{"hook_event_name":"StopFailure","session_id":"ls","last_assistant_message":"authentication_failed"}`, Event{Kind: "interrupt", Session: "ls", Turn: "", Text: ""}},
		{"claude", `{"hook_event_name":"SessionEnd","session_id":"ls","reason":"clear"}`, Event{Kind: "exit", Session: "ls", Turn: "", Text: ""}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","invocationNum":0,"lastUserInput":"Agenta delivery a3."}`, Event{Kind: "start", Session: "as", Turn: "", Text: "Agenta delivery a3."}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","invocationNum":1,"lastUserInput":"Agenta delivery a3."}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"PreInvocation","conversationId":"as","rootConversationId":"other","invocationNum":0,"lastUserInput":"Agenta delivery a3."}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"NO_TOOL_CALL","fullyIdle":true}`, Event{Kind: "stop", Session: "as", Turn: "", Text: ""}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"NO_TOOL_CALL","fullyIdle":false}`, Event{Kind: "ignore"}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"USER_CANCELED","fullyIdle":true}`, Event{Kind: "interrupt", Session: "as", Turn: "", Text: ""}},
		{"agy", `{"hookEventName":"Stop","conversationId":"as","terminationReason":"MAX_INVOCATIONS","fullyIdle":true}`, Event{Kind: "interrupt", Session: "as", Turn: "", Text: ""}},
	} {
		t.Run(tc.provider+"/"+tc.payload, func(t *testing.T) {
			got, err := Decode(tc.provider, strings.NewReader(tc.payload))
			if err != nil || got != tc.want {
				t.Fatalf("Decode = %#v, %v; want %#v", got, err, tc.want)
			}
		})
	}
}

func TestDecodeRejectsInvalidPayloads(t *testing.T) {
	for _, value := range []string{`{`, `[]`, `{}`, `{"hook_event_name":"Stop"}`, `{"hook_event_name":"Stop","session_id":"cs"} {}`} {
		if _, err := Decode("codex", strings.NewReader(value)); err == nil {
			t.Errorf("accepted invalid payload %q", value)
		}
	}
}

func TestWakeQueuesCodexPromptWithoutResume(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$AGENTA_TEST_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	record := filepath.Join(dir, "args")
	t.Setenv("AGENTA_TEST_ARGS", record)
	if err := Wake(context.Background(), "codex", "thread-id", "Agenta delivery a3."); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(record)
	if err != nil || string(data) != "queue\n--thread\nthread-id\n--message\nAgenta delivery a3.\n" {
		t.Fatalf("wake arguments = %q, %v", data, err)
	}
	if err := Wake(context.Background(), "agy", "conversation-id", "Agenta delivery a4."); err == nil {
		t.Fatal("agy wake succeeded with no native queue")
	}
}

func TestAGYTranscriptUsesOnlyCurrentPublicTurn(t *testing.T) {
	const start = `{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"created_at":"2026-12-26T09:11:00Z","content":"<USER_REQUEST>Agenta delivery abc.</USER_REQUEST>"}` + "\n"
	const visible = `{"type":"PLANNER_RESPONSE","source":"MODEL","content":"public text","thinking":"private thought"}` + "\n"
	const private = `{"type":"PLANNER_THOUGHT","source":"MODEL","content":"internal text"}` + "\n"
	const tool = `{"type":"PLANNER_RESPONSE","source":"TOOL","content":"tool credentials"}` + "\n"
	const toolRequest = `{"type":"PLANNER_RESPONSE","source":"MODEL","content":"running tests","tool_calls":[{"name":"run_command"}]}` + "\n"
	const next = `{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"created_at":"2026-12-26T09:12:00Z","content":"Agenta delivery def."}` + "\n"
	for _, tc := range []struct {
		name, transcript, prompt, wantText string
		hasTurn                            bool
	}{
		{"visible", start + visible + private + tool, "Agenta delivery abc.", "public text", true},
		{"newer", start + visible + next, "Agenta delivery abc.", "", false},
		{"next-without-answer", start + visible + next, "Agenta delivery def.", "", true},
		{"tools-without-final-answer", start + visible + toolRequest + tool, "Agenta delivery abc.", "", true},
		{"incomplete-newer-row", start + visible + `{"type":"USER_INPUT","source":"USER_EXPLICIT"`, "Agenta delivery abc.", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turn, text := readAGYTurn(strings.NewReader(tc.transcript), int64(len(tc.transcript)), "session1", tc.prompt)
			if (turn != "") != tc.hasTurn || text != tc.wantText {
				t.Fatalf("readAGYTurn = %q, %q", turn, text)
			}
		})
	}
}

func TestAGYHookDoesNotReadUnrelatedTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	unrelated := filepath.Join(home, "transcript.jsonl")
	data := `{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"created_at":"2026-12-26T09:11:00Z","content":"Agenta delivery abc."}` + "\n" +
		`{"type":"PLANNER_RESPONSE","source":"MODEL","content":"public reply"}` + "\n"
	if err := os.WriteFile(unrelated, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "session1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, transcript := range []string{path, unrelated} {
		payload := `{"hookEventName":"Stop","conversationId":"session1","terminationReason":"NO_TOOL_CALL","fullyIdle":true,"lastUserInput":"Agenta delivery abc.","transcriptPath":`
		encoded, err := json.Marshal(transcript)
		if err != nil {
			t.Fatal(err)
		}
		event, err := Decode("agy", strings.NewReader(payload+string(encoded)+"}"))
		if err != nil {
			t.Fatal(err)
		}
		if transcript == path && (event.Text != "public reply" || event.Turn == "") {
			t.Errorf("managed transcript projected as %#v", event)
		}
		if transcript != path && (event.Text != "" || event.Turn != "") {
			t.Errorf("unrelated transcript was read: %#v", event)
		}
	}
}
