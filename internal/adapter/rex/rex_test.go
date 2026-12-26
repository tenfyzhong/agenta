package rex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestStartUsesAnchorAndGroupsTabs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		index  int
		method string
	}{
		{"caller pane", 0, "session.new_split"},
		{"second worker", 1, "session.new_split"},
		{"third worker", 2, "session.new_split"},
		{"overflow tab", 3, "session.new_window"},
		{"second on overflow tab", 4, "session.new_split"},
		{"third on overflow tab", 5, "session.new_split"},
		{"third tab", 6, "session.new_window"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch := validLaunch(t)
			launch.Anchor = "block:previous"
			launch.Index = tc.index
			calls := 0
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				calls++
				switch method {
				case "target.resolve":
					assertRequest(t, req, map[string]any{"kinds": []any{"block"}, "queries": []any{"block:previous"}})
					return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"block_id":"block:previous","session_id":"session:owned","window_id":"window:owned"}}]}`), out)
				case tc.method:
					want := map[string]any{"session_id": "session:owned", "focus": false}
					if method == "session.new_split" {
						want["anchor_id"] = launch.Anchor
					}
					assertRequest(t, req, want)
					assertWorkerOptions(t, req, launch)
					return json.Unmarshal([]byte(`{"block_ids":["block:worker"]}`), out)
				default:
					t.Fatalf("unexpected method %s", method)
					return nil
				}
			}}
			if got, err := a.start(context.Background(), launch); got != "block:worker" || err != nil || calls != 2 {
				t.Fatalf("Start returned %q, %v with %d calls", got, err, calls)
			}
		})
	}
}

func TestStartCreatesDedicatedSessionDespiteInheritedAnchor(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:another-project")
	launch := validLaunch(t)
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		if method != "session.create" {
			t.Fatalf("expected dedicated session creation, got %s", method)
		}
		assertRequest(t, req, map[string]any{"label": "Agenta · " + launch.Team})
		root := requestMap(t, req)
		windows := root["initial_windows"].([]any)
		if len(windows) != 1 {
			t.Fatalf("initial windows = %#v", windows)
		}
		assertWorkerOptions(t, windows[0], launch)
		return json.Unmarshal([]byte(`{"session_id":"session:owned","initial_windows":[{"block_ids":["block:worker"]}]}`), out)
	}}
	if got, err := a.start(context.Background(), launch); got != "block:worker" || err != nil {
		t.Fatalf("Start returned %q, %v", got, err)
	}
}

func TestStartWithExplicitSessionIgnoresInheritedAnchor(t *testing.T) {
	t.Setenv("REX_BLOCK", "block:another-project")
	launch := validLaunch(t)
	launch.Session = "session:chosen"
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		switch method {
		case "target.resolve":
			assertRequest(t, req, map[string]any{"kinds": []any{"session"}, "queries": []any{"session:chosen"}})
			return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:chosen"}}]}`), out)
		case "session.new_window":
			assertRequest(t, req, map[string]any{"session_id": "session:chosen", "focus": false})
			return json.Unmarshal([]byte(`{"block_ids":["block:worker"]}`), out)
		default:
			t.Fatalf("unexpected method %s", method)
			return nil
		}
	}}
	if got, err := a.start(context.Background(), launch); got != "block:worker" || err != nil {
		t.Fatalf("Start returned %q, %v", got, err)
	}
}

func TestStartRejectsInvalidLaunchBeforeCallingRex(t *testing.T) {
	t.Setenv("REX_BLOCK", "")
	for _, tc := range []struct {
		name   string
		change func(*Launch)
	}{
		{"relative executable", func(l *Launch) { l.Argv[0] = "printf" }},
		{"missing directory", func(l *Launch) { l.Dir += "/missing" }},
		{"focus alias", func(l *Launch) { l.Anchor = "current" }},
		{"blank explicit session", func(l *Launch) { l.Session = " " }},
		{"no anchor for additional worker", func(l *Launch) { l.Index = 1 }},
		{"negative index", func(l *Launch) { l.Index = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch := validLaunch(t)
			tc.change(&launch)
			a := adapter{call: func(_ context.Context, method string, _, _ any) error {
				t.Fatalf("unexpected call to Rex method %s", method)
				return nil
			}}
			if got, err := a.start(context.Background(), launch); got != "" || err == nil {
				t.Fatalf("Start returned %q, %v", got, err)
			}
		})
	}
}

func TestAliveDistinguishesLiveExitedMissingAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name, lookup, process string
		alive                 bool
		err                   error
	}{
		{"live", "resolved", `{"last_exit":null}`, true, nil},
		{"exited", "resolved", `{"last_exit":{"exit_code":0}}`, false, nil},
		{"missing", "not_found", "", false, nil},
		{"unavailable", "", "", false, errors.New("Rex is unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				switch method {
				case "target.resolve":
					assertRequest(t, req, map[string]any{"kinds": []any{"block"}, "queries": []any{"block:worker"}})
					if tc.err != nil {
						return tc.err
					}
					reply := fmt.Sprintf(`{"results":[{"status":%q,"target":{"block_id":"block:worker","session_id":"session:owned"}}]}`, tc.lookup)
					return json.Unmarshal([]byte(reply), out)
				case "com.superlogical.terminal.process":
					if tc.process == "" {
						t.Fatalf("process called for missing block")
					}
					assertRequest(t, req, map[string]any{"session_id": "session:owned", "block_id": "block:worker"})
					return json.Unmarshal([]byte(tc.process), out)
				default:
					t.Fatalf("unexpected method %s", method)
					return nil
				}
			}}
			if alive, err := a.alive(context.Background(), "block:worker"); alive != tc.alive || !errors.Is(err, tc.err) {
				t.Fatalf("Alive = %v, %v, want %v, %v", alive, err, tc.alive, tc.err)
			}
		})
	}
}

func TestNotifyDoesNotSendTerminalInput(t *testing.T) {
	if err := Notify(context.Background(), "block:worker", "new message"); !errors.Is(err, ErrNotificationUnsupported) {
		t.Fatalf("Notify returned %v", err)
	}
}

func TestCLIEnvironmentRemovesRexRoutingOverrides(t *testing.T) {
	env := localEnvironment([]string{"PATH=/bin", "REX_SERVER=remote", "REX_BLOCK=block:elsewhere", "REX_CLIENT=remote", "OTHER=1"})
	if want := []string{"PATH=/bin", "OTHER=1"}; !reflect.DeepEqual(env, want) {
		t.Fatalf("environment = %#v, want %#v", env, want)
	}
}

func validLaunch(t *testing.T) Launch {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Launch{Team: "example", Member: "worker", Dir: t.TempDir(), Argv: []string{executable, "literal 'argument' \n $(not evaluated)"}}
}

func requestMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func assertRequest(t *testing.T, raw any, want map[string]any) {
	t.Helper()
	got := requestMap(t, raw)
	for key, value := range want {
		if !reflect.DeepEqual(got[key], value) {
			t.Fatalf("request field %s = %#v, want %#v", key, got[key], value)
		}
	}
}

func assertWorkerOptions(t *testing.T, raw any, l Launch) {
	t.Helper()
	root := requestMap(t, raw)
	layout := root["layout"].(map[string]any)
	block := layout["block"].(map[string]any)
	options := block["options"].(map[string]any)
	argv := make([]any, len(l.Argv))
	for i, arg := range l.Argv {
		argv[i] = arg
	}
	assertRequest(t, block, map[string]any{"flavor": "com.superlogical.terminal.shell"})
	if !strings.Contains(block["label"].(string), l.Member) {
		t.Fatalf("block label = %q, want %q", block["label"], l.Member)
	}
	if shell, ok := options["shell"]; ok && shell != "" {
		t.Fatalf("worker overrides the user's default shell with %q", shell)
	}
	assertRequest(t, options, map[string]any{
		"command": argv, "cwd": l.Dir, "login": true, "interactive": true,
		"exit": map[string]any{"on_completion": false},
	})
}
