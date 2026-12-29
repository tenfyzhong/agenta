package bus

import (
	"context"
	"slices"
	"testing"
)

type restartWorkerHost struct {
	*fakeHost
	interrupt func()
	probed    []string
}

func (h *restartWorkerHost) Start(ctx context.Context, launch Launch) (string, string, error) {
	block, session, err := h.fakeHost.Start(ctx, launch)
	if h.interrupt != nil {
		h.interrupt()
		return "block:replacement", session, err
	}
	return block, session, err
}

func (h *restartWorkerHost) Alive(_ context.Context, block string) (bool, error) {
	h.probed = append(h.probed, block)
	return block == "block:replacement", nil
}

func TestRecoveryDiscardsPreviousWorkerPaneDuringLaunch(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "replacement_launch"
		if legacy {
			name = "legacy_launch_record"
		}
		t.Run(name, func(t *testing.T) {
			root, host, db := setup(t)
			controller := &restartWorkerHost{fakeHost: host}
			root.b.host = controller
			job := root.call("delegate", obj{"agent": "codex", "task": "first"})
			root.tick()
			firstLaunch := host.launches[0]
			first := root.worker(firstLaunch)
			first.take()
			first.call("offline", nil)
			root.take()
			root.call("retry", obj{"task": job["task"]})

			oldBroker := root.b
			var blockAtLaunch string
			controller.interrupt = func() {
				err := oldBroker.update(t.Context(), firstLaunch.Team, func(tx *transaction) error {
					worker := tx.member(firstLaunch.Member)
					blockAtLaunch = worker.Block
					if legacy {
						// Older daemons replaced the token while retaining the old pane.
						worker.Block = "block" + firstLaunch.Member
						worker.FirstDelivery = ""
						tx.dirty = true
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := oldBroker.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := root.b.Tick(t.Context()); err == nil {
				t.Fatal("launch unexpectedly persisted its pane after the broker closed")
			}
			controller.interrupt = nil
			reopened, err := Open(db, controller)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			root.b = reopened
			second := root.worker(host.launches[1])
			delivery := second.take()

			if err := reopened.Probe(t.Context()); err != nil {
				t.Fatal(err)
			}
			if len(controller.probed) != 0 {
				t.Fatalf("probe checked panes from a previous launch: %v", controller.probed)
			}
			if !legacy && blockAtLaunch != "" {
				t.Fatalf("replacement credential was persisted with previous pane %q", blockAtLaunch)
			}
			second.call("read", obj{"ref": "self"})
			if got := root.call("read", obj{"ref": job["task"]}); got["state"] != "running" {
				t.Fatalf("replacement task is %v, want running", got["state"])
			}

			if notice := root.take(); notice["type"] != "task.blocked" {
				t.Fatal(notice)
			}
			if legacy {
				second.bad("complete", obj{"summary": "ambiguous legacy result"})
			}
			second.call("complete", obj{"delivery": delivery["id"], "summary": "replacement result"})
			if result := root.take(); result["text"] != "replacement result" || result["task_state"] != "done" || result["task"] != delivery["task"] {
				t.Fatal(result)
			}
			// The worker wrapper's positive exit signal works without a pane ID.
			second.call("offline", nil)
			second.bad("read", obj{"ref": "self"})
		})
	}
}

func TestRecoveryPreservesPaneFromCompletedWorkerLaunch(t *testing.T) {
	root, host, db := setup(t)
	controller := &restartWorkerHost{fakeHost: host}
	root.b.host = controller
	job := root.call("delegate", obj{"agent": "codex", "task": "inspect"})
	root.tick()
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(db, controller)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	root.b = reopened
	worker := root.worker(host.launches[0])
	worker.take()
	if err := root.b.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if expected := []string{"block" + host.launches[0].Member}; !slices.Equal(controller.probed, expected) {
		t.Fatalf("probed %v, want %v", controller.probed, expected)
	}
	if got := root.call("read", obj{"ref": job["task"]}); got["state"] != "blocked" {
		t.Fatal(got)
	}
	worker.bad("read", obj{"ref": "self"})
}
