package bus

import (
	"context"
	"testing"
)

type duringLaunchHost struct {
	*exitHost
	during func(Launch) error
}

func (h *duringLaunchHost) Start(ctx context.Context, l Launch) (string, string, error) {
	block, session, _ := h.fakeHost.Start(ctx, l)
	if h.during != nil {
		if err := h.during(l); err != nil {
			return "", "", err
		}
	}
	return block, session, nil
}

func TestRecoveryRevokesLegacyFailedLaunch(t *testing.T) {
	root, host, _ := setup(t)
	root.call("delegate", obj{"agent": "agy", "task": "first"})
	root.tick()
	l := host.launches[0]
	root.call("cancel", obj{"task": l.Task})
	if err := root.b.update(t.Context(), l.Team, func(tx *transaction) error {
		a := tx.member(l.Member)
		a.Online, a.Block, tx.dirty = false, "", true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := root.b.recover(); err != nil {
		t.Fatal(err)
	}
	root.worker(l).bad("event", obj{"kind": "start"})
	root.call("read", obj{"ref": "self"})
}

func TestInterruptedLaunchRequiresExplicitRetry(t *testing.T) {
	for _, cause := range []string{"timeout", "restart"} {
		t.Run(cause, func(t *testing.T) {
			root, host, path := setup(t)
			h := &duringLaunchHost{exitHost: &exitHost{fakeHost: host}}
			root.b.host = h
			if cause == "timeout" {
				h.during = func(Launch) error { return context.DeadlineExceeded }
			}
			root.call("delegate", obj{"agent": "agy", "task": "work"})
			root.tick()
			l := h.launches[0]
			if cause == "restart" {
				// Recreate the committed state before Start returned its pane.
				if err := root.b.update(t.Context(), l.Team, func(tx *transaction) error {
					a := tx.member(l.Member)
					a.Starting, a.Block = true, ""
					tx.Anchor, tx.RexSession, tx.dirty = "", "", true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := root.b.Close(); err != nil {
					t.Fatal(err)
				}
				b, err := Open(path, h)
				if err != nil {
					t.Fatal(err)
				}
				defer b.Close()
				root.b = b
			}
			root.tick()
			if got := root.call("read", obj{"ref": l.Task}); got["state"] != "blocked" || len(h.launches) != 1 {
				t.Fatal(got, len(h.launches))
			}
			root.worker(l).bad("event", obj{"kind": "start"})
			h.during = nil
			root.call("retry", obj{"task": l.Task})
			root.tick()
			if len(h.launches) != 2 || h.launches[1].Token == l.Token {
				t.Fatal("missing fresh launch")
			}
			root.worker(l).bad("read", obj{"ref": "self"})
			root.worker(h.launches[1]).take()
		})
	}
}

func TestCancelDuringLaunchRetiresOnlyUnclaimedPane(t *testing.T) {
	for _, stage := range []string{"unclaimed", "late hook", "claimed", "manual", "held"} {
		root, host, _ := setup(t)
		h := &duringLaunchHost{exitHost: &exitHost{fakeHost: host}}
		root.b.host = h
		h.during = func(l Launch) error {
			if stage == "claimed" {
				root.worker(l).take()
			}
			root.call("cancel", obj{"task": l.Task})
			switch stage {
			case "late hook":
				root.worker(l).call("event", obj{"kind": "start", "text": l.Prompt})
			case "manual":
				root.worker(l).call("event", obj{"kind": "start", "text": "manual takeover"})
			case "held":
				root.call("hold", obj{"agent": l.Member})
			}
			return nil
		}
		root.call("delegate", obj{"agent": "agy", "task": "work"})
		root.tick()
		l := host.launches[0]
		if stage == "claimed" || stage == "held" || stage == "manual" {
			if len(h.closed) != 0 {
				t.Fatal("closed protected pane", stage)
			}
			root.worker(l).call("read", obj{"ref": "self"})
		} else {
			if len(h.closed) != 1 || h.closed[0] != "session:"+l.Team+"/block"+l.Member {
				t.Fatal("unclaimed close", stage, h.closed)
			}
			root.worker(l).bad("event", obj{"kind": "start"})
		}
	}
}

func TestCancelUnclaimedNativeLaunchRetiresPane(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			root, host, _ := setup(t)
			h := &duringLaunchHost{exitHost: &exitHost{fakeHost: host}}
			root.b.host = h
			h.during = func(l Launch) error {
				root.call("cancel", obj{"task": l.Task})
				root.worker(l).call("event", obj{"kind": "start", "session": "late", "text": l.Prompt})
				return nil
			}
			root.call("delegate", obj{"agent": provider, "task": "first"})
			root.tick()
			l := host.launches[0]
			if len(h.closed) != 1 || h.closed[0] != "session:"+l.Team+"/block"+l.Member {
				t.Fatalf("unclaimed launch retained its pane: %v", h.closed)
			}
			root.worker(l).bad("read", obj{"ref": "self"})
		})
	}
}

func TestRefreshCallerAnchorBeforeFirstLaunch(t *testing.T) {
	root, host, _ := setup(t)
	root.r.Anchor = "block:old"
	root.call("read", obj{"ref": "self"})
	root.r.Anchor = "block:live"
	root.call("delegate", obj{"agent": "agy", "task": "first"})
	root.tick()
	first := host.launches[0]
	if first.Anchor != "block:live" {
		t.Fatal(first.Anchor)
	}
	root.r.Anchor = "block:elsewhere"
	root.call("delegate", obj{"agent": "agy", "task": "second"})
	root.tick()
	if host.launches[1].Anchor != "block"+first.Member {
		t.Fatal("replaced live anchor")
	}
}

func TestEarlyExitForgetsStaleCallerAndKeepsCleanupAlive(t *testing.T) {
	root, host, _ := setup(t)
	h := &duringLaunchHost{exitHost: &exitHost{fakeHost: host, cleanupErr: errTest("busy")}}
	root.b.host = h
	root.r.Anchor = "block:stale"
	h.during = func(l Launch) error {
		root.worker(l).call("offline", nil)
		return nil
	}
	root.call("delegate", obj{"agent": "agy", "task": "first"})
	root.tick()
	l := host.launches[0]
	if busy, err := root.b.hasWork(t.Context(), l.Team); err != nil || !busy {
		t.Error("lost pending cleanup", err)
	}
	if err := root.b.update(t.Context(), l.Team, func(tx *transaction) error {
		if tx.Anchor != "" || tx.RexSession == "" {
			t.Error("unexpected session anchor", tx.RexSession, tx.Anchor)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
