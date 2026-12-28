package rex

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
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
