package bus

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
)

type exitHost struct {
	*fakeHost
	closed     []string
	err        error
	cleaned    []string
	cleanupErr error
}

type retainedSessionHost struct {
	*exitHost
	rechecked   []string
	exitOnStart *client
}

func (h *retainedSessionHost) Start(ctx context.Context, l Launch) (string, string, error) {
	if h.exitOnStart != nil {
		h.exitOnStart.worker(l).call("offline", nil)
	}
	return h.fakeHost.Start(ctx, l)
}

func (h *retainedSessionHost) CleanupSession(_ context.Context, session, team string, _ []string) (bool, error) {
	h.cleaned = append(h.cleaned, session+"/"+team)
	return false, nil
}

func (h *retainedSessionHost) DestroyEmptySession(_ context.Context, session string) (bool, error) {
	h.rechecked = append(h.rechecked, session)
	return true, nil
}

func TestEmptySessionRecheckYieldsAndRespectsNewWork(t *testing.T) {
	for _, followUp := range []string{"none", "live", "exited"} {
		synctest.Test(t, func(t *testing.T) {
			root, fake, _ := setup(t)
			h := &retainedSessionHost{exitHost: &exitHost{fakeHost: fake}}
			root.b.host = h
			root.call("delegate", obj{"agent": "codex", "task": "inspect"})
			root.tick()
			l := h.launches[0]
			worker := root.worker(l)
			worker.take()
			worker.call("complete", obj{"summary": "done"})
			root.take()
			worker.call("offline", nil)
			start := time.Now()
			root.tick()
			root.tick()
			if len(h.cleaned) != 1 || len(h.rechecked) != 0 || time.Since(start) != 0 {
				t.Fatal("cleanup should defer without waiting in the scheduler", h)
			}
			if followUp != "none" {
				if followUp == "exited" {
					h.exitOnStart = &root
				}
				root.call("delegate", obj{"agent": "codex", "task": "more"})
				root.tick()
				if len(h.launches) != 2 {
					t.Fatal("follow-up did not start")
				}
				if followUp == "exited" && len(h.cleaned) != 2 {
					t.Fatal("new dashboard skipped cleanup after a fast worker exit")
				}
			}
			time.Sleep(2 * time.Second)
			root.tick()
			root.tick()
			if followUp == "live" && len(h.rechecked) != 0 {
				t.Fatal("cleanup continued after a new worker started", h.rechecked)
			}
			if followUp != "live" && (len(h.rechecked) != 1 || h.rechecked[0] != "session:"+l.Team) {
				t.Fatal("expected a single delayed recheck of the same session", h.rechecked)
			}
		})
	}
}

func completeCodexTurn(w client, launch Launch, summary string) {
	w.t.Helper()
	w.call("event", obj{"kind": "start", "session": launch.Member, "turn": "first", "text": launch.Prompt})
	w.call("complete", obj{"summary": summary})
	w.call("event", obj{"kind": "stop", "session": launch.Member, "turn": "first"})
}

func (h *exitHost) CleanupSession(_ context.Context, session, team string, _ []string) (bool, error) {
	h.cleaned = append(h.cleaned, session+"/"+team)
	return h.cleanupErr == nil, h.cleanupErr
}

func TestCleanupSessionAfterLastWorkerExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, a, b, host := pair(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		team := h.launches[0].Team
		queue := root.call("read", obj{"ref": h.launches[0].Member})["queue"]
		completeCodexTurn(a, h.launches[0], "first")
		root.tick()
		time.Sleep(5 * time.Second)
		root.tick()
		root.tick()
		if len(h.closed) != 1 || len(h.cleaned) != 0 {
			t.Fatalf("cleaned up with a live peer: %+v", h)
		}
		b.call("offline", nil)
		time.Sleep(2 * time.Second)
		root.tick()
		root.tick()
		if len(h.cleaned) != 1 || h.cleaned[0] != "session:"+team+"/"+team {
			t.Fatalf("expected one cleanup for the exited team, got %v", h.cleaned)
		}
		root.call("delegate", obj{"queue": queue, "task": "follow up"})
		root.tick()
		if len(h.launches) != 3 || h.launches[2].RexSession != "" || h.launches[2].Anchor != "" {
			t.Fatal("follow-up targeted a destroyed session", h.launches)
		}
	})
}

func TestRetainedRexPaneAllowsDaemonIdleExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, fake, db := setup(t)
		host := &exitHost{fakeHost: fake, cleanupErr: rex.ErrWorkerRunning}
		root.b.host = host
		root.call("delegate", obj{"agent": "codex", "task": "inspect"})
		root.tick()
		launch := fake.launches[0]
		worker := root.worker(launch)
		worker.take()
		worker.call("complete", obj{"summary": "verified"})
		root.take()
		worker.call("offline", nil)
		state := func() string {
			t.Helper()
			var value string
			if err := root.b.db.QueryRow("SELECT state FROM teams WHERE id=?", launch.Team).Scan(&value); err != nil {
				t.Fatal(err)
			}
			return value
		}
		retained := state()
		for range 4 {
			root.tick()
			root.tick()
			time.Sleep(16 * time.Second)
		}
		root.tick()
		if len(host.cleaned) != 5 || len(host.closed) != 0 {
			t.Fatalf("expected paced cleanup attempts without closing the worker: cleaned=%v, closed=%v", host.cleaned, host.closed)
		}
		if delay := root.b.IdleDelay(t.Context(), time.Minute); delay != 0 {
			t.Fatalf("cleanup retries kept the daemon active: idle delay %v", delay)
		}
		if got := state(); got != retained {
			t.Fatal("cleanup retries rewrote the retained team")
		}

		// The pane exits while the daemon is stopped. The next daemon
		// must still know which session to clean up.
		if err := root.b.Close(); err != nil {
			t.Fatal(err)
		}
		host.cleanupErr = nil
		reopened, err := Open(db, host)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		root.b = reopened
		root.tick()
		root.tick()
		if len(host.cleaned) != 6 || len(host.closed) != 0 {
			t.Fatalf("cleanup did not resume after daemon restart: cleaned=%v, closed=%v", host.cleaned, host.closed)
		}
	})
}

func (h *exitHost) CloseWorker(_ context.Context, session, block string) error {
	h.closed = append(h.closed, session+"/"+block)
	return h.err
}

func TestAutoExitWithQueuedQuestionAfterResultAck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, fake, db := setup(t)
		h := &exitHost{fakeHost: fake}
		root.b.host = h
		job := root.call("delegate", obj{"agent": "agy", "task": "review"})
		root.tick()
		l := h.launches[0]
		w := root.worker(l)
		w.call("event", obj{"kind": "start", "session": "s", "text": l.Prompt})
		w.take()
		q := root.call("send", obj{"to": l.Member, "task": l.Task, "text": "Please report your findings"})
		w.call("complete", obj{"summary": "reviewed"})
		result := root.take()
		w.call("event", obj{"kind": "stop", "session": "s"})
		root.tick()
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 0 {
			t.Fatal("receive alone must not retire a worker with an unread question")
		}
		root.call("ack", obj{"batch": job["batch"], "ref": result["ref"]})
		if err := root.b.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := Open(db, h)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		root.b = reopened
		root.tick()
		time.Sleep(2 * time.Second)
		root.tick()
		if len(h.closed) != 0 || root.call("read", obj{"ref": q["id"]})["state"] != "queued" {
			t.Fatal("skipped the grace period")
		}
		root.call("hold", obj{"agent": l.Member})
		time.Sleep(4 * time.Second)
		root.tick()
		if len(h.closed) != 0 || root.call("read", obj{"ref": q["id"]})["state"] != "queued" {
			t.Fatal("hold must preserve the pending question")
		}
		root.call("release", obj{"agent": l.Member})
		root.tick()
		time.Sleep(4 * time.Second)
		root.tick()
		root.tick()
		if len(h.closed) != 1 || len(h.cleaned) != 1 {
			t.Fatalf("queued question kept the completed worker open: closed=%v cleaned=%v", h.closed, h.cleaned)
		}
		if got := root.call("read", obj{"ref": q["id"]}); got["state"] != "cancelled" || got["text"] != "Please report your findings" {
			t.Fatal("expected a preserved, undelivered question", got)
		}
		root.call("delegate", obj{"queue": job["queue"], "task": "next"})
		root.tick()
		if len(h.launches) != 2 {
			t.Fatal("queue did not reopen after retirement")
		}
		if got := root.worker(h.launches[1]).take(); got["text"] != "next" {
			t.Fatal("stale question leaked into the new session", got)
		}
	})
}

func TestRevisionKeepsOriginalSubmissionBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, fake, _ := setup(t)
		h := &exitHost{fakeHost: fake}
		root.b.host = h
		job := root.call("delegate", obj{"agent": "agy", "task": "review"})
		root.tick()
		l := h.launches[0]
		w := root.worker(l)
		w.take()
		q := root.call("send", obj{"to": l.Member, "task": l.Task, "text": "status?"})
		w.call("complete", obj{"summary": "report"})
		revised := root.call("publish", obj{"task": l.Task, "text": "revised report"})
		root.call("ack", obj{"batch": job["batch"], "ref": revised["ref"]})
		root.tick()
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 || root.call("read", obj{"ref": q["id"]})["state"] != "cancelled" {
			t.Fatal("revising the report stranded the original reminder")
		}
	})
}

func TestAutoExitUsesWriteSubmissionBeforeIntegration(t *testing.T) {
	for _, after := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			root, fake, _ := setup(t)
			h := &exitHost{fakeHost: fake}
			root.b.host = h
			job := root.call("delegate", obj{"agent": "agy", "task": "implement", "mode": "write", "plan_ref": root.approved("plan")})
			root.tick()
			l := h.launches[0]
			w := assignedWriter(root, l)
			send := func() {
				root.call("send", obj{"to": l.Member, "task": l.Task, "text": "update?"})
			}
			if !after {
				send()
			}
			w.call("complete", obj{"summary": "implemented"})
			if after {
				send()
			}
			root.tick()
			root.call("ack", obj{"batch": job["batch"], "ref": root.take()["ref"]})
			root.tick()
			time.Sleep(4 * time.Second)
			root.tick()
			if after && (len(h.closed) != 0 || w.take()["text"] != "update?") {
				t.Fatal("lost question sent during integration")
			}
			if !after && len(h.closed) != 1 {
				t.Fatal("question kept integrated worker open")
			}
		})
	}
}

func TestAutoExitKeepsOtherUnreadMessages(t *testing.T) {
	for _, variant := range []string{"after result", "unscoped", "note", "peer", "automatic delivery"} {
		t.Run(variant, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, fake, _ := setup(t)
				h := &exitHost{fakeHost: fake}
				root.b.host = h
				provider := "agy"
				if variant == "automatic delivery" {
					provider = "pi"
				}
				job := root.call("delegate", obj{"agent": provider, "task": "review"})
				root.tick()
				l := h.launches[0]
				w := root.worker(l)
				w.take()
				sender := root
				msg := obj{"to": l.Member, "task": l.Task, "text": "clarify"}
				switch variant {
				case "unscoped":
					delete(msg, "task")
				case "note":
					msg["kind"] = "note"
				case "peer":
					root.call("delegate", obj{"agent": "agy", "task": "also review"})
					root.tick()
					sender = root.worker(h.launches[1])
				}
				var earlier obj
				if variant == "after result" {
					earlier = root.call("send", msg)
					w.call("complete", obj{"summary": "done"})
				}
				q := sender.call("send", msg)
				if variant != "after result" {
					w.call("complete", obj{"summary": "done"})
				}
				root.call("ack", obj{"batch": job["batch"], "ref": root.take()["ref"]})
				root.tick()
				time.Sleep(5 * time.Second)
				root.tick()
				if earlier != nil {
					got := events(w.call("receive", obj{"limit": 1}))
					if len(got) != 1 || got[0].(obj)["id"] != earlier["id"] {
						t.Fatal("mixed inbox must preserve earlier mail too", got)
					}
				}
				if len(h.closed) != 0 || w.take()["id"] != q["id"] {
					t.Fatal("worker must stay available for pending mail")
				}
			})
		})
	}
}

// Reuse the previous process only while the next delivery is still claimable.
func restartManualWorker(t *testing.T, root client, h *fakeHost, taskID any) client {
	t.Helper()
	before := len(h.launches)
	root.tick()
	time.Sleep(2 * time.Second)
	root.tick()
	if got := root.call("read", obj{"ref": taskID}); got["state"] != "assigned" || len(h.launches) != before {
		t.Fatal("expected an assignment in the original session during grace", got)
	}
	time.Sleep(2 * time.Second)
	root.tick()
	root.tick()
	if len(h.launches) != before+1 || h.launches[before].Task != taskID {
		t.Fatalf("expected a fresh session for %v, launches %d -> %d", taskID, before, len(h.launches))
	}
	return root.worker(h.launches[before])
}

func TestManualWriteHandoffBeforeIntegration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, h, _ := integrationSetup(t)
		first := root.call("delegate", obj{"agent": "agy", "mode": "write", "task": "first", "plan_ref": root.approved("plan")})
		root.call("delegate", obj{"agent": "pi", "task": "parallel read"})
		root.tick()
		l := h.launches[0]
		writer := assignedWriter(root, l)
		reader := root.worker(h.launches[1])
		reader.take()
		writer.call("complete", obj{"summary": "first commit"})
		root.tick()
		time.Sleep(4 * time.Second)
		root.tick()
		writer.call("read", obj{"ref": "self"})
		second := root.call("delegate", obj{"queue": first["queue"], "task": "second", "plan_ref": first["plan_ref"]})
		root.tick()
		reader.call("complete", obj{"summary": "read complete"})
		next := restartManualWorker(t, root, &h.fakeHost, second["task"])
		writer.bad("receive", nil)
		if len(h.batches) != 1 || len(h.batches[0]) != 1 {
			t.Fatal("first commit did not integrate before relaunch", h.batches)
		}
		last := h.prepared[len(h.prepared)-1]
		commit := "commit-" + l.Member
		if last.SyncBranch != h.branch || last.SyncFrom != commit || last.SyncTo != "rebased-"+commit {
			t.Fatalf("lost checkout synchronization on relaunch: %q -> %q", last.SyncFrom, last.SyncTo)
		}
		if got := next.take(); got["task"] != second["task"] {
			t.Fatal(got)
		}
	})
}

func TestManualNestedWritesShareParentIntegration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, h, _ := integrationSetup(t)
		root.call("delegate", obj{"agent": "pi", "mode": "write", "task": "parent", "plan_ref": root.approved("plan")})
		root.tick()
		parent := assignedWriter(root, h.launches[0])
		first := parent.call("delegate", obj{"agent": "agy", "mode": "write", "task": "first child"})
		second := parent.call("delegate", obj{"queue": first["queue"], "task": "second child"})
		root.tick()
		child := assignedWriter(root, h.launches[1])
		child.call("complete", obj{"summary": "first ready"})
		restartManualWorker(t, root, &h.fakeHost, second["task"])
		if len(h.batches) != 0 || h.launches[2].Member != h.launches[1].Member {
			t.Fatal("child changed checkout or integrated without parent")
		}
		next := assignedWriter(root, h.launches[2])
		next.call("complete", obj{"summary": "second ready"})
		parent.call("complete", obj{"summary": "parent ready"})
		root.tick()
		if len(h.batches) != 1 || len(h.batches[0]) != 3 {
			t.Fatal("expected both children and their parent in one batch", h.batches)
		}
	})
}

func TestManualReadHandoffPreservesReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, h, _ := setup(t)
		first := root.call("delegate", obj{"agent": "agy", "task": "first", "review": true})
		root.tick()
		w := root.worker(h.launches[0])
		w.take()
		w.call("complete", obj{"summary": "review me"})
		second := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
		next := restartManualWorker(t, root, h, second["task"])
		next.take()
		if state := root.call("read", obj{"ref": first["task"]})["state"]; state != "review" {
			t.Fatalf("lost owner review: %v", state)
		}
		root.call("accept", obj{"task": first["task"]})
	})
}

func TestRefreshManualPredecessor(t *testing.T) {
	for _, variant := range []string{"queued", "review", "pending write", "paused", "claimed", "same task"} {
		t.Run(variant, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, h, _ := setup(t)
				input := root.call("delegate", obj{"agent": "pi", "task": "source"})
				root.tick()
				source := root.worker(h.launches[0])
				source.take()
				source.call("complete", obj{"summary": "initial"})
				request := obj{"agent": "agy", "review": variant == "review", "tasks": []obj{
					{"key": "first", "task": "use input", "depends_on": []any{input["task"]}},
				}}
				if variant == "pending write" {
					request["mode"], request["plan_ref"] = "write", root.approved("plan")
					// Keep integration pending until after refresh.
					root.call("delegate", obj{"queue": input["queue"], "task": "parallel read"})
				}
				first := root.call("delegate", request)
				root.tick()
				w := root.worker(h.launches[1])
				w.take()
				if variant == "pending write" {
					readFullPlan(w, first["plan_ref"])
				}
				w.call("complete", obj{"summary": "old result"})
				want := first["task"]
				if variant != "same task" {
					// Keep the successor ahead of the refreshed task on relaunch.
					second := root.call("delegate", obj{"queue": first["queue"], "plan_ref": first["plan_ref"], "tasks": []obj{
						{"key": "second", "task": "independent", "priority": 1},
					}})
					want = second["task"]
					root.tick()
					if variant == "pending write" && root.call("read", obj{"ref": first["task"]})["state"] != "pending_integration" {
						t.Fatal("write integrated before refresh")
					}
				}
				ref := root.call("publish", obj{"task": input["task"], "text": "updated"})["ref"]
				root.call("refresh", obj{"task": first["task"]})
				if variant == "paused" {
					root.call("pause", obj{"task": first["task"]})
				}
				if variant == "claimed" {
					msg := w.take()
					root.tick()
					time.Sleep(4 * time.Second)
					root.tick()
					if msg["task"] != want || len(h.launches) != 2 {
						t.Fatal("claimed successor was replaced", msg)
					}
					w.call("complete", obj{"delivery": msg["id"], "summary": "finished"})
					return
				}
				next := restartManualWorker(t, root, h, want)
				w.bad("receive", nil)
				msg := next.take()
				if msg["task"] != want {
					t.Fatal("wrong assignment", msg)
				}
				if variant == "same task" && msg["context"].([]any)[0].(obj)["ref"] != ref {
					t.Fatal("refreshed assignment used stale input", msg)
				}
			})
		})
	}
}

func TestRefreshOnAnotherWorkerDoesNotHoldManualHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, h, _ := setup(t)
		input := root.call("delegate", obj{"agent": "pi", "task": "source"})
		root.tick()
		source := root.worker(h.launches[0])
		source.take()
		source.call("complete", obj{"summary": "initial"})
		group := root.call("delegate", obj{"agent": "agy", "count": 2, "tasks": []obj{
			{"key": "first", "task": "use input", "depends_on": []any{input["task"]}},
		}})
		root.tick()
		w := root.worker(h.launches[1])
		first := w.take()["task"]
		w.call("complete", obj{"summary": "old result"})
		root.call("delegate", obj{"queue": group["queue"], "task": "independent"})
		root.tick()
		root.call("publish", obj{"task": input["task"], "text": "revision one"})
		root.call("refresh", obj{"task": first})
		root.tick()
		if len(h.launches) != 3 || h.launches[2].Member == h.launches[1].Member {
			t.Fatal("refreshed task did not move to a different worker")
		}
		other := root.worker(h.launches[2])
		if got := other.take(); got["task"] != first {
			t.Fatal("wrong task moved", got)
		}
		root.call("publish", obj{"task": input["task"], "text": "revision two"})
		second := root.call("read", obj{"ref": h.launches[1].Member})["active"]
		next := restartManualWorker(t, root, h, second)
		w.bad("receive", nil)
		if got := next.take(); got["text"] != "independent" {
			t.Fatal("lost queued assignment", got)
		}
		if got := other.take(); got["type"] != "context.updated" || got["task"] != first {
			t.Fatal("lost dependency change on the new worker", got)
		}
		if got := root.call("read", obj{"ref": first}); got["hold"] != true || got["worker"] != h.launches[2].Member {
			t.Fatal("lost hold on the new worker", got)
		}
	})
}

func TestRefreshManualSuccessor(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			root, h, _ := setup(t)
			input := root.call("delegate", obj{"agent": "pi", "task": "source"})
			first := root.call("delegate", obj{"agent": "agy", "task": "first"})
			root.tick()
			for _, l := range h.launches {
				w := root.worker(l)
				w.take()
				w.call("complete", obj{"summary": "initial"})
			}
			second := root.call("delegate", obj{"queue": first["queue"], "tasks": []obj{
				{"key": "second", "task": "use input", "depends_on": []any{input["task"]}},
			}})
			root.tick()
			w := root.worker(h.launches[1])
			if claimed {
				w.take()
			}
			ref := root.call("publish", obj{"task": input["task"], "text": "updated"})["ref"]
			root.call("refresh", obj{"task": second["task"]})
			if claimed {
				if got := w.take(); got["type"] != "message.send" || got["task"] != second["task"] {
					t.Fatal("missing context change notice", got)
				}
				return
			}
			next := restartManualWorker(t, root, h, second["task"])
			if got := next.take(); got["context"].([]any)[0].(obj)["ref"] != ref {
				t.Fatal("stale context", got)
			}
		})
	}
}

func TestManualQueueRestartsOnlyUnclaimedSuccessors(t *testing.T) {
	for _, variant := range []string{"queued", "offered", "taken", "held", "takeover", "note", "blocked", "cancelled", "cancel first"} {
		t.Run(variant, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, fake, _ := setup(t)
				h := &exitHost{fakeHost: fake}
				root.b.host = h
				first := root.call("delegate", obj{"agent": "agy", "task": "first"})
				root.tick()
				l := h.launches[0]
				worker := root.worker(l)
				worker.call("event", obj{"kind": "start", "session": "s", "turn": "one", "text": l.Prompt})
				worker.take()
				second := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
				if variant == "cancel first" {
					root.call("cancel", obj{"task": first["task"]})
				} else {
					worker.call("complete", obj{"summary": "first result"})
				}
				worker.call("event", obj{"kind": "stop", "session": "s", "turn": "one"})
				fake.dirty = variant == "blocked"
				root.tick()
				if len(h.launches) != 1 || len(h.closed) != 0 {
					t.Fatal("worker must have time to pick up a follow-up")
				}
				switch variant {
				case "cancelled":
					root.call("cancel", obj{"task": second["task"]})
				case "blocked":
					if got := root.call("read", obj{"ref": second["task"]}); got["state"] != "blocked" {
						t.Fatal(got)
					}
				case "offered":
					worker.call("next", nil)
				case "taken":
					worker.take()
				case "held":
					root.call("hold", obj{"agent": l.Member})
				case "takeover":
					worker.call("event", obj{"kind": "start", "session": "s", "turn": "human"})
					worker.call("event", obj{"kind": "stop", "session": "s", "turn": "human"})
				case "note":
					root.call("send", obj{"kind": "note", "to": l.Member, "text": "wait"})
				}
				time.Sleep(5 * time.Second)
				root.tick()
				root.tick()
				if variant == "cancelled" {
					if len(h.closed) != 1 || len(h.launches) != 1 {
						t.Fatal("cancelling an unoffered successor stranded the worker")
					}
					return
				}
				if variant != "queued" && variant != "cancel first" {
					if len(h.closed) != 0 || len(h.launches) != 1 {
						t.Fatal("protected worker was replaced")
					}
					return
				}
				if len(h.closed) != 1 || len(h.launches) != 2 {
					t.Fatalf("manual inbox stalled: closed=%v launches=%d", h.closed, len(h.launches))
				}
				worker.bad("receive", nil)
				next := root.worker(h.launches[1])
				if got := next.take(); got["task"] != second["task"] || got["text"] != "second" {
					t.Fatal("wrong assignment", got)
				}
				next.call("complete", obj{"summary": "second result"})
				want := 2
				if variant == "cancel first" {
					want = 1
				}
				if got := events(root.call("receive", nil)); len(got) != want || got[want-1].(obj)["text"] != "second result" {
					t.Fatal("duplicate or missing results", got)
				}
			})
		})
	}
}

func TestAutoExitClosesOnlyFinishedWorkerAndReopensQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, a, b, host := pair(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		first := h.launches[0]
		queue := root.call("read", obj{"ref": first.Member})["queue"]
		completeCodexTurn(a, first, "saved result")
		root.tick()
		if len(h.closed) != 0 {
			t.Fatal("closed before the result call could return")
		}
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 || h.closed[0] != "session:"+first.Team+"/block"+first.Member {
			t.Fatalf("closed %v, want only the completed worker", h.closed)
		}
		a.bad("read", obj{"ref": "self"})
		if got := root.take(); got["text"] != "saved result" || got["task_state"] != "done" {
			t.Fatal(got)
		}
		b.call("read", obj{"ref": "self"})
		root.call("delegate", obj{"queue": queue, "task": "follow up"})
		root.tick()
		if len(h.launches) != 3 || h.launches[2].Member != first.Member || h.launches[2].Token == first.Token {
			t.Fatal("queue did not start a fresh session")
		}
		if got := root.worker(h.launches[2]).take(); got["text"] != "follow up" {
			t.Fatal(got)
		}
	})
}

func TestAutoExitWaitsForReviewHoldAndQueuedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, host, _ := setup(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		first := root.call("delegate", obj{"agent": "pi", "task": "review", "review": true})
		root.tick()
		l := h.launches[0]
		w := root.worker(l)
		w.call("event", obj{"kind": "start", "session": "s", "text": l.Prompt})
		w.take()
		w.call("event", obj{"kind": "stop", "session": "s", "text": "submitted"})
		checkOpen := func() {
			t.Helper()
			root.tick()
			time.Sleep(5 * time.Second)
			root.tick()
			if len(h.closed) != 0 {
				t.Fatal("worker closed with unfinished work")
			}
		}
		checkOpen()
		w.call("hold", nil)
		root.call("accept", obj{"task": first["task"]})
		checkOpen()
		w.call("release", nil)
		root.call("send", obj{"to": l.Member, "text": "question"})
		checkOpen()
		w.take()
		root.call("delegate", obj{"queue": first["queue"], "task": "second"})
		checkOpen()
		second := w.take()
		w.call("complete", obj{"delivery": second["id"], "summary": "done"})
		root.tick()
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 {
			t.Fatalf("worker stayed open after final task: %v", h.closed)
		}
	})
}

func TestCancelRefreshedClaudeFollowUp(t *testing.T) {
	for _, end := range []string{"confirmed", "unconfirmed", "unconfirmed after reassignment"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, worker, first := completeFirstClaudeDelivery(t)
				second := root.call("delegate", obj{"queue": first["queue"], "tasks": []obj{
					{"key": "second", "task": "use input", "depends_on": []any{first["task"]}},
				}})
				root.tick()
				prompt := worker.call("next", nil)["prompt"]
				worker.call("event", obj{"kind": "start", "session": handoffThread, "turn": "second", "text": prompt})
				id := worker.take()["id"]
				worker.call("complete", obj{"summary": "old result", "delivery": id})
				stop := obj{"kind": "stop", "session": handoffThread}
				if end == "confirmed" {
					stop["turn"] = "second"
				}
				worker.call("event", stop)
				root.call("publish", obj{"task": first["task"], "text": "updated"})
				root.call("refresh", obj{"task": second["task"]})
				if end == "unconfirmed after reassignment" {
					time.Sleep(4 * time.Second)
					root.tick()
					if got := root.call("read", obj{"ref": second["task"]}); got["state"] != "assigned" || got["message"] == id {
						t.Fatal("expected a new delivery on the same worker", got)
					}
				}
				root.call("cancel", obj{"task": second["task"]})
				root.tick()
				time.Sleep(2 * time.Second)
				root.tick()
				worker.call("read", obj{"ref": "self"})
				time.Sleep(2 * time.Second)
				root.tick()
				if end == "confirmed" {
					worker.bad("read", obj{"ref": "self"})
					return
				}
				time.Sleep(4 * time.Second)
				root.tick()
				worker.call("read", obj{"ref": "self"})
			})
		})
	}
}

func TestCancelledWorkerKeepsUnconfirmedNativeTurn(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		t.Run(provider, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, h, _ := setup(t)
				job := root.call("delegate", obj{"agent": provider, "task": "first"})
				root.tick()
				w := root.worker(h.launches[0])
				prompt := h.launches[0].Prompt
				if provider == "claude" {
					w.call("event", obj{"kind": "start", "session": "main", "text": prompt})
					w.take()
					w.call("event", obj{"kind": "stop", "session": "main", "text": "first"})
					job = root.call("delegate", obj{"queue": job["queue"], "task": "second"})
					root.tick()
					prompt = w.call("next", nil)["prompt"].(string)
				}
				w.call("event", obj{"kind": "start", "session": "main", "text": prompt})
				w.take()
				root.call("cancel", obj{"task": job["task"]})
				if got := w.take(); got["type"] != "task.cancel" {
					t.Fatal(got)
				}
				w.call("event", obj{"kind": "stop", "session": "main"})
				for range 3 {
					root.tick()
					time.Sleep(4 * time.Second)
				}
				if _, err := w.run("read", obj{"ref": "self"}); err != nil {
					t.Fatalf("turnless stop closed a protected native worker: %v", err)
				}
			})
		})
	}
}

func TestCancelledManualWorkerWithMissingTurnID(t *testing.T) {
	for _, tc := range []struct{ provider, start, end string }{
		{"claude", "", ""},
		{"agy", "", "recorded"},
		{"agy", "recorded", ""},
	} {
		for _, end := range []string{"stop", "interrupt"} {
			t.Run(tc.provider+"/"+tc.start+"-"+tc.end+"/"+end, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					root, h, _ := setup(t)
					first := root.call("delegate", obj{"agent": tc.provider, "task": "cancel me"})
					root.tick()
					l := h.launches[0]
					w := root.worker(l)
					w.call("event", obj{"kind": "start", "session": "main", "turn": tc.start, "text": l.Prompt})
					w.take()
					root.call("cancel", obj{"task": first["task"]})
					w.call("event", obj{"kind": end, "session": "other", "turn": tc.end})
					root.tick()
					time.Sleep(4 * time.Second)
					root.tick()
					w.call("event", obj{"kind": end, "session": "main", "turn": tc.end})
					next := root.call("delegate", obj{"queue": first["queue"], "task": "continue"})
					replacement := restartManualWorker(t, root, h, next["task"])
					if got := replacement.take(); got["task"] != next["task"] {
						t.Fatal("cancel leaked to new worker", got)
					}
				})
			})
		}
	}
}

func TestCancelledWorkerRetiresOnlyAfterMatchingEnd(t *testing.T) {
	for _, end := range []string{"stop", "interrupt"} {
		t.Run(end, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, fake, _ := setup(t)
				h := &exitHost{fakeHost: fake}
				root.b.host = h
				root.call("delegate", obj{"agent": "agy", "task": "check"})
				root.tick()
				l := h.launches[0]
				w := root.worker(l)
				w.call("event", obj{"kind": "start", "text": l.Prompt, "turn": "running"})
				w.take()
				root.call("cancel", obj{"task": l.Task})
				w.call("event", obj{"kind": end, "turn": "old"})
				root.tick()
				time.Sleep(5 * time.Second)
				root.tick()
				if len(h.closed) != 0 {
					t.Fatal("stopped a running worker")
				}
				w.call("event", obj{"kind": end, "turn": "running", "text": "obsolete"})
				root.tick()
				time.Sleep(5 * time.Second)
				root.tick()
				if len(h.closed) != 1 || len(events(root.call("receive", nil))) != 0 {
					t.Fatal("cancelled turn leaked a result or retained its pane")
				}
			})
		})
	}
}

func TestAutoExitHonorsTakeoverOnlyForMatchingTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, a, b, host := pair(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		for i, w := range []client{a, b} {
			w.call("event", obj{"kind": "start", "turn": "current", "text": h.launches[i].Prompt})
			w.call("event", obj{"kind": "stop", "turn": "current", "text": "done"})
		}
		root.tick()
		a.call("event", obj{"kind": "takeover", "turn": "current"})
		b.call("event", obj{"kind": "takeover", "turn": "previous"})
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 || h.closed[0] != "session:"+h.launches[1].Team+"/block"+h.launches[1].Member {
			t.Fatalf("unexpected worker closures: %v", h.closed)
		}
	})
}

func TestAutoExitRetriesOnlyTheRetiredBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, host, _ := setup(t)
		h := &exitHost{fakeHost: host, err: errTest("Rex unavailable")}
		root.b.host = h
		root.call("delegate", obj{"agent": "agy", "task": "inspect"})
		root.tick()
		l := h.launches[0]
		w := root.worker(l)
		w.call("event", obj{"kind": "start", "text": l.Prompt})
		w.take()
		w.call("event", obj{"kind": "stop", "text": "done"})
		root.tick()
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 || len(h.cleaned) != 0 {
			t.Fatal("no attempt to close the worker")
		}
		w.bad("receive", nil)
		h.err = nil
		h.cleanupErr = errTest("Rex unavailable")
		time.Sleep(20 * time.Second)
		root.tick()
		root.tick()
		if len(h.closed) != 2 || h.closed[0] != h.closed[1] {
			t.Fatalf("unexpected close attempts: %v", h.closed)
		}
		if len(h.cleaned) != 1 {
			t.Fatalf("expected one cleanup attempt after pane closure: %v", h.cleaned)
		}
		h.cleanupErr = nil
		time.Sleep(20 * time.Second)
		root.tick()
		root.tick()
		if len(h.cleaned) != 2 || len(h.closed) != 2 {
			t.Fatalf("expected only session cleanup to retry: %+v", h)
		}
	})
}

func TestAutoExitRestartsGraceAfterFollowUpAndPreservesManualSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root, a, b, host := pair(t)
		h := &exitHost{fakeHost: host}
		root.b.host = h
		completeCodexTurn(a, h.launches[0], "saved")
		completeCodexTurn(b, h.launches[1], "saved")
		root.tick()
		b.call("event", obj{"kind": "start", "session": h.launches[1].Member, "turn": "manual"})
		b.call("event", obj{"kind": "stop", "session": h.launches[1].Member, "turn": "manual", "text": "manual answer"})
		root.call("send", obj{"to": h.launches[0].Member, "text": "clarify"})
		prompt := a.call("next", nil)["prompt"]
		a.call("event", obj{"kind": "start", "session": h.launches[0].Member, "turn": "question", "text": prompt})
		a.take()
		time.Sleep(5 * time.Second)
		root.tick()
		a.call("event", obj{"kind": "stop", "session": h.launches[0].Member, "turn": "question", "text": "answer"})
		root.tick()
		if len(h.closed) != 0 {
			t.Fatal("closed during a manual session or while the follow-up hook was returning")
		}
		time.Sleep(5 * time.Second)
		root.tick()
		if len(h.closed) != 1 || h.closed[0] != "session:"+h.launches[0].Team+"/block"+h.launches[0].Member {
			t.Fatalf("expected only the automatic session to close: %v", h.closed)
		}
	})
}
