package bus

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestIdleOnlyAfterWorkAndWake(t *testing.T) {
	synctest.Test(t, checkIdleAfterWorkAndWake)
}

func checkIdleAfterWorkAndWake(t *testing.T) {
	root, h := setupRootWake(t, "Codex", "019a5555-5555-7555-8555-555555555555")
	check := func(want bool) {
		t.Helper()
		time.Sleep(2 * time.Millisecond)
		if got := root.b.IdleDelay(t.Context(), time.Millisecond); (got == 0) != want {
			t.Fatalf("idle delay %v, want idle %v", got, want)
		}
	}
	check(true)
	receipt := root.call("delegate", obj{"agent": "agy", "title": "Retry Wake", "task": "Work"})
	check(false)
	root.tick()
	w := root.worker(h.launches[0])
	w.call("receive", nil)
	check(false)
	h.rootWakeErr = errors.New("unavailable")
	w.call("complete", obj{"summary": "Done"})
	w.call("offline", nil)
	root.tick()
	check(false)
	// Finish the deferred Rex check before isolating the pending root wake.
	time.Sleep(2 * time.Second)
	root.tick()
	check(false)
	root.call("receive", nil)
	check(true)
	release := root.b.watchRoot(rootWatch{teamID: receipt["team"].(string)})
	check(false)
	release(false)
	check(true)
}
