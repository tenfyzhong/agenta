package rex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func rexIntegrationContext(t *testing.T) context.Context {
	t.Helper()
	if os.Getenv("AGENTA_REX_INTEGRATION") != "1" {
		t.Skip("set AGENTA_REX_INTEGRATION=1 to run against a local Rex server")
	}
	t.Setenv("REX_BLOCK", "")
	t.Setenv("REX_SERVER", "should-not-be-used")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func cleanupRexIntegrationSession(t *testing.T, session string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req := map[string]string{"session_id": session}
		if err := callRex(ctx, "session.destroy", req, &struct{}{}); err != nil {
			t.Errorf("destroy integration session: %v", err)
		}
	})
}

func TestRexSplitTargetClosesDuringLaunch(t *testing.T) {
	ctx := rexIntegrationContext(t)
	launch := Launch{
		Team: fmt.Sprintf("Split race %d", time.Now().UnixNano()), Member: "Existing worker",
		Dir: t.TempDir(), Argv: []string{"/bin/sleep", "30"},
	}
	first, session, err := Start(ctx, launch)
	if err != nil {
		t.Fatal(err)
	}
	cleanupRexIntegrationSession(t, session)
	launch.Anchor, launch.Session, launch.Index = first, session, 1
	launch.Member = "Second worker"
	second, _, err := Start(ctx, launch)
	if err != nil {
		t.Fatal(err)
	}
	// Worker three would split the left pane. Close it just after reading
	// the layout, leaving the right pane as the only viable split target.
	launch.Anchor, launch.Index, launch.Member = second, 2, "Third worker"
	splits := 0
	a := adapter{call: func(ctx context.Context, method string, req, out any) error {
		if method == "session.new_split" {
			splits++
			if splits == 1 {
				assertRequest(t, req, map[string]any{"anchor_id": first})
				if err := CloseWorker(ctx, session, first); err != nil {
					t.Fatal(err)
				}
			} else {
				assertRequest(t, req, map[string]any{"anchor_id": second})
			}
		}
		return callRex(ctx, method, req, out)
	}}
	third, got, err := a.start(ctx, launch)
	if err != nil || got != session || splits != 2 {
		t.Fatalf("replacement returned %q, %q, %v in %d splits", third, got, err, splits)
	}
	blocks, err := a.listBlocks(ctx, session)
	if err != nil || len(blocks) != 2 || blocks[0].WindowID != blocks[1].WindowID {
		t.Fatalf("expected two panes in the same tab: %+v, %v", blocks, err)
	}
}

func TestRexIntegration(t *testing.T) {
	ctx := rexIntegrationContext(t)
	a := adapter{call: callRex}
	team := fmt.Sprintf("%s %d", strings.Repeat("Index 🚀 ", 10), time.Now().UnixNano())
	var sessionID string

	var previous string
	var placed []target
	dir := filepath.Join(t.TempDir(), "Rex project's worktree Δ")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	const literal = "worker's argument $(unexpanded)"
	workerExitGate := filepath.Join(dir, "exit-worker-2")
	for i := 0; i < 5; i++ {
		marker := fmt.Sprintf("worker-%d.cwd", i)
		argv := []string{"/bin/sh", "-c",
			`pwd -P > "$1" && printf '%s\n' "$2" >> "$1" || exit; if [ "$3" = true ]; then exec /bin/sleep 30; fi; while [ ! -f "$4" ]; do /bin/sleep 0.05; done`,
			"rex-fixture", marker, literal, strconv.FormatBool(i != 2), workerExitGate}
		blockID, returnedSession, err := Start(ctx, Launch{
			Team: team, Member: fmt.Sprintf("Verify Project Startup %d", i+1), Dir: dir,
			Session: sessionID, Anchor: previous, Index: i, Argv: argv,
		})
		if err != nil {
			t.Fatalf("start worker %d: %v", i, err)
		}
		if sessionID == "" {
			sessionID = returnedSession
			cleanupRexIntegrationSession(t, sessionID)
		} else if returnedSession != sessionID {
			t.Fatalf("worker %d started in %q, want %q", i, returnedSession, sessionID)
		}
		previous = blockID
		block, err := a.resolve(ctx, "block", blockID)
		if err != nil || block.WindowID == "" {
			t.Fatalf("find worker %d placement: %#v, %v", i, block, err)
		}
		placed = append(placed, block)
		if i < 4 {
			checkWorkerGrid(t, ctx, sessionID, placed)
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			body, err := os.ReadFile(filepath.Join(dir, marker))
			if err == nil && string(body) == dir+"\n"+literal+"\n" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("worker %d did not start in the project or preserve its argument: %q, %v", i, body, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	firstTabID := placed[0].WindowID
	secondTabID := placed[4].WindowID
	if firstTabID == secondTabID {
		t.Fatal("overflow worker did not start in a separate tab")
	}
	for i, block := range placed {
		windowID := firstTabID
		if i >= 4 {
			windowID = secondTabID
		}
		if block.SessionID != sessionID || block.WindowID != windowID {
			t.Fatalf("worker %d placement = %#v, want %s in %s", i, block, windowID, sessionID)
		}
	}
	var view struct {
		ActiveWindowID string `json:"active_window_id"`
		Label          string `json:"label"`
	}
	if err := callRex(ctx, "session.view", map[string]string{"session_id": sessionID}, &view); err != nil {
		t.Fatal(err)
	}
	if view.ActiveWindowID != firstTabID {
		t.Fatalf("overflow stole focus: active window %q, want %q", view.ActiveWindowID, firstTabID)
	}
	if view.Label != "Agenta "+team {
		t.Fatalf("session label %q, want %q", view.Label, "Agenta "+team)
	}

	if alive, err := Alive(ctx, placed[0].BlockID); err != nil || !alive {
		t.Fatalf("sleep liveness = %v, %v", alive, err)
	}
	var proc struct {
		Child      *struct{ Name string } `json:"child"`
		Foreground *struct{ Name string } `json:"foreground"`
	}
	if err := callRex(ctx, "com.superlogical.terminal.process", map[string]any{"session_id": sessionID, "block_id": placed[0].BlockID, "args": map[string]any{}}, &proc); err != nil {
		t.Fatal(err)
	}
	if proc.Child == nil || proc.Foreground == nil || proc.Child.Name == "login" || proc.Foreground.Name == "login" {
		t.Fatalf("worker terminal wrapped by login: child=%+v foreground=%+v", proc.Child, proc.Foreground)
	}
	if err := os.WriteFile(workerExitGate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		alive, err := Alive(ctx, placed[2].BlockID)
		if err != nil {
			t.Fatalf("pwd liveness: %v", err)
		}
		block, err := a.resolve(ctx, "block", placed[2].BlockID)
		if err != nil {
			t.Fatalf("resolve exited worker: %v", err)
		}
		if !alive && block.BlockID == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("completed worker did not close: alive=%v block=%#v", alive, block)
		}
		time.Sleep(50 * time.Millisecond)
	}

	closed := placed[4]
	if err := CloseWorker(ctx, "session:unrelated", closed.BlockID); err == nil {
		t.Fatal("accepted a worker in another session")
	}
	if err := CloseWorker(ctx, sessionID, closed.BlockID); err != nil {
		t.Fatal(err)
	}
	if err := CloseWorker(ctx, sessionID, closed.BlockID); err != nil {
		t.Fatalf("closing a missing worker should be idempotent: %v", err)
	}
	reopenedExitGate := filepath.Join(dir, "exit-reopened")
	blockID, returnedSession, err := Start(ctx, Launch{
		Team: team, Member: "Reopen Worker", Dir: dir, Session: sessionID,
		Anchor: closed.BlockID, Index: 2, Argv: []string{"/bin/sh", "-c", `while [ ! -f "$1" ]; do /bin/sleep 0.05; done`, "rex-fixture", reopenedExitGate},
	})
	if err != nil || returnedSession != sessionID {
		t.Fatalf("reopen worker in saved session: %q, %v", returnedSession, err)
	}
	block, err := a.resolve(ctx, "block", blockID)
	if err != nil || block.WindowID == "" || block.WindowID == firstTabID || block.WindowID == secondTabID || block.SessionID != sessionID {
		t.Fatalf("reopened worker did not get a new tab in the same session: %#v, %v", block, err)
	}
	if err := Rename(ctx, blockID, "Review Startup Checks"); err != nil {
		t.Fatalf("rename reopened worker: %v", err)
	}
	if err := os.WriteFile(reopenedExitGate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		var after struct {
			Windows []struct {
				ID string `json:"window_id"`
			} `json:"windows"`
		}
		if err := callRex(ctx, "session.view", map[string]string{"session_id": sessionID}, &after); err != nil {
			t.Fatalf("inspect session after last worker exit: %v", err)
		}
		open := false
		for _, w := range after.Windows {
			if w.ID == closed.WindowID || w.ID == block.WindowID {
				open = true
				break
			}
		}
		if !open {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a worker tab stayed open after its last worker exited: %+v", after.Windows)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Only the right pair remains once the top-left worker closes too.
	// A new column must go beside the pair, not beside just its lower pane.
	if err := CloseWorker(ctx, sessionID, placed[0].BlockID); err != nil {
		t.Fatal(err)
	}
	replacement, _, err := Start(ctx, Launch{
		Team: team, Member: "Restore Column", Dir: dir, Session: sessionID,
		Anchor: placed[3].BlockID, Index: 2, Argv: []string{"/bin/sleep", "30"},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkWorkerGrid(t, ctx, sessionID, []target{placed[1], {BlockID: replacement}, placed[3]})
}

func checkWorkerGrid(t *testing.T, ctx context.Context, sessionID string, placed []target) {
	t.Helper()
	type node struct {
		BlockID string `json:"block_id"`
		Rect    [4]float64
		Split   *struct{ Before, After node }
	}
	var view struct {
		Windows []struct {
			ID     string `json:"window_id"`
			Layers []struct{ Layout node }
		}
	}
	if err := callRex(ctx, "session.view", map[string]string{"session_id": sessionID}, &view); err != nil {
		t.Fatal(err)
	}
	got := map[string][4]float64{}
	var visit func(node)
	visit = func(n node) {
		if n.Split == nil {
			got[n.BlockID] = n.Rect
			return
		}
		visit(n.Split.Before)
		visit(n.Split.After)
	}
	for _, w := range view.Windows {
		if w.ID == placed[0].WindowID && len(w.Layers) > 0 {
			visit(w.Layers[0].Layout)
		}
	}
	// Rex reports x, y, width and height as fractions of the window.
	rects := [][][4]float64{
		{{0, 0, 1, 1}},
		{{0, 0, .5, 1}, {.5, 0, .5, 1}},
		{{0, 0, .5, .5}, {.5, 0, .5, 1}, {0, .5, .5, .5}},
		{{0, 0, .5, .5}, {.5, 0, .5, .5}, {0, .5, .5, .5}, {.5, .5, .5, .5}},
	}
	want := map[string][4]float64{}
	for i, block := range placed {
		want[block.BlockID] = rects[len(placed)-1][i]
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%d panes: got %v, want %v", len(placed), got, want)
	}
}
