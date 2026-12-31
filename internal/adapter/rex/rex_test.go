package rex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRexLabelCountsCharacters(t *testing.T) {
	s := "Agenta " + strings.Repeat("é", 120)
	if got := rexLabel(s); got != s {
		t.Fatalf("truncated title %q", got)
	}
	if got := rexLabel(strings.Repeat("a", 129)); got != strings.Repeat("a", 128) {
		t.Fatal("title exceeds Rex limit")
	}
}
func TestStartUsesAnchorAndGroupsTabs(t *testing.T) {
	const (
		left      = `{"block_id":"block:left"}`
		right     = `{"block_id":"block:right"}`
		leftPair  = `{"split":{"split_id":"split:left","direction":"vertical","before":` + left + `,"after":{"block_id":"block:lower-left"}}}`
		rightPair = `{"split":{"direction":"vertical","before":` + right + `,"after":{"block_id":"block:lower-right"}}}`
	)
	columns := func(l, r string) string {
		return `{"split":{"direction":"horizontal","before":` + l + `,"after":` + r + `}}`
	}
	for _, tc := range []struct {
		name                                string
		index                               int
		previous, layout, anchor, direction string
	}{
		{"caller pane", 0, "block:left", left, "block:left", "horizontal"},
		{"second worker", 1, "block:left", left, "block:left", "horizontal"},
		{"third below left", 2, "block:right", columns(left, right), "block:left", "vertical"},
		{"fourth below right", 3, "block:lower-left", columns(leftPair, right), "block:right", "vertical"},
		{"fifth opens tab", 4, "block:lower-right", columns(leftPair, rightPair), "", ""},
		{"second on overflow tab", 5, "block:left", left, "block:left", "horizontal"},
		{"caller counts toward capacity", 3, "block:lower-right", columns(leftPair, rightPair), "", ""},
		{"refill left after exit", 3, "block:lower-right", columns(left, rightPair), "block:left", "vertical"},
		{"restore missing column", 2, "block:lower-left", leftPair, "split:left", "horizontal"},
		{"other tab still full", 4, "block:left", left, "block:left", "horizontal"},
		{"anchor moved", 2, "block:moved", columns(left, right), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch := validLaunch(t)
			launch.Anchor = tc.previous
			launch.Index = tc.index
			wantMethod := "session.new_split"
			if tc.anchor == "" {
				wantMethod = "session.new_window"
			}
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				switch method {
				case "target.resolve":
					assertRequest(t, req, map[string]any{"kinds": []any{"block"}, "queries": []any{tc.previous}})
					return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"block_id":"`+tc.previous+`","session_id":"session:owned","window_id":"window:owned"}}]}`), out)
				case "session.view":
					assertRequest(t, req, map[string]any{"session_id": "session:owned"})
					return json.Unmarshal([]byte(`{"windows":[
						{"window_id":"window:other","layers":[{"layout":{"block_id":"block:other"}}]},
						{"window_id":"window:owned","layers":[{"layout":`+tc.layout+`}]}
					]}`), out)
				case wantMethod:
					want := map[string]any{"session_id": "session:owned", "focus": false}
					if method == "session.new_split" {
						want["anchor_id"] = tc.anchor
						want["direction"] = tc.direction
						want["side"] = "after"
					} else {
						want["window_label"] = launch.Member
					}
					assertRequest(t, req, want)
					assertWorkerOptions(t, req, launch)
					return json.Unmarshal([]byte(`{"block_ids":["block:worker"]}`), out)
				default:
					t.Fatalf("unexpected method %s", method)
					return nil
				}
			}}
			if block, session, err := a.start(t.Context(), launch); block != "block:worker" || session != "session:owned" || err != nil {
				t.Fatalf("Start returned %q, %q, %v", block, session, err)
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
		assertRequest(t, req, map[string]any{"label": "Agenta " + launch.Team})
		root := requestMap(t, req)
		windows := root["initial_windows"].([]any)
		if len(windows) != 1 {
			t.Fatalf("initial windows = %#v", windows)
		}
		assertRequest(t, windows[0], map[string]any{"window_label": launch.Member})
		assertWorkerOptions(t, windows[0], launch)
		return json.Unmarshal([]byte(`{"session_id":"session:owned","initial_windows":[{"block_ids":["block:worker"]}]}`), out)
	}}
	if block, session, err := a.start(context.Background(), launch); block != "block:worker" || session != "session:owned" || err != nil {
		t.Fatalf("Start returned %q, %q, %v", block, session, err)
	}
}

func TestStartCreatesSessionForMissingCallerBlock(t *testing.T) {
	launch := validLaunch(t)
	launch.Anchor = "block:closed"
	var methods []string
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		methods = append(methods, method)
		switch method {
		case "target.resolve":
			assertRequest(t, req, map[string]any{"kinds": []any{"block"}, "queries": []any{launch.Anchor}})
			return json.Unmarshal([]byte(`{"results":[{"status":"not_found"}]}`), out)
		case "session.create":
			assertWorkerOptions(t, requestMap(t, req)["initial_windows"].([]any)[0], launch)
			return json.Unmarshal([]byte(`{"session_id":"session:new","initial_windows":[{"block_ids":["block:worker"]}]}`), out)
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	}}
	block, session, err := a.start(t.Context(), launch)
	if err != nil || block != "block:worker" || session != "session:new" || !reflect.DeepEqual(methods, []string{"target.resolve", "session.create"}) {
		t.Fatalf("Start returned %q, %q, %v after %v", block, session, err, methods)
	}
}

func TestStartRequiresConfirmedMissingCallerBlock(t *testing.T) {
	for _, tc := range []struct {
		name, response string
		index          int
	}{
		{"unavailable", "", 0},
		{"ambiguous", `{"results":[{"status":"ambiguous"}]}`, 0},
		{"incomplete", `{"results":[{"status":"resolved","target":{}}]}`, 0},
		{"different block", `{"results":[{"status":"resolved","target":{"session_id":"session:other","block_id":"block:other"}}]}`, 0},
		{"additional worker without session", `{"results":[{"status":"not_found"}]}`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch := validLaunch(t)
			launch.Anchor, launch.Index = "block:caller", tc.index
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				if method != "target.resolve" {
					t.Fatalf("unexpected method %q", method)
				}
				if tc.response == "" {
					return errors.New("server unavailable")
				}
				return json.Unmarshal([]byte(tc.response), out)
			}}
			if block, session, err := a.start(t.Context(), launch); err == nil || block != "" || session != "" {
				t.Fatalf("Start returned %q, %q, %v", block, session, err)
			}
		})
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
			assertRequest(t, req, map[string]any{"session_id": "session:chosen", "focus": false, "window_label": launch.Member})
			return json.Unmarshal([]byte(`{"block_ids":["block:worker"]}`), out)
		default:
			t.Fatalf("unexpected method %s", method)
			return nil
		}
	}}
	if block, session, err := a.start(context.Background(), launch); block != "block:worker" || session != launch.Session || err != nil {
		t.Fatalf("Start returned %q, %q, %v", block, session, err)
	}
}

func TestStartReopensTabInSavedSessionAfterAnchorCloses(t *testing.T) {
	launch := validLaunch(t)
	launch.Session = "session:owned"
	launch.Anchor = "block:closed"
	launch.Index = 2
	calls := 0
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		calls++
		switch method {
		case "target.resolve":
			queries := requestMap(t, req)["queries"]
			if reflect.DeepEqual(queries, []any{launch.Anchor}) {
				return json.Unmarshal([]byte(`{"results":[{"status":"not_found"}]}`), out)
			}
			assertRequest(t, req, map[string]any{"kinds": []any{"session"}, "queries": []any{launch.Session}})
			return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:owned"}}]}`), out)
		case "session.new_window":
			assertRequest(t, req, map[string]any{"session_id": launch.Session, "focus": false, "window_label": launch.Member})
			assertWorkerOptions(t, req, launch)
			return json.Unmarshal([]byte(`{"block_ids":["block:worker"]}`), out)
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	}}
	if block, session, err := a.start(t.Context(), launch); block != "block:worker" || session != launch.Session || err != nil || calls != 3 {
		t.Fatalf("Start returned %q, %q, %v with %d calls", block, session, err, calls)
	}
}

func TestStartRecreatesConfirmedMissingSavedSession(t *testing.T) {
	launch := validLaunch(t)
	launch.Session = "session:closed"
	launch.Anchor = "block:closed"
	launch.Index = 2
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		switch method {
		case "target.resolve":
			return json.Unmarshal([]byte(`{"results":[{"status":"not_found"}]}`), out)
		case "session.create":
			assertRequest(t, req, map[string]any{"label": "Agenta " + launch.Team})
			return json.Unmarshal([]byte(`{"session_id":"session:replacement","initial_windows":[{"block_ids":["block:worker"]}]}`), out)
		default:
			t.Fatalf("unexpected method %q", method)
			return nil
		}
	}}
	if block, session, err := a.start(t.Context(), launch); block != "block:worker" || session != "session:replacement" || err != nil {
		t.Fatalf("Start returned %q, %q, %v", block, session, err)
	}
}

func TestStartRecoversWhenSessionClosesDuringLaunch(t *testing.T) {
	for _, step := range []string{"target.resolve", "session.view", "session.new_split", "session.new_window"} {
		t.Run(step, func(t *testing.T) {
			launch := validLaunch(t)
			launch.Anchor, launch.Session = "block:worker", "session:team"
			missing := false
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				if method == "session.create" && missing {
					assertWorkerOptions(t, requestMap(t, req)["initial_windows"].([]any)[0], launch)
					return json.Unmarshal([]byte(`{"session_id":"session:new","initial_windows":[{"block_ids":["block:new"]}]}`), out)
				}
				if method == "target.resolve" {
					if reflect.DeepEqual(requestMap(t, req)["queries"], []any{launch.Anchor}) {
						return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"block_id":"block:worker","session_id":"session:team","window_id":"window:w"}}]}`), out)
					}
					if method == step {
						missing = true
						return json.Unmarshal([]byte(`{"results":[{"status":"not_found"}]}`), out)
					}
					return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:team"}}]}`), out)
				}
				if method == step {
					missing = true
					return &rexAPIError{method: method, code: "session_not_found"}
				}
				if method == "session.view" {
					if step == "session.new_window" {
						return json.Unmarshal([]byte(`{"windows":[]}`), out)
					}
					return json.Unmarshal([]byte(`{"windows":[{"window_id":"window:w","layers":[{"layout":{"block_id":"block:worker"}}]}]}`), out)
				}
				t.Fatalf("unexpected %s", method)
				return nil
			}}
			if block, session, err := a.start(t.Context(), launch); err != nil || block != "block:new" || session != "session:new" {
				t.Fatalf("Start returned %q, %q, %v", block, session, err)
			}
		})
	}
}

func TestStartRechecksSplitOnlyAfterDefiniteRejection(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		closed     bool
		views      int
	}{
		{"pane closed", "not_found", true, 2},
		{"unknown terminal flavor", "not_found", false, 2},
		{"uncertain delivery", "timeout", false, 1},
		{"permission denied", "refused", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launch := validLaunch(t)
			launch.Anchor = "block:caller"
			rejected := &rexAPIError{method: "session.new_split", code: tc.code}
			views, splits := 0, 0
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				switch method {
				case "target.resolve":
					return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"block_id":"block:caller","session_id":"session:team","window_id":"window:w"}}]}`), out)
				case "session.view":
					views++
					if tc.closed && views == 2 {
						return json.Unmarshal([]byte(`{"windows":[]}`), out)
					}
					return json.Unmarshal([]byte(`{"windows":[{"window_id":"window:w","layers":[{"layout":{"block_id":"block:caller"}}]}]}`), out)
				case "session.new_split":
					splits++
					if splits > 1 {
						t.Fatal("repeated the same launch")
					}
					return rejected
				case "session.new_window":
					assertRequest(t, req, map[string]any{"session_id": "session:team", "focus": false})
					assertWorkerOptions(t, req, launch)
					return json.Unmarshal([]byte(`{"block_ids":["block:new"]}`), out)
				default:
					t.Fatalf("unexpected method %q", method)
					return nil
				}
			}}
			block, session, err := a.start(t.Context(), launch)
			if views != tc.views || splits != 1 {
				t.Fatalf("views=%d splits=%d err=%v", views, splits, err)
			}
			if tc.closed {
				if err != nil || session != "session:team" || block != "block:new" {
					t.Fatalf("Start returned %q, %q, %v", block, session, err)
				}
			} else if !errors.Is(err, rejected) || block != "" || session != "" {
				t.Fatalf("lost placement error: %q, %q, %v", block, session, err)
			}
		})
	}
}

func TestStartSurvivesConsecutiveSplitClosures(t *testing.T) {
	l := validLaunch(t)
	l.Anchor = "block:right"
	layouts := []string{
		`{"split":{"direction":"horizontal","before":{"block_id":"block:left"},"after":{"block_id":"block:right"}}}`,
		`{"block_id":"block:right"}`,
		`{}`,
	}
	var attempts []string
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		switch method {
		case "target.resolve":
			return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"block_id":"block:right","session_id":"session:team","window_id":"window:w"}}]}`), out)
		case "session.view":
			return json.Unmarshal([]byte(`{"windows":[{"window_id":"window:w","layers":[{"layout":`+layouts[len(attempts)]+`}]}]}`), out)
		case "session.new_split":
			attempts = append(attempts, requestMap(t, req)["anchor_id"].(string))
			return &rexAPIError{method: method, code: "not_found"}
		case "session.new_window":
			return json.Unmarshal([]byte(`{"block_ids":["block:new"]}`), out)
		default:
			t.Fatalf("unexpected %s", method)
			return nil
		}
	}}
	block, session, err := a.start(t.Context(), l)
	if err != nil || block != "block:new" || session != "session:team" || !reflect.DeepEqual(attempts, []string{"block:left", "block:right"}) {
		t.Fatalf("attempts=%v block=%q session=%q err=%v", attempts, block, session, err)
	}
}

func TestStartNeverUsesAnchorFromAnotherSession(t *testing.T) {
	launch := validLaunch(t)
	launch.Session = "session:owned"
	launch.Anchor = "block:foreign"
	a := adapter{call: func(_ context.Context, method string, req, out any) error {
		if method != "target.resolve" {
			t.Fatalf("unexpected method %q with a foreign anchor", method)
		}
		assertRequest(t, req, map[string]any{"queries": []any{launch.Anchor}})
		return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"block_id":"block:foreign","session_id":"session:foreign","window_id":"window:foreign"}}]}`), out)
	}}
	if block, session, err := a.start(t.Context(), launch); block != "" || session != "" || err == nil {
		t.Fatalf("Start returned %q, %q, %v", block, session, err)
	}
}

func TestStartDoesNotRecreateWhenSessionLookupFails(t *testing.T) {
	launch := validLaunch(t)
	launch.Session = "session:owned"
	for _, tc := range []struct {
		name, response string
		err            error
	}{
		{"transport failure", "", errors.New("server unavailable")},
		{"incomplete match", `{"results":[{"status":"resolved","target":{}}]}`, nil},
		{"different session", `{"results":[{"status":"resolved","target":{"session_id":"session:foreign"}}]}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				if method != "target.resolve" {
					t.Fatalf("unexpected method %q after lookup failure", method)
				}
				assertRequest(t, req, map[string]any{"queries": []any{launch.Session}})
				if tc.err != nil {
					return tc.err
				}
				return json.Unmarshal([]byte(tc.response), out)
			}}
			if block, session, err := a.start(t.Context(), launch); block != "" || session != "" || err == nil {
				t.Fatalf("Start returned %q, %q, %v", block, session, err)
			}
		})
	}
}

func TestRenameUpdatesTheExactWorkerLabel(t *testing.T) {
	t.Run("placed block updates pane and tab labels", func(t *testing.T) {
		var methods []string
		a := adapter{call: func(_ context.Context, method string, req, out any) error {
			methods = append(methods, method)
			switch method {
			case "target.resolve":
				assertRequest(t, req, map[string]any{"kinds": []any{"block"}, "queries": []any{"block:owned"}})
				return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"block_id":"block:owned","session_id":"session:owned","window_id":"window:owned"}}]}`), out)
			case "session.set_block_label":
				assertRequest(t, req, map[string]any{"block_id": "block:owned", "session_id": "session:owned", "label": "Inspect Query Plans"})
				return nil
			case "session.set_window_label":
				assertRequest(t, req, map[string]any{"window_id": "window:owned", "session_id": "session:owned", "label": "Inspect Query Plans"})
				return nil
			default:
				t.Fatalf("unexpected method %q", method)
				return nil
			}
		}}
		if err := a.rename(t.Context(), "block:owned", " Inspect\nQuery Plans "); err != nil {
			t.Fatal(err)
		}
		if want := []string{"target.resolve", "session.set_block_label", "session.set_window_label"}; !reflect.DeepEqual(methods, want) {
			t.Fatalf("rename methods = %#v, want %#v", methods, want)
		}
	})
	t.Run("detached block updates only block label", func(t *testing.T) {
		var methods []string
		a := adapter{call: func(_ context.Context, method string, req, out any) error {
			methods = append(methods, method)
			switch method {
			case "target.resolve":
				return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"block_id":"block:owned","session_id":"session:owned"}}]}`), out)
			case "session.set_block_label":
				assertRequest(t, req, map[string]any{"block_id": "block:owned", "session_id": "session:owned", "label": "Inspect Query Plans"})
				return nil
			default:
				t.Fatalf("unexpected method %q", method)
				return nil
			}
		}}
		if err := a.rename(t.Context(), "block:owned", "Inspect Query Plans"); err != nil {
			t.Fatal(err)
		}
		if want := []string{"target.resolve", "session.set_block_label"}; !reflect.DeepEqual(methods, want) {
			t.Fatalf("rename methods = %#v, want %#v", methods, want)
		}
	})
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
		{"session label", func(l *Launch) { l.Session = "Agenta example" }},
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
			if block, session, err := a.start(context.Background(), launch); block != "" || session != "" || err == nil {
				t.Fatalf("Start returned %q, %q, %v", block, session, err)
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

func TestCallRexSurfacesCleanedStderrAndWrapsExitError(t *testing.T) {
	for _, tc := range []struct {
		name, method, stderr, want string
	}{
		{
			name:   "refused client perform",
			method: "client.perform",
			stderr: "Error: stream response \"control-1\" failed: Rex.app is not accepting actions. Turn on Remote Control in its Settings under General. (status=403 code=refused)\n",
			want:   "the Rex server client.perform failed: Rex.app is not accepting actions. Turn on Remote Control in its Settings under General.",
		},
		{
			name:   "cobra usage output",
			method: "session.focus_block",
			stderr: "Error: invalid session_id: bad id\n\nUsage:\n  rex api call METHOD [ARGS] [flags]\n",
			want:   "the Rex server session.focus_block failed: invalid session_id: bad id",
		},
		{
			name:   "server unavailable",
			method: "server.status",
			stderr: "Error: no Rex server is running at /tmp/rex.sock, and autostart is disabled\n",
			want:   "the Rex server server.status failed: no Rex server is running at /tmp/rex.sock, and autostart is disabled",
		},
		{
			name:   "empty stderr falls back to exit status",
			method: "client.perform",
			stderr: "",
			want:   "the Rex server client.perform failed: exit status 1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			stderrFile := filepath.Join(dir, "stderr.txt")
			if err := os.WriteFile(stderrFile, []byte(tc.stderr), 0o600); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "fake-rex")
			script := fmt.Sprintf("#!/bin/sh\ncat %q >&2\nexit 1\n", stderrFile)
			if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTA_REX_BIN", bin)
			err := callRex(t.Context(), tc.method, map[string]string{}, &struct{}{})
			if err == nil {
				t.Fatal("expected error")
			}
			if got := err.Error(); got != tc.want {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("expected *exec.ExitError in error chain, got %T: %v", err, err)
			}
		})
	}
}

func TestCloseWorkerConcurrentRemoval(t *testing.T) {
	for _, code := range []string{"not_found", "session_not_found", "refused", "timeout"} {
		t.Run(code, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(dir, "rex")
			marker := filepath.Join(dir, "closed")
			script := fmt.Sprintf(`#!/bin/sh
case "$4" in
    target.resolve)
        if [ -f %q ]; then
            echo '{"results":[{"status":"not_found"}]}'
        else
            echo '{"results":[{"status":"resolved","target":{"session_id":"session:s","block_id":"block:w"}}]}'
        fi
        ;;
    block.close)
        touch %q
        echo 'Error: close failed (status=404 code=%s)' >&2
        exit 1
        ;;
    *) exit 2 ;;
esac
`, marker, marker, code)
			if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTA_REX_BIN", bin)
			err := CloseWorker(t.Context(), "session:s", "block:w")
			if code == "refused" || code == "timeout" {
				if !hasRexCode(err, code) {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func validLaunch(t *testing.T) Launch {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Launch{Team: "Query performance review 🚀", Member: "Optimize Source Queries", Dir: t.TempDir(), Argv: []string{executable, "literal 'argument' \n $(not evaluated)"}}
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
	if options["login"] != false || options["interactive"] == true {
		t.Fatalf("Rex must disable its login wrapper for Agenta workers: options=%#v", options)
	}
	assertRequest(t, options, map[string]any{
		"command": argv, "cwd": l.Dir, "shell": "none", "login": false,
		"exit": map[string]any{"on_completion": true},
	})
}
func TestWorkerPaneRequiresExactTerminalChild(t *testing.T) {
	for _, tc := range []struct {
		name, process string
		wantSession   string
	}{
		{"worker", `{"child":{"pid":42},"last_exit":null}`, "session:team"},
		{"different_worker", `{"child":{"pid":43},"foreground":{"pid":42},"last_exit":null}`, ""},
		{"finished_worker", `{"child":{"pid":42},"last_exit":{"exit_code":0}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				switch method {
				case "target.resolve":
					assertRequest(t, req, map[string]any{"kinds": []any{"block"}, "queries": []any{"block:worker"}})
					return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:team","block_id":"block:worker"}}]}`), out)
				case "com.superlogical.terminal.process":
					assertRequest(t, req, map[string]any{"session_id": "session:team", "block_id": "block:worker"})
					return json.Unmarshal([]byte(tc.process), out)
				default:
					t.Fatalf("unexpected method %s", method)
					return nil
				}
			}}
			previous := "session:team"
			if tc.wantSession == "" {
				// A foreign or exited wrapper must be rejected before checking
				// whether the previous session has disappeared.
				previous = "session:previous"
			}
			got, err := a.workerPaneSession(t.Context(), "block:worker", 42, previous)
			if got != tc.wantSession || (err != nil) != (tc.wantSession == "") {
				t.Fatalf("worker pane session = %q, %v, want %q", got, err, tc.wantSession)
			}
		})
	}
}

func TestWorkerPaneRequiresConfirmedMissingPreviousSessionForReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, resolution string
		want             string
		unavailable      bool
	}{
		{"missing", `{"results":[{"status":"not_found"}]}`, "session:replacement", false},
		{"live", `{"results":[{"status":"resolved","target":{"session_id":"session:previous"}}]}`, "", false},
		{"unavailable", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var resolvedPrevious bool
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				switch method {
				case "target.resolve":
					if reflect.DeepEqual(requestMap(t, req)["kinds"], []any{"block"}) {
						assertRequest(t, req, map[string]any{"kinds": []any{"block"}, "queries": []any{"block:worker"}})
						return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:replacement","block_id":"block:worker"}}]}`), out)
					}
					assertRequest(t, req, map[string]any{"kinds": []any{"session"}, "queries": []any{"session:previous"}})
					resolvedPrevious = true
					if tc.unavailable {
						return context.DeadlineExceeded
					}
					return json.Unmarshal([]byte(tc.resolution), out)
				case "com.superlogical.terminal.process":
					if resolvedPrevious {
						t.Fatal("checked the previous session before verifying the wrapper PID")
					}
					return json.Unmarshal([]byte(`{"child":{"pid":42},"last_exit":null}`), out)
				default:
					t.Fatalf("unexpected method %s", method)
					return nil
				}
			}}
			session, err := a.workerPaneSession(t.Context(), "block:worker", 42, "session:previous")
			if !resolvedPrevious || session != tc.want || (err != nil) != (tc.want == "") ||
				errors.Is(err, ErrWorkerPaneVerificationUnavailable) != tc.unavailable {
				t.Fatalf("worker pane session = %q, %v, want %q (unavailable %v)", session, err, tc.want, tc.unavailable)
			}
		})
	}
}

func TestCloseWorkerReResolvesBlockAfterNotFoundOrSessionNotFound(t *testing.T) {
	for _, tc := range []struct {
		name      string
		closeCode string
		recheck   string
		recheckEr error
		wantErr   error
		wantAny   bool
	}{
		{
			name:      "moved_between_resolve_and_close_not_found",
			closeCode: "not_found",
			recheck:   `{"results":[{"status":"resolved","target":{"session_id":"session:other","block_id":"block:worker"}}]}`,
			wantErr:   ErrWorkerMoved,
		},
		{
			name:      "moved_between_resolve_and_close_session_not_found",
			closeCode: "session_not_found",
			recheck:   `{"results":[{"status":"resolved","target":{"session_id":"session:other","block_id":"block:worker"}}]}`,
			wantErr:   ErrWorkerMoved,
		},
		{
			name:      "confirmed_gone_after_not_found",
			closeCode: "not_found",
			recheck:   `{"results":[{"status":"not_found"}]}`,
		},
		{
			name:      "confirmed_gone_after_session_not_found",
			closeCode: "session_not_found",
			recheck:   `{"results":[{"status":"not_found"}]}`,
		},
		{
			name:      "recheck_unavailable_does_not_confirm_exit",
			closeCode: "not_found",
			recheckEr: context.DeadlineExceeded,
			wantAny:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolveCalls := 0
			a := adapter{call: func(_ context.Context, method string, req, out any) error {
				switch method {
				case "target.resolve":
					resolveCalls++
					if resolveCalls == 1 {
						return json.Unmarshal([]byte(`{"results":[{"status":"resolved","target":{"session_id":"session:owned","block_id":"block:worker"}}]}`), out)
					}
					if tc.recheckEr != nil {
						return tc.recheckEr
					}
					return json.Unmarshal([]byte(tc.recheck), out)
				case "block.close":
					return &rexAPIError{method: method, code: tc.closeCode, detail: "missing"}
				default:
					t.Fatalf("unexpected method %s", method)
					return nil
				}
			}}
			err := a.closeWorker(t.Context(), "session:owned", "block:worker")
			if resolveCalls != 2 {
				t.Fatalf("expected 2 target.resolve calls, got %d (err=%v)", resolveCalls, err)
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("closeWorker() err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.wantAny {
				if err == nil {
					t.Fatal("expected non-nil error when recheck failed")
				}
				return
			}
			if err != nil {
				t.Fatalf("closeWorker() unexpected error: %v", err)
			}
		})
	}
}
