package rex

import (
	"context"
	"fmt"
	"os"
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
	team := fmt.Sprintf("integration-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		session, err := a.resolve(cleanupCtx, "session", "Agenta · "+team)
		if err != nil {
			t.Errorf("resolve integration session for cleanup: %v", err)
			return
		}
		if session.SessionID != "" {
			req := map[string]string{"session_id": session.SessionID}
			if err := callRex(cleanupCtx, "session.destroy", req, &struct{}{}); err != nil {
				t.Errorf("destroy integration session: %v", err)
			}
		}
	})

	var previous string
	var placed []target
	dir := t.TempDir()
	for i := 0; i < 5; i++ {
		argv := []string{"/bin/sleep", "30"}
		if i == 2 {
			argv = []string{"/bin/pwd"}
		}
		blockID, err := Start(ctx, Launch{
			Team: team, Member: fmt.Sprintf("worker-%d", i), Dir: dir,
			Anchor: previous, Index: i, Argv: argv,
		})
		if err != nil {
			t.Fatalf("start worker %d: %v", i, err)
		}
		previous = blockID
		block, err := a.resolve(ctx, "block", blockID)
		if err != nil || block.WindowID == "" {
			t.Fatalf("find worker %d placement: %#v, %v", i, block, err)
		}
		placed = append(placed, block)
	}
	sessionID := placed[0].SessionID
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
	}
	if err := callRex(ctx, "session.view", map[string]string{"session_id": sessionID}, &view); err != nil {
		t.Fatal(err)
	}
	if view.ActiveWindowID != firstTabID {
		t.Fatalf("overflow stole focus: active window %q, want %q", view.ActiveWindowID, firstTabID)
	}

	if alive, err := Alive(ctx, placed[0].BlockID); err != nil || !alive {
		t.Fatalf("sleep liveness = %v, %v", alive, err)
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
}
