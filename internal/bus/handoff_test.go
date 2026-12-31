package bus

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const handoffThread = "11111111-2222-3333-4444-555555555555"

type codexQueueHost struct {
	*fakeHost
	prompts []string
}

func (h *codexQueueHost) Wake(_ context.Context, _, _, prompt string) error {
	h.prompts = append(h.prompts, prompt)
	return nil
}

func queuedCodex(t *testing.T) (client, client, *codexQueueHost, obj) {
	t.Helper()
	root, host, _ := setup(t)
	wake := &codexQueueHost{fakeHost: host}
	root.b.host = wake
	job := root.call("delegate", obj{"agent": "codex", "task": "first"})
	root.tick()
	w := root.worker(host.launches[0])
	w.call("event", obj{"kind": "start", "session": handoffThread, "turn": "old", "text": host.launches[0].Prompt})
	w.take()
	w.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "old", "text": "first result"})
	root.take()
	next := root.call("delegate", obj{"queue": job["queue"], "task": "second"})
	root.tick()
	if len(wake.prompts) != 1 {
		t.Fatalf("expected one queued prompt, got %d", len(wake.prompts))
	}
	return root, w, wake, next
}

func TestLateCompletionWithdrawsPendingBlock(t *testing.T) {
	root, h, _ := setup(t)
	root.call("delegate", obj{"agent": "pi", "task": "check"})
	root.tick()
	w := root.worker(h.launches[0])
	w.call("event", obj{"kind": "start", "text": h.launches[0].Prompt, "turn": "one"})
	delivery := w.take()
	if got := w.call("event", obj{"kind": "stop", "turn": "one"}); got["status"] != "awaiting_result" {
		t.Fatal(got)
	}
	w.call("complete", obj{"delivery": delivery["id"], "summary": "recovered"})
	if got := events(root.call("receive", nil)); len(got) != 1 || got[0].(obj)["type"] != "task.result" {
		t.Fatal(got)
	}
}

func TestCodexWakeFailureNotifiesOwnerAndAllowsRecovery(t *testing.T) {
	for _, recovery := range []string{"late receipt", "retry"} {
		t.Run(recovery, func(t *testing.T) {
			root, h, _ := setup(t)
			first := root.call("delegate", obj{"agent": "codex", "task": "first"})
			root.tick()
			w := root.worker(h.launches[0])
			w.take()
			completeCodexTurn(w, h.launches[0], "first")
			root.take()
			next := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
			root.tick() // fakeHost cannot queue a Codex prompt.
			root.tick()
			ref := obj{"ref": next["task"]}
			before := root.call("read", ref)
			if before["delivery"] != "uncertain" || before["state"] != "awaiting_result" {
				t.Fatal("owner cannot recover a failed wake", before)
			}
			if recovery == "retry" {
				if got := root.take(); got["type"] != "task.blocked" || got["task"] != next["task"] {
					t.Fatal(got)
				}
				root.b.host = &codexQueueHost{fakeHost: h}
				root.call("retry", obj{"task": next["task"]})
				root.tick()
				w.bad("complete", obj{"delivery": before["message"], "summary": "obsolete"})
			}
			delivery := w.take()
			if (delivery["id"] == before["message"]) != (recovery == "late receipt") {
				t.Fatal("incorrect recovery delivery")
			}
			w.call("complete", obj{"delivery": delivery["id"], "summary": "recovered"})
			if got := root.take(); got["type"] != "task.result" || got["text"] != "recovered" {
				t.Fatal("stale alert or missing result", got)
			}
		})
	}
}

func TestCodexQueuedDeliveryRejectsOldTurn(t *testing.T) {
	root, w, wake, next := queuedCodex(t)
	old := obj{"kind": "interrupt", "session": handoffThread, "turn": "old"}
	w.call("event", old)
	if got := root.call("read", obj{"ref": next["task"]}); got["state"] != "assigned" {
		t.Fatalf("old interrupt affected next assignment: %v", got)
	}
	w.call("event", obj{"kind": "start", "session": handoffThread, "turn": "new", "text": wake.prompts[0]})
	w.take()
	w.call("event", obj{"kind": "start", "session": handoffThread, "turn": "old", "text": wake.launches[0].Prompt})
	w.call("event", old)
	w.call("event", obj{"kind": "stop", "session": handoffThread, "text": "missing turn"})
	w.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "new", "text": "second result"})
	if got := root.take(); got["text"] != "second result" || got["task"] != next["task"] {
		t.Fatal(got)
	}
}

func TestCodexMissedQueuedPromptCannotReusePreviousTurn(t *testing.T) {
	for _, kind := range []string{"stop", "interrupt"} {
		t.Run(kind, func(t *testing.T) {
			root, w, wake, second := queuedCodex(t)
			w.r.CodexThread = handoffThread
			next := w.take()
			stale := obj{"kind": kind, "session": handoffThread, "turn": "old", "text": "one"}
			w.call("event", stale)
			if got := root.call("read", obj{"ref": second["task"]}); got["state"] != "running" {
				t.Fatalf("stale callback affected acknowledged assignment: %v", got)
			}
			w.call("complete", obj{"delivery": next["id"], "summary": "two"})
			w.call("event", stale)
			root.call("delegate", obj{"queue": second["queue"], "task": "three"})
			root.tick()
			if len(wake.prompts) != 1 {
				t.Fatal("old turn released a worker still finishing the second assignment")
			}
			w.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "new", "text": "two"})
			root.tick()
			if len(wake.prompts) != 2 {
				t.Fatal("worker unavailable after second turn ended")
			}
		})
	}
}

func TestCodexReceiveMustMatchBoundThread(t *testing.T) {
	root, w, wake, _ := queuedCodex(t)
	w.call("event", obj{"kind": "start", "session": handoffThread, "turn": "new", "text": wake.prompts[0]})
	w.r.CodexThread = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	w.bad("receive", nil)
	w.r.CodexThread = handoffThread
	w.take()
	w.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "new", "text": "two"})
	if result := root.take(); result["text"] != "two" {
		t.Fatal(result)
	}
}

func TestCodexUncorrelatedStopAllowsRetry(t *testing.T) {
	root, w, wake, second := queuedCodex(t)
	w.r.CodexThread = handoffThread
	delivery := w.take()
	w.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "new", "text": "unverified"})
	if state := root.call("read", obj{"ref": second["task"]})["state"]; state != "awaiting_result" {
		t.Fatalf("parent cannot retry an uncorrelated Stop in state %v", state)
	}
	if event := root.take(); event["type"] != "task.blocked" {
		t.Fatal(event)
	}
	root.call("retry", obj{"task": second["task"]})
	root.tick()
	if len(wake.prompts) != 2 {
		t.Fatal("retry did not wake the worker")
	}
	retry := w.take()
	if retry["execution"] != delivery["execution"] || retry["id"] == delivery["id"] {
		t.Fatal(retry)
	}
	for _, turn := range []string{"old", "new"} {
		w.call("event", obj{"kind": "stop", "session": handoffThread, "turn": turn, "text": "obsolete"})
	}
	if state := root.call("read", obj{"ref": second["task"]})["state"]; state != "running" {
		t.Fatalf("a repeated Stop changed retry to %v", state)
	}
	w.call("complete", obj{"delivery": retry["id"], "summary": "verified"})
	if result := root.take(); result["text"] != "verified" {
		t.Fatal(result)
	}
}

func TestUnboundManualTurnCannotClaimWorkerExit(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			root, host, _ := setup(t)
			first := root.call("delegate", obj{"agent": provider, "task": "inspect"})
			root.tick()
			w := root.worker(host.launches[0])
			w.take()
			w.call("complete", obj{"summary": "ready"})
			w.call("event", obj{"kind": "start", "session": "other", "text": "manual"})
			w.call("event", obj{"kind": "exit", "session": "other"})
			w.call("read", obj{"ref": "self"})
			next := root.call("delegate", obj{"queue": first["queue"], "task": "next"})
			root.tick()
			if state := root.call("read", obj{"ref": next["task"]})["state"]; state != "assigned" {
				t.Fatalf("unbound session left worker busy: %v", state)
			}
		})
	}
}

func TestNativeCompleteWithoutHookOrEnvironmentKeepsIdentity(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, host, _ := setup(t)
				terminal := &exitHost{fakeHost: host}
				root.b.host = terminal
				first := root.call("delegate", obj{"agent": provider, "task": "inspect"})
				root.tick()
				w := root.worker(host.launches[0])
				w.take()
				w.call("complete", obj{"summary": "verified"})
				root.tick()
				time.Sleep(4 * time.Second)
				root.tick()
				if len(terminal.closed) > 0 {
					t.Fatal("retired a worker without any evidence that its turn ended")
				}
				// Queuing a follow-up task on the same queue must NOT bypass the
				// native end guard or close/revoke the pane past the 3s grace window.
				next := root.call("delegate", obj{"queue": first["queue"], "task": "follow up"})
				root.tick()
				time.Sleep(4 * time.Second)
				root.tick()
				if len(terminal.closed) > 0 {
					t.Fatalf("closed %s pane with queued successor without turn-end evidence: %v", provider, terminal.closed)
				}
				w.call("read", obj{"ref": "self"})
				if ev := w.take(); ev["task"] != next["task"] {
					t.Fatalf("expected queued successor %s, got %+v", next["task"], ev)
				}
				w.call("event", obj{"kind": "stop", "session": "unidentified", "turn": "late", "text": "final"})
				w.call("offline", nil)
				w.bad("read", obj{"ref": "self"})
			})
		})
	}
}

func TestCodexMissedPromptReportsInterruption(t *testing.T) {
	root, w, _, second := queuedCodex(t)
	w.take()
	w.call("event", obj{"kind": "interrupt", "session": handoffThread, "turn": "second"})
	if notice := root.take(); notice["task"] != second["task"] || !strings.Contains(notice["text"].(string), "interrupt") {
		t.Fatal(notice)
	}
	root.call("retry", obj{"task": second["task"]})
	root.tick()
	if retry := w.take(); retry["task"] != second["task"] {
		t.Fatal(retry)
	}
}

func TestReusedCodexRequiresTurnBeforeNextWake(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		t.Run(when, func(t *testing.T) {
			root, w, wake, second := queuedCodex(t)
			w.r.CodexThread = handoffThread
			id := w.take()["id"]
			third := root.call("delegate", obj{"queue": second["queue"], "task": "third"})
			stale := obj{"kind": "stop", "session": handoffThread, "text": "stale"}
			if when == "before" {
				w.call("event", stale)
				w.call("event", obj{"kind": "interrupt", "session": handoffThread})
				if notices := events(root.call("receive", nil)); len(notices) != 0 {
					t.Fatalf("a turnless callback reported a blocker: %v", notices)
				}
			}
			w.call("complete", obj{"delivery": id, "summary": "second"})
			if when == "after" {
				w.call("event", stale)
			}
			root.tick()
			if len(wake.prompts) != 1 || root.call("read", obj{"ref": third["task"]})["state"] != "waiting" {
				t.Fatal("a turnless callback dispatched the third assignment")
			}
			w.call("event", obj{"kind": "stop", "session": handoffThread, "turn": "second"})
			root.tick()
			if len(wake.prompts) != 2 || w.take()["task"] != third["task"] {
				t.Fatal("the actual Stop did not release the queue")
			}
		})
	}
}

func TestTurnlessReusedWorkerKeepsPaneAfterAmbiguousStop(t *testing.T) {
	for _, timing := range []string{"before", "after"} {
		t.Run(timing, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, h, _ := setup(t)
				terminal := &exitHost{fakeHost: h}
				root.b.host = terminal
				first := root.call("delegate", obj{"agent": "claude", "task": "first"})
				root.tick()
				w := root.worker(h.launches[0])
				w.call("event", obj{"kind": "start", "session": "main", "text": h.launches[0].Prompt})
				w.take()
				stop := obj{"kind": "stop", "session": "main", "text": "first"}
				w.call("event", stop)
				root.take()
				root.call("delegate", obj{"queue": first["queue"], "task": "second"})
				root.tick()
				w.call("event", obj{"kind": "start", "session": "main", "text": w.call("next", nil)["prompt"]})
				id := w.take()["id"]
				if timing == "before" {
					w.call("event", stop)
				}
				w.call("complete", obj{"delivery": id, "summary": "second"})
				if timing == "after" {
					w.call("event", stop)
				}
				root.tick()
				time.Sleep(4 * time.Second)
				root.tick()
				if len(terminal.closed) != 0 {
					t.Fatal("duplicate Stop caused premature retirement")
				}
				w.call("event", obj{"kind": "stop", "session": "main", "text": "second"})
				w.call("offline", nil)
				w.bad("read", obj{"ref": "self"})
			})
		})
	}
}

func TestNativeReceiveRecoversMissedPrompt(t *testing.T) {
	for _, tc := range []struct{ provider, report string }{
		{"codex", "automatic"}, {"codex", "explicit"},
		{"claude", "automatic"}, {"claude", "explicit"},
	} {
		t.Run(tc.provider+"/"+tc.report, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root, host, _ := setup(t)
				terminal := &exitHost{fakeHost: host}
				root.b.host = terminal
				root.call("delegate", obj{"agent": tc.provider, "task": "first"})
				root.tick()
				w := root.worker(host.launches[0])
				if tc.provider == "codex" {
					w.r.CodexThread = handoffThread
				} else {
					w.r.ClaudeSession = handoffThread
				}
				w.take()
				w.call("event", obj{"kind": "stop", "session": "other", "text": "unrelated"})
				want := "final answer"
				if tc.report == "explicit" {
					want = "verified"
					w.call("complete", obj{"summary": want})
					root.tick()
					time.Sleep(4 * time.Second)
					root.tick()
					if len(terminal.closed) != 0 {
						t.Fatal("closed worker before its Stop hook")
					}
				}
				stop := obj{"kind": "stop", "session": handoffThread, "turn": "t", "text": "final answer"}
				w.call("event", stop)
				w.call("event", stop)
				if result := root.take(); result["text"] != want {
					t.Fatal(result)
				}
				if len(events(root.call("receive", nil))) != 0 {
					t.Fatal("duplicate result")
				}
				root.tick()
				time.Sleep(4 * time.Second)
				root.tick()
				if len(terminal.closed) != 1 {
					t.Fatal("worker not retired after Stop")
				}
			})
		})
	}
}

func TestWorkerReportRequiresCurrentDeliveryOnReuse(t *testing.T) {
	for _, method := range []string{"complete", "block", "fail"} {
		t.Run(method, func(t *testing.T) {
			root, h, _ := setup(t)
			first := root.call("delegate", obj{"agent": "pi", "task": "first"})
			root.tick()
			w := root.worker(h.launches[0])
			previous := w.take()
			w.call("complete", obj{"summary": "first result"})
			root.take()
			second := root.call("delegate", obj{"queue": first["queue"], "task": "second"})
			root.tick()
			current := w.take()
			params := obj{"text": "problem"}
			if method == "complete" {
				params = obj{"summary": "result"}
			}
			for _, id := range []any{nil, previous["id"]} {
				if id != nil {
					params["delivery"] = id
				}
				if _, err := w.run(method, params); err == nil || !strings.Contains(err.Error(), "delivery") {
					t.Fatalf("accepted or misdiagnosed stale %s: %v", method, err)
				}
			}
			if got := root.call("read", obj{"ref": second["task"]}); got["state"] != "running" {
				t.Fatal(got)
			}
			params["delivery"] = current["id"]
			w.call(method, params)
			want := map[string]string{"complete": "task.result", "block": "task.blocked", "fail": "task.failed"}
			if got := root.take(); got["task"] != second["task"] || got["type"] != want[method] {
				t.Fatal(got)
			}
		})
	}
}

func TestPreparedReportAlreadyIdentifiesDelivery(t *testing.T) {
	root, h, _ := setup(t)
	job := root.call("delegate", obj{"agent": "pi", "task": "first"})
	root.tick()
	w := root.worker(h.launches[0])
	first := w.take()
	w.call("complete", obj{"summary": "first"})
	root.take()
	root.call("delegate", obj{"queue": job["queue"], "task": "second"})
	root.tick()
	w.take()
	draft := w.call("result.prepare", nil)
	if err := os.WriteFile(draft["path"].(string), []byte("second report"), 0600); err != nil {
		t.Fatal(err)
	}
	w.bad("complete", obj{"summary": "mismatch", "result_ref": draft["result_ref"], "delivery": first["id"]})
	w.call("complete", obj{"summary": "second", "result_ref": draft["result_ref"]})
	root.take()
	root.call("send", obj{"to": job["agent"], "text": "details?"})
	w.call("next", nil)
	q := w.take()
	w.bad("complete", obj{"summary": "unrelated", "result_ref": draft["result_ref"]})
	w.call("complete", obj{"summary": "answer", "delivery": q["id"]})
	if got := root.take(); got["text"] != "answer" {
		t.Fatal(got)
	}
}
