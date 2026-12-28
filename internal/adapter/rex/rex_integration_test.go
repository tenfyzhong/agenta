package rex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRexIntegration(t *testing.T) {
	if os.Getenv("AGENTA_REX_INTEGRATION") != "1" {
		t.Skip("set AGENTA_REX_INTEGRATION=1 to run against a local Rex server")
	}
	t.Setenv("REX_BLOCK", "")
	t.Setenv("REX_SERVER", "should-not-be-used")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	a := adapter{call: callRex}
	team := fmt.Sprintf("%s %d", strings.Repeat("Index 🚀 ", 10), time.Now().UnixNano())
	var sessionID string
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if sessionID != "" {
			req := map[string]string{"session_id": sessionID}
			if err := callRex(cleanupCtx, "session.destroy", req, &struct{}{}); err != nil {
				t.Errorf("destroy integration session: %v", err)
			}
		}
	})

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
	for i := 0; i < 5; i++ {
		marker := fmt.Sprintf("worker-%d.cwd", i)
		argv := []string{"/bin/sh", "-c",
			`pwd -P > "$1" && printf '%s\n' "$2" >> "$1" || exit; if [ "$3" = true ]; then exec /bin/sleep 30; fi`,
			"rex-fixture", marker, literal, strconv.FormatBool(i != 2)}
		blockID, returnedSession, err := Start(ctx, Launch{
			Team: team, Member: fmt.Sprintf("Verify Project Startup %d", i+1), Dir: dir,
			Session: sessionID, Anchor: previous, Index: i, Argv: argv,
		})
		if err != nil {
			t.Fatalf("start worker %d: %v", i, err)
		}
		if sessionID == "" {
			sessionID = returnedSession
		} else if returnedSession != sessionID {
			t.Fatalf("worker %d started in %q, want %q", i, returnedSession, sessionID)
		}
		previous = blockID
		block, err := a.resolve(ctx, "block", blockID)
		if err != nil || block.WindowID == "" {
			t.Fatalf("find worker %d placement: %#v, %v", i, block, err)
		}
		placed = append(placed, block)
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
	secondTabID := placed[3].WindowID
	if firstTabID == secondTabID {
		t.Fatal("overflow worker did not start in a separate tab")
	}
	for i, block := range placed {
		windowID := firstTabID
		if i >= 3 {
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
	deadline := time.Now().Add(3 * time.Second)
	for {
		alive, err := Alive(ctx, placed[2].BlockID)
		if err != nil {
			t.Fatalf("pwd liveness: %v", err)
		}
		if !alive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("completed worker is still marked alive")
		}
		time.Sleep(50 * time.Millisecond)
	}

	closed := placed[4]
	if err := callRex(ctx, "block.close", map[string]string{"session_id": sessionID, "block_id": closed.BlockID}, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	blockID, returnedSession, err := Start(ctx, Launch{
		Team: team, Member: "Reopen Worker", Dir: dir, Session: sessionID,
		Anchor: closed.BlockID, Index: 2, Argv: []string{"/bin/sleep", "30"},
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
}
