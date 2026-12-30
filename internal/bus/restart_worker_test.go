package bus

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
)

type restartWorkerHost struct {
	*fakeHost
	interrupt    func()
	probed       []string
	panePID      int
	paneTeam     string
	paneChecks   int
	paneErr      error
	checkSession func(context.Context, string) (bool, error)
}

func (h *restartWorkerHost) WorkerPaneSession(ctx context.Context, block string, pid int, previousSession string) (string, error) {
	h.paneChecks++
	if block != "block:replacement" || pid != h.panePID {
		return "", errors.New("pane does not own the worker process")
	}
	if h.paneErr != nil {
		return "", h.paneErr
	}
	if previousSession != "" && previousSession != h.paneTeam {
		if h.checkSession == nil {
			return "", errors.New("worker pane is outside the expected Rex session")
		}
		exists, err := h.checkSession(ctx, previousSession)
		if err != nil {
			return "", err
		}
		if exists {
			return "", errors.New("worker pane is outside the expected Rex session")
		}
	}
	return h.paneTeam, nil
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
			if notice := root.take(); notice["type"] != "task.blocked" {
				t.Fatal(notice)
			}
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

func interruptedWorkerLaunch(t *testing.T, beforeCrash func(client)) (client, *restartWorkerHost, obj) {
	t.Helper()
	root, host, db := setup(t)
	controller := &restartWorkerHost{fakeHost: host, panePID: 123}
	root.b.host = controller
	job := root.call("delegate", obj{"agent": "agy", "task": "inspect"})
	root.tick()
	first := root.worker(host.launches[0])
	first.take()
	first.call("offline", nil)
	root.take()
	root.call("retry", obj{"task": job["task"]})
	controller.paneTeam = "session:" + host.launches[0].Team
	controller.interrupt = func() {
		launch := host.launches[1]
		next := root.worker(launch)
		pane := obj{"block": "block:replacement", "pid": controller.panePID, "proof": launch.PaneProof}
		if got := next.call("worker.pane", pane); got["status"] != "pending" || controller.paneChecks != 0 {
			t.Fatalf("registration while Start is in flight: %v, Rex lookups = %d", got, controller.paneChecks)
		}
		if beforeCrash != nil {
			beforeCrash(next)
		}
		if err := root.b.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.b.Tick(t.Context()); err == nil {
		t.Fatal("launch was persisted despite closing the broker")
	}
	controller.interrupt = nil
	reopened, err := Open(db, controller)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	root.b = reopened
	return root, controller, job
}

func TestMissingWorkerAfterInterruptedLaunchCanBeRetriedOrCancelled(t *testing.T) {
	for _, retry := range []bool{true, false} {
		action := "cancel"
		if retry {
			action = "retry"
		}
		t.Run(action, func(t *testing.T) {
			root, host, job := interruptedWorkerLaunch(t, nil)
			if notice := root.take(); notice["type"] != "task.blocked" || notice["execution"] == nil {
				t.Fatal(notice)
			}
			root.tick()
			if len(host.launches) != 2 {
				t.Fatalf("ambiguous launch was repeated automatically: %v", len(host.launches))
			}
			worker := root.worker(host.launches[1])
			if retry {
				root.call("retry", obj{"task": job["task"]})
			} else {
				root.call("cancel", obj{"task": job["task"]})
				root.call("delegate", obj{"queue": job["queue"], "task": "replacement"})
			}
			worker.bad("receive", nil)
			root.tick()
			if len(host.launches) != 3 {
				t.Fatalf("expected another launch after %s: %v", action, len(host.launches))
			}
			if host.launches[2].Token == host.launches[1].Token {
				t.Fatal("reused the uncertain launch's credential")
			}
			root.worker(host.launches[2]).take()
		})
	}
}

func TestInterruptedLaunchRecoveryRequiresVerifiableTicket(t *testing.T) {
	root, host, job := interruptedWorkerLaunch(t, nil)
	l := host.launches[1]
	root.take()
	// A second daemon startup must preserve the pending registration
	// without notifying the owner again.
	if err := root.b.recover(); err != nil {
		t.Fatal(err)
	}
	root.worker(l).call("read", obj{"ref": "self"})
	if got := events(root.call("receive", nil)); len(got) != 0 {
		t.Fatalf("duplicate launch notice: %v", got)
	}

	// A launch from a pre-registration daemon has no matching proof.
	if err := root.b.update(t.Context(), l.Team, func(tx *transaction) error {
		a := tx.member(l.Member)
		a.Starting, a.LaunchUncertain, a.PaneProofHash = true, false, ""
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := root.b.recover(); err != nil {
		t.Fatal(err)
	}
	root.worker(l).bad("receive", nil)
	if got := root.call("read", obj{"ref": job["task"]}); got["state"] != "blocked" {
		t.Fatalf("unverifiable launch is %v", got["state"])
	}
}

func TestLiveWorkerRecoversOwnedPaneAfterInterruptedLaunch(t *testing.T) {
	root, host, job := interruptedWorkerLaunch(t, nil)
	worker := root.worker(host.launches[1])
	registration := obj{"block": "block:replacement", "pid": host.panePID, "proof": host.launches[1].PaneProof}
	root.bad("worker.pane", registration)
	worker.bad("worker.pane", obj{"block": "block:replacement", "pid": host.panePID, "proof": host.launches[0].PaneProof})
	worker.bad("worker.pane", obj{"block": "block:replacement", "pid": host.panePID + 1, "proof": host.launches[1].PaneProof})
	paneTeam := host.paneTeam
	host.paneTeam = "session:other"
	worker.bad("worker.pane", registration)
	host.paneTeam = paneTeam
	if got, err := root.b.WaitEvents(t.Context(), WaitRequest{Team: host.launches[1].Team}); err != nil || len(got.Events) != 1 || got.Events[0].Kind != "task.blocked" {
		t.Fatalf("missing interruption before verified registration: %+v, %v", got, err)
	}
	worker.call("worker.pane", registration)
	if got := events(root.call("receive", nil)); len(got) != 0 {
		t.Fatal("verified pane still reports a missing worker", got)
	}
	root.bad("retry", obj{"task": job["task"]})
	if err := root.b.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(host.probed, []string{"block:replacement"}) {
		t.Fatalf("probe used %v instead of the authenticated worker pane", host.probed)
	}
	delivery := worker.take()
	root.bad("retry", obj{"task": job["task"]})
	worker.call("complete", obj{"delivery": delivery["id"], "summary": "replacement result"})
	if got := root.take(); got["text"] != "replacement result" {
		t.Fatal(got)
	}
}

func TestWorkerRecoversPaneInReplacementRexSession(t *testing.T) {
	root, host, job := interruptedWorkerLaunch(t, nil)
	launch := host.launches[1]
	worker := root.worker(launch)
	oldSession := host.paneTeam
	host.paneTeam = "session:replacement"
	host.checkSession = func(_ context.Context, session string) (bool, error) {
		if session != oldSession {
			t.Fatalf("looked up session %q, want %q", session, oldSession)
		}
		return false, nil
	}
	pane := obj{"block": "block:replacement", "pid": host.panePID, "proof": launch.PaneProof}
	if got := worker.call("worker.pane", pane); got["status"] != "registered" {
		t.Fatal(got)
	}
	if err := root.b.update(t.Context(), launch.Team, func(tx *transaction) error {
		if tx.RexSession != host.paneTeam || tx.Anchor != pane["block"] {
			t.Fatalf("wrong recovered target: %s %s", tx.RexSession, tx.Anchor)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	root.bad("retry", obj{"task": job["task"]})
}

func TestWorkerPaneDoesNotReplaceSessionChangedDuringVerification(t *testing.T) {
	root, host, _ := interruptedWorkerLaunch(t, nil)
	launch := host.launches[1]
	worker := root.worker(launch)
	host.paneTeam = "session:replacement"
	host.checkSession = func(ctx context.Context, _ string) (bool, error) {
		err := root.b.update(ctx, launch.Team, func(tx *transaction) error {
			tx.RexSession, tx.dirty = "session:concurrent", true
			return nil
		})
		if err != nil {
			t.Fatalf("could not update the team during the Rex lookup: %v", err)
		}
		return false, nil
	}
	pane := obj{"block": "block:replacement", "pid": host.panePID, "proof": launch.PaneProof}
	if got := worker.call("worker.pane", pane); got["status"] != "pending" {
		t.Fatal(got)
	}
	if err := root.b.update(t.Context(), launch.Team, func(tx *transaction) error {
		if a := tx.member(launch.Member); tx.RexSession != "session:concurrent" || a.Block != "" {
			t.Fatalf("stale proof changed the target: %q %q", tx.RexSession, a.Block)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveredPromptProtectsWorkerBeforeReceive(t *testing.T) {
	root, host, job := interruptedWorkerLaunch(t, nil)
	launch := host.launches[1]
	worker := root.worker(launch)
	worker.call("event", obj{"kind": "start", "session": "live", "turn": "one", "text": launch.Prompt})
	if got := events(root.call("receive", nil)); len(got) != 0 {
		t.Fatal("confirmed prompt still reports a missing worker", got)
	}
	root.bad("retry", obj{"task": job["task"]})
	if got := root.call("read", obj{"ref": job["task"]}); got["reason"] != nil && got["reason"] != "" {
		t.Fatalf("worker confirmed launch but still showed a launch problem: %v", got)
	}
	worker.take()
	worker.call("event", obj{"kind": "stop", "session": "live", "turn": "one", "text": "result"})
	later := root.call("delegate", obj{"queue": job["queue"], "task": "later"})
	root.tick()
	if got := worker.call("next", nil)["prompt"]; got == "" {
		t.Fatal("missing follow-up")
	}
	root.bad("retry", obj{"task": later["task"]})
	worker.take()
}

func TestReceivedWorkerAfterInterruptedLaunchCannotBeReplaced(t *testing.T) {
	root, host, job := interruptedWorkerLaunch(t, nil)
	worker := root.worker(host.launches[1])
	worker.take()
	if got := events(root.call("receive", nil)); len(got) != 0 {
		t.Fatal("acknowledged assignment still reports a missing worker", got)
	}
	if got := root.call("read", obj{"ref": job["task"]}); got["state"] != "running" || got["reason"] != nil && got["reason"] != "" {
		t.Fatalf("acknowledged assignment still shows a launch problem: %v", got)
	}
	root.bad("retry", obj{"task": job["task"]})
	root.tick()
	if len(host.launches) != 2 {
		t.Fatalf("retry duplicated a received assignment: %d launches", len(host.launches))
	}
	worker.call("worker.pane", obj{"block": "block:replacement", "pid": host.panePID, "proof": host.launches[1].PaneProof})
	if got := root.call("read", obj{"ref": job["task"]}); got["state"] != "running" {
		t.Fatal(got)
	}
}

func TestRecoveryDoesNotReportBlockedAfterAssignmentReceipt(t *testing.T) {
	for _, state := range []string{"running", "done"} {
		t.Run(state, func(t *testing.T) {
			root, host, job := interruptedWorkerLaunch(t, func(next client) {
				delivery := next.take()
				if state == "done" {
					next.call("complete", obj{"delivery": delivery["id"], "summary": "finished before restart"})
				}
			})
			events := events(root.call("receive", nil))
			if state == "running" && len(events) != 0 || state == "done" && (len(events) != 1 || events[0].(obj)["type"] != "task.result") {
				t.Fatalf("unexpected recovery events for %s task: %v", state, events)
			}
			worker := root.worker(host.launches[1])
			worker.call("worker.pane", obj{"block": "block:replacement", "pid": host.panePID, "proof": host.launches[1].PaneProof})
			if got := root.call("read", obj{"ref": job["task"]}); got["state"] != state {
				t.Fatal(got)
			}
		})
	}
}

func TestWorkerPaneRegistrationWaitsForRex(t *testing.T) {
	root, host, _ := interruptedWorkerLaunch(t, nil)
	worker := root.worker(host.launches[1])
	pane := obj{"block": "block:replacement", "pid": host.panePID, "proof": host.launches[1].PaneProof}
	for _, unavailable := range []error{context.DeadlineExceeded, rex.ErrWorkerPaneVerificationUnavailable} {
		host.paneErr = unavailable
		if got := worker.call("worker.pane", pane); got["status"] != "pending" {
			t.Fatalf("unavailable Rex should be retryable: %v", got)
		}
		worker.bad("worker.pane", obj{"block": "block:replacement", "pid": host.panePID, "proof": "unrelated"})
	}
	host.paneErr = nil
	if got := worker.call("worker.pane", pane); got["status"] != "registered" {
		t.Fatalf("worker did not register after Rex recovered: %v", got)
	}
}
