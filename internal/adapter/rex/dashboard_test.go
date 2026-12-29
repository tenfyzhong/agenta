package rex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"
)

func TestOpenDashboardKeepsFocusAndReusesTeamTab(t *testing.T) {
	launch := validLaunch(t)
	home := t.TempDir()
	opens, moves := 0, 0
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		switch method {
		case "session.list_blocks":
			assertRequest(t, req, map[string]any{"session_id": "session:team"})
			body := `{"blocks":[{"block_id":"block:other","label":"Agenta Dashboard: gother","placement":"placed","window_id":"window:other"}]}`
			if opens > 0 {
				body = `{"blocks":[{"block_id":"block:dashboard","label":"Agenta Dashboard: gteam","placement":"placed","window_id":"window:dashboard"}]}`
			}
			return json.Unmarshal([]byte(body), out)
		case "session.new_window":
			opens++
			assertRequest(t, req, map[string]any{"session_id": "session:team", "focus": false, "window_label": "Agenta Dashboard"})
			body := requestMap(t, req)
			block := body["layout"].(map[string]any)["block"].(map[string]any)
			assertRequest(t, block, map[string]any{"label": "Agenta Dashboard: gteam", "flavor": "com.superlogical.terminal.shell"})
			assertRequest(t, block["options"], map[string]any{
				"cwd": launch.Dir, "shell": "none", "login": false, "command": []any{"/usr/bin/env", "AGENTA_HOME=" + home, launch.Argv[0], "dashboard", "--team", "gteam"},
				"exit": map[string]any{"on_completion": true},
			})
			return json.Unmarshal([]byte(`{"window_id":"window:dashboard","block_ids":["block:dashboard"]}`), out)
		case "session.view":
			assertRequest(t, req, map[string]any{"session_id": "session:team"})
			// The second open finds a reused tab that is no longer first.
			body := `{"windows":[{"window_id":"window:z"},{"window_id":"window:a"},{"window_id":"window:dashboard"}]}`
			if moves == 2 {
				body = `{"windows":[{"window_id":"window:dashboard"},{"window_id":"window:z"},{"window_id":"window:a"}]}`
			}
			return json.Unmarshal([]byte(body), out)
		case "session.move_window":
			assertRequest(t, req, map[string]any{
				"session_id": "session:team", "window_id": "window:dashboard", "before_window_id": "window:z",
			})
			moves++
			return nil
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	}}
	for i, wantMoves := range []int{1, 2, 2} {
		if err := a.openDashboard(t.Context(), "session:team", "gteam", launch.Dir, launch.Argv[0], home); err != nil {
			t.Fatal(err)
		}
		if moves != wantMoves {
			t.Fatalf("after open %d moved dashboard to first tab %d times, want %d", i+1, moves, wantMoves)
		}
	}
	if opens != 1 {
		t.Fatalf("created %d dashboard tabs, want 1", opens)
	}
}

func TestCleanupSessionOnlyRemovesTeamDashboardAndEmptySession(t *testing.T) {
	const board = `{"block_id":"block:board","label":"Agenta Dashboard: gteam","placement":"placed","window_id":"window:board"}`
	const other = `{"block_id":"block:other","label":"Agenta Dashboard: gother","placement":"placed","window_id":"window:other"}`
	for _, tc := range []struct {
		name, blocks, windows string
		closeBoard, destroy   bool
	}{
		{"last tab", "[" + board + "]", "[]", true, true},
		{"shared session", "[" + board + "," + other + "]", "[{}]", true, false},
		{"standalone picker", `[{"block_id":"block:picker","label":"Agenta Dashboard: Team picker","placement":"placed","window_id":"window:picker"}]`, "[{}]", false, false},
		{"dashboard already gone", "[]", "null", false, true},
		{"empty Rex view omits windows", "[]", "", false, true},
		{"new tab after close", "[" + board + "]", "[{}]", true, false},
		{"new detached block after close", "[" + board + "]", "[]", true, false},
		{"detached terminal", `[{"block_id":"block:user","placement":"detached"}]`, "[]", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed, destroyed := false, false
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				assertRequest(t, req, map[string]any{"session_id": "session:team"})
				switch method {
				case "session.list_blocks":
					if closed {
						if tc.name == "new detached block after close" {
							return json.Unmarshal([]byte(`{"blocks":[{"block_id":"block:late","placement":"detached"}]}`), out)
						}
						return json.Unmarshal([]byte(`{"blocks":[]}`), out)
					}
					return json.Unmarshal([]byte(`{"blocks":`+tc.blocks+`}`), out)
				case "block.close":
					assertRequest(t, req, map[string]any{"block_id": "block:board"})
					closed = true
				case "session.view":
					if tc.closeBoard && !closed {
						t.Fatal("checked for empty session before closing the dashboard")
					}
					if tc.windows == "" {
						return json.Unmarshal([]byte(`{"session_id":"session:team","revision":5}`), out)
					}
					return json.Unmarshal([]byte(`{"session_id":"session:team","windows":`+tc.windows+`}`), out)
				case "session.destroy":
					destroyed = true
				default:
					t.Fatalf("unexpected Rex method %s", method)
				}
				return nil
			}}
			gone, err := a.cleanupSession(t.Context(), "session:team", "gteam", nil)
			if err != nil || closed != tc.closeBoard || destroyed != tc.destroy || gone != tc.destroy {
				t.Fatalf("dashboard closed=%v session destroyed=%v gone=%v err=%v", closed, destroyed, gone, err)
			}
		})
	}
}

func TestCleanupYieldsForLiveWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		a := adapter{call: func(_ context.Context, method string, req, out any) error {
			switch method {
			case "session.list_blocks":
				return json.Unmarshal([]byte(`{"blocks":[{"block_id":"block:worker","placement":"placed","window_id":"window:w"}]}`), out)
			case "target.resolve":
				return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:team","block_id":"block:worker"}}]}`), out)
			case "com.superlogical.terminal.process":
				return json.Unmarshal([]byte(`{"last_exit":null}`), out)
			default:
				t.Fatalf("unexpected operation on a live worker: %s", method)
				return nil
			}
		}}
		start := time.Now()
		gone, err := a.cleanupSession(ctx, "session:team", "gteam", []string{"block:worker"})
		if gone || err != ErrWorkerRunning || time.Since(start) >= time.Second {
			t.Fatalf("expected prompt deferral, got gone=%v after %v: %v", gone, time.Since(start), err)
		}
	})
}

func TestCleanupSessionWaitsForExitingWorker(t *testing.T) {
	lists, probes := 0, 0
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		switch method {
		case "session.list_blocks":
			lists++
			if lists == 1 {
				return json.Unmarshal([]byte(`{"blocks":[{"block_id":"block:worker","placement":"placed","window_id":"window:w"}]}`), out)
			}
			return json.Unmarshal([]byte(`{"blocks":[]}`), out)
		case "target.resolve":
			probes++
			if probes == 1 {
				return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:team","block_id":"block:worker"}}]}`), out)
			}
			return json.Unmarshal([]byte(`{"results":[{"status":"not_found"}]}`), out)
		case "com.superlogical.terminal.process":
			return json.Unmarshal([]byte(`{"last_exit":null}`), out)
		case "session.view":
			return json.Unmarshal([]byte(`{"session_id":"session:team","revision":3}`), out)
		case "session.destroy":
			if lists < 2 || probes < 2 {
				t.Fatal("destroyed session with the worker still running")
			}
		default:
			t.Fatalf("unexpected Rex method %s", method)
		}
		return nil
	}}
	if gone, err := a.cleanupSession(t.Context(), "session:team", "gteam", []string{"block:worker"}); err != nil || !gone {
		t.Fatalf("session left behind after worker exited: %v", err)
	}
}

func TestFocusRexWorkerResolvesCurrentWindowThenSelectsOnClient(t *testing.T) {
	var methods []string
	a := adapter{
		call: func(_ context.Context, method string, req, out any) error {
			methods = append(methods, method)
			switch method {
			case "target.resolve":
				assertRequest(t, req, map[string]any{"queries": []any{"block:worker"}})
				return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:team","window_id":"window:moved","block_id":"block:worker"}}]}`), out)
			case "session.focus_block":
				assertRequest(t, req, map[string]any{"session_id": "session:team", "block_id": "block:worker"})
				return nil
			default:
				t.Fatalf("unexpected method %q", method)
				return nil
			}
		},
	}
	if err := a.focus(t.Context(), "session:team", "block:worker", func(_ context.Context, session, window string) error {
		methods = append(methods, "session.select")
		if session != "session:team" || window != "window:moved" {
			t.Fatalf("selection = %s %s", session, window)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"target.resolve", "session.focus_block", "session.select"}; !reflect.DeepEqual(methods, want) {
		t.Fatalf("calls %v, want %v", methods, want)
	}
}

func TestFocusRexWorkerRejectsMovedOutOrDetachedPane(t *testing.T) {
	for _, target := range []string{
		`{"session_id":"session:other","window_id":"window:other","block_id":"block:worker"}`,
		`{"session_id":"session:team","block_id":"block:worker"}`,
	} {
		a := adapter{call: func(_ context.Context, method string, req, out any) error {
			if method != "target.resolve" {
				t.Fatalf("unexpected method %q", method)
			}
			return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":`+target+`}]}`), out)
		}}
		if err := a.focus(t.Context(), "session:team", "block:worker", nil); err == nil {
			t.Fatalf("focused invalid target %s", target)
		}
	}
}

func TestDashboardSelectsTheOriginatingRexClient(t *testing.T) {
	t.Setenv("REX_CLIENT", "client:origin")
	// This test exercises the API through the adapter and must never use a
	// real Rex executable even if the selection transport regresses.
	t.Setenv("AGENTA_REX_BIN", t.TempDir()+"/not-a-rex-binary")
	calls := 0
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		calls++
		if method != "client.perform" {
			t.Fatalf("unexpected method %q", method)
		}
		assertRequest(t, req, map[string]any{
			"client_id": "client:origin", "action": "session.select",
			"args": map[string]any{"session_id": "session:team", "window_id": "window:moved"},
		})
		return json.Unmarshal([]byte(`{"performed_by":"client:origin"}`), out)
	}}
	if err := a.selectWindow(t.Context(), "session:team", "window:moved"); err != nil || calls != 1 {
		t.Fatalf("select returned %v after %d calls", err, calls)
	}
}

func TestDashboardSkipsClientSelectWhenAlreadyInTargetWindow(t *testing.T) {
	t.Setenv("REX_CLIENT", "")
	t.Setenv("REX_BLOCK", "block:dashboard")
	calls := 0
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		calls++
		if method != "target.resolve" {
			t.Fatalf("unexpected method %q for same-window focus", method)
		}
		assertRequest(t, req, map[string]any{"kinds": []any{"block"}, "queries": []any{"block:dashboard"}})
		return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:team","window_id":"window:shared","block_id":"block:dashboard"}}]}`), out)
	}}
	if err := a.selectWindow(t.Context(), "session:team", "window:shared"); err != nil || calls != 1 {
		t.Fatalf("select returned %v after %d calls, want nil after 1 call", err, calls)
	}
}

func TestDashboardIgnoresInvalidBlockOwnerAndFallsBackToAppClient(t *testing.T) {
	t.Setenv("REX_CLIENT", "")
	t.Setenv("REX_BLOCK", "block:dashboard")
	var methods []string
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		methods = append(methods, method)
		switch method {
		case "target.resolve":
			return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:team","window_id":"window:board","block_id":"block:dashboard"}}]}`), out)
		case "session.list_blocks":
			return json.Unmarshal([]byte(`{"blocks":[{"block_id":"block:dashboard","owner":"invalid-owner","placement":"placed","window_id":"window:board"}]}`), out)
		case "client.list":
			return json.Unmarshal([]byte(`{"clients":[{"client_id":"client:app","connection_state":"connected"}]}`), out)
		case "client.perform":
			assertRequest(t, req, map[string]any{
				"client_id": "client:app", "action": "session.select",
				"args": map[string]any{"session_id": "session:team", "window_id": "window:worker"},
			})
			return json.Unmarshal([]byte(`{"performed_by":"client:app"}`), out)
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	}}
	if err := a.selectWindow(t.Context(), "session:team", "window:worker"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"target.resolve", "session.list_blocks", "client.list", "client.perform"}; !reflect.DeepEqual(methods, want) {
		t.Fatalf("methods = %v, want %v", methods, want)
	}
}

func TestFocusSurfacesRefusedRemoteControlGuidance(t *testing.T) {
	t.Setenv("REX_CLIENT", "")
	t.Setenv("REX_BLOCK", "block:dashboard")
	bin := filepath.Join(t.TempDir(), "fake-rex")
	script := `#!/bin/sh
method="$4"
input=$(cat)
case "$method" in
  target.resolve)
    case "$input" in
      *block:worker*)
        printf '%s' '{"results":[{"status":"resolved","target":{"session_id":"session:team","window_id":"window:worker","block_id":"block:worker"}}]}'
        ;;
      *block:dashboard*)
        printf '%s' '{"results":[{"status":"resolved","target":{"session_id":"session:team","window_id":"window:board","block_id":"block:dashboard"}}]}'
        ;;
    esac
    ;;
  session.focus_block)
    printf '%s' '{"revision":1}'
    ;;
  session.list_blocks)
    printf '%s' '{"blocks":[{"block_id":"block:dashboard","owner":"client:app","placement":"placed","window_id":"window:board"}]}'
    ;;
  client.perform)
    printf '%s\n' 'Error: stream response "control-1" failed: Rex.app is not accepting actions. Turn on Remote Control in its Settings under General. (status=403 code=refused)' >&2
    exit 1
    ;;
  *)
    printf 'unexpected method: %s\n' "$method" >&2
    exit 2
    ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTA_REX_BIN", bin)
	err := Focus(t.Context(), "session:team", "block:worker")
	want := "Rex.app is not accepting actions. Turn on Remote Control in its Settings under General."
	if err == nil || err.Error() != want {
		t.Fatalf("Focus error = %v, want %q", err, want)
	}
}

func TestTerminalStatusReportsOnlyPlacedSelectedBlocks(t *testing.T) {
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		switch method {
		case "session.list_blocks":
			return json.Unmarshal([]byte(`{"blocks":[
				{"block_id":"block:worker","placement":"placed","window_id":"window:worker"},
				{"block_id":"block:detached","placement":"detached"},
				{"block_id":"block:other","placement":"placed","window_id":"window:other"},
				{"block_id":"block:unreported","placement":"placed","window_id":"window:other"}
			]}`), out)
		case "com.superlogical.terminal.program_status":
			assertRequest(t, req, map[string]any{"session_id": "session:team", "args": map[string]any{}})
			switch requestMap(t, req)["block_id"] {
			case "block:worker":
				return json.Unmarshal([]byte(`{"records":[{"state":"working","msg":"internal prompt"},{"state":"blocked","id":"auth","kind":"auth"}]}`), out)
			case "block:unreported":
				return json.Unmarshal([]byte(`{"records":[]}`), out)
			default:
				t.Fatalf("unexpected block %v", req)
				return nil
			}
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	}}
	status, err := a.terminals(t.Context(), "session:team", []string{"block:worker", "block:detached", "block:unreported", "block:worker"})
	if want := map[string]string{"block:worker": "blocked"}; err != nil || !reflect.DeepEqual(status, want) {
		t.Fatalf("terminals = %v, %v; want %v", status, err, want)
	}
}
