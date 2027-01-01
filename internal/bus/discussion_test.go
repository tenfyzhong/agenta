package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type discussionHost struct {
	fakeHost
	wakes  []string
	closed []string
}

func (h *discussionHost) Wake(_ context.Context, provider, session, prompt string) error {
	h.wakes = append(h.wakes, provider+":"+session+":"+prompt)
	return nil
}

func (h *discussionHost) CloseWorker(_ context.Context, _, block string) error {
	h.closed = append(h.closed, block)
	return nil
}

func setupDiscussion(t *testing.T) (client, *discussionHost, string) {
	t.Helper()
	d := t.TempDir()
	path := filepath.Join(d, "state.db")
	h := &discussionHost{}
	b, err := Open(path, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return client{t, b, Request{Root: "s1", Directory: d, MainAgent: "codex", MainSession: "thread-root"}}, h, path
}

func requireStanceError(t *testing.T, w client, params obj) {
	t.Helper()
	_, err := w.run("complete", params)
	if err == nil {
		t.Fatal("expected stance_required error")
	}
	var problem *callProblem
	if !errors.As(err, &problem) || problem.Code != "stance_required" {
		t.Fatalf("want stance_required, got %v", err)
	}
}

func (r client) draftPlanOnly() string {
	r.t.Helper()
	draft := r.call("plan.prepare", obj{"title": "Cache Invalidation"})
	dir := draft["directory"].(string)
	for name, text := range map[string]string{
		"plan.md":                      "# Cache Invalidation Plan\nUse versioned keys.",
		"sources/request.md":           "Avoid stale reads after writes.",
		"sources/reference/details.md": "Full architecture notes.",
		"tasks/cache.md":               "---\nkey: cache\ntitle: Update Cache\nchecks:\n  - id: C1\n    source: request\n    requirement: Avoid stale reads\n    acceptance: Test read after write\n---\nImplement versioned keys.\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			r.t.Fatal(err)
		}
	}
	created := r.call("plan.create", obj{"draft_id": draft["draft_id"]})
	return created["plan_ref"].(string)
}

func confirmAllRequired(w client, ev obj) []obj {
	w.t.Helper()
	raw, ok := ev["required"].([]any)
	if !ok {
		return nil
	}
	docs := make([]obj, 0, len(raw))
	for _, item := range raw {
		doc := item.(obj)
		docs = append(docs, doc)
		w.call("plan.confirm", obj{"ref": doc["ref"], "digest": doc["digest"]})
	}
	return docs
}

func TestDiscussionValidation(t *testing.T) {
	r, _, _ := setupDiscussion(t)
	// Too few participants (0).
	r.bad("discuss.start", obj{
		"title":        "Too Small",
		"topic":        "Discuss caching",
		"participants": []obj{},
	})
	// Duplicate participant keys.
	r.bad("discuss.start", obj{
		"title": "Dup Keys",
		"topic": "Discuss caching",
		"participants": []obj{
			{"key": "arch", "agent": "codex"},
			{"key": "arch", "agent": "pi"},
		},
	})
	// Write mode rejected.
	r.bad("discuss.start", obj{
		"title": "No Writes",
		"topic": "Discuss caching",
		"participants": []obj{
			{"key": "arch", "agent": "codex", "mode": "write"},
			{"key": "backend", "agent": "pi"},
		},
	})
	// Open topic requires max_rounds >= 2 and nonempty topic.
	r.bad("discuss.start", obj{
		"title":      "One Round Open",
		"topic":      "Discuss caching",
		"max_rounds": 1,
		"participants": []obj{
			{"key": "arch", "agent": "codex"},
			{"key": "backend", "agent": "pi"},
		},
	})
	r.bad("discuss.start", obj{
		"title": "Missing Topic",
		"participants": []obj{
			{"key": "arch", "agent": "codex"},
			{"key": "backend", "agent": "pi"},
		},
	})
	// Invalid mode.
	r.bad("discuss.start", obj{
		"title": "Bad Mode",
		"topic": "Discuss caching",
		"mode":  "freeform",
		"participants": []obj{
			{"key": "arch", "agent": "codex"},
			{"key": "backend", "agent": "pi"},
		},
	})
	// Exceeds 6-worker limit.
	r.bad("discuss.start", obj{
		"title": "Too Many",
		"topic": "Discuss caching",
		"participants": []obj{
			{"key": "p1", "agent": "codex"},
			{"key": "p2", "agent": "codex"},
			{"key": "p3", "agent": "codex"},
			{"key": "p4", "agent": "codex"},
			{"key": "p5", "agent": "codex"},
			{"key": "p6", "agent": "codex"},
			{"key": "p7", "agent": "codex"},
		},
	})
}

func TestDiscussionParallelConvergesAndWakesRoot(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"team_title": "Cache Design Debate",
		"title":      "Cache Invalidation Debate",
		"topic":      "Should we use write-through or event-driven invalidation?",
		"max_rounds": 3,
		"participants": []obj{
			{"key": "arch", "agent": "pi", "focus": "System simplicity"},
			{"key": "backend", "agent": "pi", "focus": "Consistency and failure modes"},
		},
	})
	discID := started["discussion"].(string)
	if !strings.HasPrefix(discID, "dc") {
		t.Fatalf("unexpected discussion ID: %s", discID)
	}
	if started["state"] != "running" || started["mode"] != "parallel" {
		t.Fatalf("unexpected start receipt: %+v", started)
	}
	if !strings.HasPrefix(started["watch_command"].(string), "agenta wait --team ") {
		t.Fatalf("missing watch_command: %+v", started)
	}

	r.tick()
	if len(h.launches) != 2 {
		t.Fatalf("want 2 parallel launches, got %d", len(h.launches))
	}
	workers := map[string]client{}
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		meta := ev["discussion"].(obj)
		pKey := meta["participant"].(string)
		workers[pKey] = w
		if ev["plan_read_required"] != true {
			t.Fatalf("expected required read for %s: %+v", pKey, ev)
		}
		// Cannot complete before reading topic.md.
		requireUnreadPlan(t, w, ev["id"])
		// Cannot complete via worker without stance.
		confirmAllRequired(w, ev)
		requireStanceError(t, w, obj{"delivery": ev["id"], "summary": "My proposal"})
		// Worker cannot start nested discussion.
		w.bad("discuss.start", obj{
			"title": "Nested",
			"topic": "Nested topic",
			"participants": []obj{
				{"key": "x", "agent": "pi"},
				{"key": "y", "agent": "pi"},
			},
		})
		// Submit Round 1 with result.prepare for detailed argument.
		draft := w.call("result.prepare", nil)
		body := "## Position by " + pKey + "\nWrite-through for hot keys, async for cold keys."
		if err := os.WriteFile(draft["path"].(string), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		stance := "propose"
		if pKey == "backend" {
			stance = "concerns"
		}
		w.call("complete", obj{
			"delivery":   ev["id"],
			"summary":    pKey + " round 1 position",
			"result_ref": draft["result_ref"],
			"stance":     stance,
		})
	}

	// Root should NOT be spammed with intermediate turn events.
	if evs := events(r.call("receive", nil)); len(evs) != 0 {
		t.Fatalf("unexpected intermediate root events: %+v", evs)
	}

	// Round 2 should already be queued automatically.
	info := r.call("read", obj{"ref": discID})
	if int(info["round"].(float64)) != 2 || info["state"] != "running" {
		t.Fatalf("expected round 2 running, got %+v", info)
	}

	// Persistent workers stay online across rounds; tick assigns Round 2 to same workers.
	r.tick()
	if len(h.launches) != 2 {
		t.Fatalf("expected session reuse for pi workers, launches=%d", len(h.launches))
	}
	if len(h.closed) != 0 {
		t.Fatalf("workers should not close while discussion running: %v", h.closed)
	}

	// Deliver Round 2 via `next` (matching pi extension).
	for _, pKey := range []string{"arch", "backend"} {
		w := workers[pKey]
		nxt := w.call("next", nil)
		if nxt["prompt"] == "" {
			t.Fatalf("expected Round 2 prompt for %s", pKey)
		}
		ev := w.take()
		// Propose is invalid in Round 2.
		docs := confirmAllRequired(w, ev)
		// Should include topic.md + round-1.md.
		if len(docs) != 2 {
			t.Fatalf("expected 2 required docs in round 2, got %+v", docs)
		}
		// Verify round-1.md contains both peers' full arguments.
		round1Text := readFullPlan(w, docs[1]["ref"])
		if !strings.Contains(round1Text, "Position by arch") || !strings.Contains(round1Text, "Position by backend") {
			t.Fatalf("round-1.md missing peer content: %s", round1Text)
		}
		requireStanceError(t, w, obj{"delivery": ev["id"], "summary": "still proposing", "stance": "propose"})
		w.call("complete", obj{
			"delivery": ev["id"],
			"summary":  pKey + " agrees with hybrid cache invalidation",
			"stance":   "agree",
		})
	}

	// Discussion should now be converged and root gets ONE milestone event.
	info = r.call("read", obj{"ref": discID})
	if info["state"] != "converged" || info["summary_ref"] == "" {
		t.Fatalf("expected converged with summary_ref, got %+v", info)
	}
	rootEvents := events(r.call("receive", nil))
	if len(rootEvents) != 1 || rootEvents[0].(obj)["type"] != "discussion.converged" {
		t.Fatalf("want single discussion.converged event, got %+v", rootEvents)
	}
	fullSummary := r.call("read", obj{"ref": discID, "view": "full"})
	if !strings.Contains(fullSummary["text"].(string), "converged") {
		t.Fatalf("summary text missing converged state: %+v", fullSummary)
	}
	// List discussions works.
	listed := r.call("discuss.list", nil)
	if len(listed["discussions"].([]any)) != 1 {
		t.Fatalf("unexpected discuss.list: %+v", listed)
	}
	// Team read exposes discussions.
	teamInfo := r.call("read", obj{"ref": "team"})
	if len(teamInfo["discussions"].([]any)) != 1 {
		t.Fatalf("team read missing discussions: %+v", teamInfo)
	}
}

func TestDiscussionOpenTopicDoesNotConvergeInRound1(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Open Topic Agree R1",
		"topic":      "Propose API pagination format.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "Cursor pagination", "stance": "agree"})
	}
	info := r.call("read", obj{"ref": discID})
	if info["state"] != "running" || int(info["round"].(float64)) != 2 {
		t.Fatalf("open topic must NOT converge in round 1: %+v", info)
	}
}

func TestDiscussionWithDraftPlanConvergesInRound1(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	planRef := r.draftPlanOnly()
	started := r.call("discuss.start", obj{
		"title":      "Review Cache Plan",
		"plan_ref":   planRef,
		"max_rounds": 1,
		"participants": []obj{
			{"key": "arch", "agent": "pi"},
			{"key": "sec", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		// Must include plan.md, global source request.md, and topic.md; reference/tasks in references.
		docs := confirmAllRequired(w, ev)
		if len(docs) < 3 {
			t.Fatalf("expected plan + source + topic in required, got %+v", docs)
		}
		if refs, ok := ev["references"].(obj); !ok || refs["details"] == nil {
			t.Fatalf("expected optional reference source in references: %+v", ev)
		}
		w.call("complete", obj{"delivery": ev["id"], "summary": "Draft looks solid", "stance": "agree"})
	}
	info := r.call("read", obj{"ref": discID})
	if info["state"] != "converged" || info["plan_ref"] != planRef {
		t.Fatalf("plan-backed discussion should converge in round 1: %+v", info)
	}
}

func TestDiscussionSequentialModeAndContinue(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Sequential Debate",
		"topic":      "Choose message queue protocol.",
		"mode":       "sequential",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "first", "agent": "pi"},
			{"key": "second", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)

	// Round 1 Turn 0: only "first" should launch.
	r.tick()
	if len(h.launches) != 1 {
		t.Fatalf("sequential mode must launch 1 worker at a time, got %d", len(h.launches))
	}
	w1 := r.worker(h.launches[0])
	ev1 := w1.take()
	if ev1["discussion"].(obj)["participant"] != "first" {
		t.Fatalf("expected first participant, got %+v", ev1)
	}
	confirmAllRequired(w1, ev1)
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "Use NATS JetStream", "stance": "propose"})

	// Round 1 Turn 1: "second" now launches and MUST see "first"'s turn result in required!
	r.tick()
	if len(h.launches) != 2 {
		t.Fatalf("expected second worker launch, got %d", len(h.launches))
	}
	w2 := r.worker(h.launches[1])
	ev2 := w2.take()
	if ev2["discussion"].(obj)["participant"] != "second" {
		t.Fatalf("expected second participant, got %+v", ev2)
	}
	docs2 := confirmAllRequired(w2, ev2)
	if len(docs2) != 2 {
		t.Fatalf("second turn in sequential R1 must require topic + first's result, got %+v", docs2)
	}
	firstBody := readFullPlan(w2, docs2[1]["ref"])
	if !strings.Contains(firstBody, "NATS JetStream") {
		t.Fatalf("second participant missing first participant's response: %s", firstBody)
	}
	w2.call("complete", obj{"delivery": ev2["id"], "summary": "Prefer SQLite queue for zero deps", "stance": "object"})

	// Round 2: both still disagree -> hits max_rounds.
	r.tick()
	w1.call("next", nil)
	ev3 := w1.take()
	confirmAllRequired(w1, ev3)
	w1.call("complete", obj{"delivery": ev3["id"], "summary": "SQLite lacks multi-host", "stance": "object"})

	r.tick()
	w2.call("next", nil)
	ev4 := w2.take()
	confirmAllRequired(w2, ev4)
	w2.call("complete", obj{"delivery": ev4["id"], "summary": "We are single-host local daemon", "stance": "concerns"})

	info := r.call("read", obj{"ref": discID})
	if info["state"] != "max_rounds" {
		t.Fatalf("expected max_rounds, got %+v", info)
	}
	evs := events(r.call("receive", nil))
	if len(evs) != 1 || evs[0].(obj)["type"] != "discussion.max_rounds" {
		t.Fatalf("want discussion.max_rounds, got %+v", evs)
	}

	// Root steers with discuss.continue and attaches a new draft plan_ref!
	planRef := r.draftPlanOnly()
	cont := r.call("discuss.continue", obj{
		"discussion": discID,
		"guidance":   "Confirmed: this is strictly single-host local. Converge on SQLite details.",
		"rounds":     1,
		"plan_ref":   planRef,
	})
	if cont["state"] != "running" || int(cont["round"].(float64)) != 3 || int(cont["max_rounds"].(float64)) != 3 {
		t.Fatalf("unexpected continue receipt: %+v", cont)
	}

	// Round 3: both agree -> converged!
	r.tick()
	// Workers may have retired after max_rounds; relaunch if offline or reuse if online.
	for _, wantKey := range []string{"first", "second"} {
		r.tick()
		var w client
		for i := len(h.launches) - 1; i >= 0; i-- {
			cand := r.worker(h.launches[i])
			if nxt, err := cand.run("next", nil); err == nil && nxt["prompt"] != "" {
				w = cand
				break
			}
			if pending := events(cand.call("receive", nil)); len(pending) > 0 {
				w = cand
				ev := pending[0].(obj)
				if ev["discussion"].(obj)["participant"] != wantKey {
					t.Fatalf("want %s, got %+v", wantKey, ev)
				}
				confirmAllRequired(w, ev)
				w.call("complete", obj{"delivery": ev["id"], "summary": wantKey + " agrees with SQLite", "stance": "agree"})
				goto nextTurn
			}
		}
		{
			ev := w.take()
			if ev["discussion"].(obj)["participant"] != wantKey {
				t.Fatalf("want %s, got %+v", wantKey, ev)
			}
			confirmAllRequired(w, ev)
			w.call("complete", obj{"delivery": ev["id"], "summary": wantKey + " agrees with SQLite", "stance": "agree"})
		}
	nextTurn:
	}

	info = r.call("read", obj{"ref": discID})
	if info["state"] != "converged" || info["plan_ref"] != planRef {
		t.Fatalf("expected converged after continue, got %+v", info)
	}
}

func TestDiscussionMixedProvidersManualInboxRecyclingAndCapacity(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Mixed Provider Debate",
		"topic":      "Compare auth token storage.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "codex-arch", "agent": "codex"},
			{"key": "claude-sec", "agent": "claude"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	if len(h.launches) != 2 {
		t.Fatalf("want 2 launches, got %d", len(h.launches))
	}
	var codexW, claudeW client
	var codexL, claudeL Launch
	for _, l := range h.launches {
		if l.Provider == "codex" {
			codexW, codexL = r.worker(l), l
		} else {
			claudeW, claudeL = r.worker(l), l
		}
	}

	// Bind native sessions via start hook + receive.
	codexW.call("event", obj{"kind": "start", "session": "codex-sess-1", "turn": "t1", "text": codexL.Prompt})
	evC := codexW.take()
	confirmAllRequired(codexW, evC)
	codexW.call("complete", obj{"delivery": evC["id"], "summary": "Keychain storage", "stance": "propose"})
	codexW.call("event", obj{"kind": "stop", "session": "codex-sess-1", "turn": "t1", "text": "done"})

	// Advance clock past 3s grace: codex MUST stay online while discussion is running!
	if err := r.b.update(context.Background(), started["team"].(string), func(tx *transaction) error {
		tx.member(codexL.Member).ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if len(h.closed) != 0 {
		t.Fatalf("codex must NOT retire while discussion is running: %v", h.closed)
	}

	// Now Claude finishes Round 1.
	claudeW.call("event", obj{"kind": "start", "session": "claude-sess-1", "turn": "ct1", "text": claudeL.Prompt})
	evCl := claudeW.take()
	confirmAllRequired(claudeW, evCl)
	claudeW.call("complete", obj{"delivery": evCl["id"], "summary": "Encrypted file", "stance": "concerns"})
	claudeW.call("event", obj{"kind": "stop", "session": "claude-sess-1", "turn": "ct1", "text": "done"})

	// Round 2 is queued. Tick wakes codex in-place and starts retiring claude after 3s grace.
	r.tick()
	if len(h.wakes) != 1 {
		t.Fatalf("expected codex wake for round 2, wakes=%v", h.wakes)
	}
	// Expire claude's 3s grace period so manualInbox recycles claude for Round 2!
	if err := r.b.update(context.Background(), started["team"].(string), func(tx *transaction) error {
		tx.member(claudeL.Member).ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Capacity must still reserve both discussion slots even across recycle!
	r.bad("delegate", obj{"agent": "pi", "count": 5, "task": "overflow capacity"})

	r.tick()
	r.tick()
	if len(h.closed) != 1 || h.closed[0] != "block"+claudeL.Member {
		t.Fatalf("expected claude pane recycled for round 2, closed=%v", h.closed)
	}
	if len(h.launches) != 3 || h.launches[2].Member != claudeL.Member {
		t.Fatalf("expected fresh claude launch for round 2, launches=%d", len(h.launches))
	}

	// Fresh claude session has empty PlanReads -> must read BOTH topic.md and round-1.md!
	claudeW2 := r.worker(h.launches[2])
	claudeW2.call("event", obj{"kind": "start", "session": "claude-sess-2", "turn": "ct2", "text": h.launches[2].Prompt})
	evCl2 := claudeW2.take()
	docsCl2 := evCl2["required"].([]any)
	if len(docsCl2) != 2 {
		t.Fatalf("fresh claude must read topic + round-1, got %+v", docsCl2)
	}
	// Reading only round-1.md is NOT enough for fresh claude!
	claudeW2.call("plan.confirm", obj{"ref": docsCl2[1].(obj)["ref"], "digest": docsCl2[1].(obj)["digest"]})
	requireUnreadPlan(t, claudeW2, evCl2["id"])
	claudeW2.call("plan.confirm", obj{"ref": docsCl2[0].(obj)["ref"], "digest": docsCl2[0].(obj)["digest"]})
	claudeW2.call("complete", obj{"delivery": evCl2["id"], "summary": "Keychain with fallback", "stance": "agree"})
	claudeW2.call("event", obj{"kind": "stop", "session": "claude-sess-2", "turn": "ct2", "text": "done"})

	// Persistent codex session already read topic.md in Round 1 -> only needs round-1.md!
	evC2 := codexW.take()
	docsC2 := evC2["required"].([]any)
	codexW.call("plan.confirm", obj{"ref": docsC2[1].(obj)["ref"], "digest": docsC2[1].(obj)["digest"]})
	codexW.call("complete", obj{"delivery": evC2["id"], "summary": "Agreed on keychain with fallback", "stance": "agree"})
	codexW.call("event", obj{"kind": "stop", "session": "codex-sess-1", "turn": "t2", "text": "done"})

	info := r.call("read", obj{"ref": discID})
	if info["state"] != "converged" {
		t.Fatalf("expected converged, got %+v", info)
	}

	// While the discussion is still open (converged, not yet concluded), codex
	// stays online so any discuss.continue follow-up reuses the live session.
	r.tick()
	if err := r.b.update(context.Background(), started["team"].(string), func(tx *transaction) error {
		tx.member(codexL.Member).ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if len(h.closed) != 1 {
		t.Fatalf("codex must stay online while converged discussion is still open, closed=%v", h.closed)
	}

	// Once the discussion is explicitly concluded, codex retires after 3s grace.
	r.call("discuss.conclude", obj{"discussion": discID})
	r.tick()
	if err := r.b.update(context.Background(), started["team"].(string), func(tx *transaction) error {
		tx.member(codexL.Member).ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if len(h.closed) < 2 {
		t.Fatalf("expected codex to retire after discussion concluded, closed=%v", h.closed)
	}
}

func TestDiscussionBlockedRetryConcludeAndCancel(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Failure Recovery Debate",
		"topic":      "Design retry backoff.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	ev1, ev2 := w1.take(), w2.take()

	// Direct cancel on a single discussion turn is forbidden.
	r.bad("cancel", obj{"task": ev1["task"]})

	// Participant 1 blocks -> discussion transitions to blocked and notifies root.
	w1.call("block", obj{"delivery": ev1["id"], "text": "missing spec"})
	info := r.call("read", obj{"ref": discID})
	if info["state"] != "blocked" {
		t.Fatalf("expected blocked discussion, got %+v", info)
	}
	evs := events(r.call("receive", nil))
	if len(evs) != 1 || evs[0].(obj)["type"] != "discussion.blocked" {
		t.Fatalf("want discussion.blocked, got %+v", evs)
	}

	// Participant 2 can still finish Round 1 cleanly.
	confirmAllRequired(w2, ev2)
	w2.call("complete", obj{"delivery": ev2["id"], "summary": "Exponential backoff", "stance": "propose"})

	// Root retries the blocked task -> discussion resumes running!
	r.call("retry", obj{"task": ev1["task"]})
	info = r.call("read", obj{"ref": discID})
	if info["state"] != "running" {
		t.Fatalf("expected running after retry, got %+v", info)
	}
	r.tick()
	w1.call("next", nil)
	ev1b := w1.take()
	confirmAllRequired(w1, ev1b)
	w1.call("complete", obj{"delivery": ev1b["id"], "summary": "Add jitter", "stance": "concerns"})

	// Now Round 2 is running; root concludes early!
	info = r.call("read", obj{"ref": discID})
	if int(info["round"].(float64)) != 2 || info["state"] != "running" {
		t.Fatalf("expected round 2 running, got %+v", info)
	}
	concluded := r.call("discuss.conclude", obj{"discussion": discID})
	if concluded["state"] != "concluded" || concluded["summary_ref"] == "" {
		t.Fatalf("unexpected conclude result: %+v", concluded)
	}

	// Also test cancel on a separate discussion.
	started2 := r.call("discuss.start", obj{
		"title": "Cancel Me",
		"topic": "To be cancelled",
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID2 := started2["discussion"].(string)
	r.tick()
	cancelled := r.call("discuss.cancel", obj{"discussion": discID2})
	if cancelled["state"] != "cancelled" {
		t.Fatalf("unexpected cancel result: %+v", cancelled)
	}
	r.bad("discuss.continue", obj{"discussion": discID2, "guidance": "cannot continue cancelled"})
}

func TestDiscussionRestartRecovery(t *testing.T) {
	r, h, path := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Restart Recovery",
		"topic":      "Persist across daemon restart.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "R1 point", "stance": "propose"})
	}
	// Reopen broker from the same SQLite DB.
	if err := r.b.Close(); err != nil {
		t.Fatal(err)
	}
	h2 := &discussionHost{}
	b2, err := Open(path, h2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b2.Close() })
	r2 := client{t, b2, r.r}

	info := r2.call("read", obj{"ref": discID})
	if info["state"] != "running" || int(info["round"].(float64)) != 2 {
		t.Fatalf("discussion lost across restart: %+v", info)
	}
	raw, _ := json.Marshal(info)
	if !strings.Contains(string(raw), "round-1.md") {
		t.Fatalf("expected round-1.md reference preserved: %s", string(raw))
	}
}

func TestDiscussionContinueRespectsRoundsAfterEarlyConvergenceAndRejectsSupersededPlan(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	v1Ref := r.draftPlanOnly()
	r.call("plan.approve", obj{"plan_ref": v1Ref})

	// Create v2 and approve it so v1 becomes superseded.
	draft2 := r.call("plan.prepare", obj{"title": "Cache Invalidation v2"})
	dir2 := draft2["directory"].(string)
	for name, text := range map[string]string{
		"plan.md":            "# Cache Invalidation v2\nUse leases.",
		"sources/request.md": "Avoid stale reads after writes.",
		"tasks/cache.md":     "---\nkey: cache\ntitle: Update Cache\nchecks:\n  - id: C1\n    source: request\n    requirement: Avoid stale reads\n    acceptance: Test read after write\n---\nImplement leases.\n",
	} {
		if err := os.WriteFile(filepath.Join(dir2, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	v2Ref := r.call("plan.revise", obj{"draft_id": draft2["draft_id"], "plan_ref": v1Ref})["plan_ref"].(string)
	r.call("plan.approve", obj{"plan_ref": v2Ref})

	// New bindings must reject superseded plan_ref.
	r.bad("discuss.start", obj{
		"title":      "Superseded Start",
		"plan_ref":   v1Ref,
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})

	// Start with max_rounds=6, converge early at Round 2.
	started := r.call("discuss.start", obj{
		"title":      "Early Convergence Budget",
		"topic":      "Agree quickly then continue 1 round.",
		"max_rounds": 6,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	for _, w := range []client{w1, w2} {
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "R1 proposal", "stance": "propose"})
	}
	r.tick()
	for _, w := range []client{w1, w2} {
		w.call("next", nil)
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "R2 agree", "stance": "agree"})
	}
	info := r.call("read", obj{"ref": discID})
	if info["state"] != "converged" || int(info["round"].(float64)) != 2 {
		t.Fatalf("expected converged at round 2, got %+v", info)
	}
	oldSummaryRef := info["summary_ref"].(string)

	// Continue must reject superseded plan_ref.
	r.bad("discuss.continue", obj{
		"discussion": discID,
		"guidance":   "Try old plan",
		"rounds":     1,
		"plan_ref":   v1Ref,
	})

	// Continue with rounds=1 must set max_rounds to CurrentRound+1 = 3 (not 6+1=7).
	cont := r.call("discuss.continue", obj{
		"discussion": discID,
		"guidance":   "Re-evaluate failure mode.",
		"rounds":     1,
	})
	if int(cont["max_rounds"].(float64)) != 3 || int(cont["round"].(float64)) != 3 {
		t.Fatalf("want round=3 max_rounds=3 after early convergence continue, got %+v", cont)
	}
	// M3: SummaryRef must be cleared on continue so read(full) does not serve old converged summary.
	midInfo := r.call("read", obj{"ref": discID})
	if midInfo["summary_ref"] != nil && midInfo["summary_ref"] != "" {
		t.Fatalf("expected summary_ref cleared on continue, got %+v", midInfo["summary_ref"])
	}
	fullDuringR3 := r.call("read", obj{"ref": discID, "view": "full"})
	if fullDuringR3["ref"] == oldSummaryRef {
		t.Fatalf("read(full) served stale converged summary %s during active round 3", oldSummaryRef)
	}

	// Round 3 ends with concerns -> must stop at max_rounds=3 (NOT advance to Round 4).
	r.tick()
	for _, w := range []client{w1, w2} {
		w.call("next", nil)
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "R3 still has concerns", "stance": "concerns"})
	}
	afterR3 := r.call("read", obj{"ref": discID})
	if afterR3["state"] != "max_rounds" || int(afterR3["round"].(float64)) != 3 {
		t.Fatalf("expected max_rounds after round 3, got %+v", afterR3)
	}
}

func TestDiscussionRejectsPlanApplyAndPublish(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	v1Ref := r.draftPlanOnly()
	r.call("plan.approve", obj{"plan_ref": v1Ref})
	draft2 := r.call("plan.prepare", obj{"title": "Cache Invalidation v2"})
	dir2 := draft2["directory"].(string)
	for name, text := range map[string]string{
		"plan.md":            "# Cache Invalidation v2\nUse leases.",
		"sources/request.md": "Avoid stale reads after writes.",
		"tasks/cache.md":     "---\nkey: cache\ntitle: Update Cache\nchecks:\n  - id: C1\n    source: request\n    requirement: Avoid stale reads\n    acceptance: Test read after write\n---\nImplement leases.\n",
	} {
		if err := os.WriteFile(filepath.Join(dir2, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	v2Ref := r.call("plan.revise", obj{"draft_id": draft2["draft_id"], "plan_ref": v1Ref})["plan_ref"].(string)
	r.call("plan.approve", obj{"plan_ref": v2Ref})

	// Start with v1 BEFORE approving v2? Wait: v1 is superseded now; create fresh v3/v4 to test cleanly.
	v3Draft := r.call("plan.prepare", obj{"title": "Active Plan v1"})
	v3Dir := v3Draft["directory"].(string)
	for name, text := range map[string]string{
		"plan.md":            "# Active Plan v1",
		"sources/request.md": "Req",
		"tasks/cache.md":     "---\nkey: cache\ntitle: Cache\nchecks:\n  - id: C1\n    source: request\n    requirement: Req\n    acceptance: Acc\n---\nDo it.\n",
	} {
		if err := os.WriteFile(filepath.Join(v3Dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p1 := r.call("plan.create", obj{"draft_id": v3Draft["draft_id"]})["plan_ref"].(string)
	r.call("plan.approve", obj{"plan_ref": p1})

	started := r.call("discuss.start", obj{
		"title":      "Pinned Plan Debate",
		"plan_ref":   p1,
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)

	// Revise and approve p2 while discussion is on p1.
	v4Draft := r.call("plan.prepare", obj{"title": "Active Plan v2"})
	v4Dir := v4Draft["directory"].(string)
	for name, text := range map[string]string{
		"plan.md":            "# Active Plan v2",
		"sources/request.md": "Req",
		"tasks/cache.md":     "---\nkey: cache\ntitle: Cache\nchecks:\n  - id: C1\n    source: request\n    requirement: Req\n    acceptance: Acc\n---\nDo it v2.\n",
	} {
		if err := os.WriteFile(filepath.Join(v4Dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p2 := r.call("plan.revise", obj{"draft_id": v4Draft["draft_id"], "plan_ref": p1})["plan_ref"].(string)
	r.call("plan.approve", obj{"plan_ref": p2})

	info := r.call("read", obj{"ref": discID})
	turns := info["rounds"].([]any)[0].(obj)["turns"].([]any)
	taskA := turns[0].(obj)["task"].(string)
	taskB := turns[1].(obj)["task"].(string)

	// H3: Waiting discussion turn rejects plan.apply.
	r.bad("plan.apply", obj{"task": taskB, "plan_ref": p2})

	// Assigned discussion turn rejects plan.apply.
	r.tick()
	r.bad("plan.apply", obj{"task": taskB, "plan_ref": p2})

	// Running -> blocked discussion turn rejects plan.apply.
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	ev1, ev2 := w1.take(), w2.take()
	w2.call("block", obj{"delivery": ev2["id"], "text": "temporary issue"})
	r.bad("plan.apply", obj{"task": taskB, "plan_ref": p2})

	// Complete taskA on pinned p1 (must still work even though p1 was superseded after round started).
	confirmAllRequired(w1, ev1)
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "Agree on p1", "stance": "agree"})

	// M6: publish must be rejected on completed discussion turns.
	r.bad("publish", obj{"task": taskA, "text": "Rewritten stance"})
}

func TestDiscussionCrashOrphanFilesDoNotBlockReplay(t *testing.T) {
	r, h, path := setupDiscussion(t)
	home := filepath.Dir(path)
	started := r.call("discuss.start", obj{
		"title":      "Crash Safe Paths",
		"topic":      "Pre-existing orphan files must not break replay.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	teamID := started["team"].(string)
	r.tick()
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	ev1, ev2 := w1.take(), w2.take()

	// Simulate orphaned fixed-name files left on disk by an earlier crash before SQLite Commit.
	discDir := filepath.Join(home, "discussions", teamID, discID)
	for _, orphan := range []string{"round-1.md", "round-2.md", "summary-r2.md", "guidance-r3.md"} {
		if err := os.WriteFile(filepath.Join(discDir, orphan), []byte("stale crash artifact\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// Complete Round 1 & Round 2 -> must succeed without O_EXCL collision and without overwriting orphans.
	confirmAllRequired(w1, ev1)
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "R1 A", "stance": "propose"})
	confirmAllRequired(w2, ev2)
	w2.call("complete", obj{"delivery": ev2["id"], "summary": "R1 B", "stance": "concerns"})

	r.tick()
	for _, w := range []client{w1, w2} {
		w.call("next", nil)
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "R2", "stance": "concerns"})
	}

	cont := r.call("discuss.continue", obj{"discussion": discID, "guidance": "Focus on crash safety", "rounds": 1})
	if cont["state"] != "running" {
		t.Fatalf("continue failed with orphan guidance file present: %+v", cont)
	}
	// Verify orphan file was never overwritten.
	data, err := os.ReadFile(filepath.Join(discDir, "round-1.md"))
	if err != nil || string(data) != "stale crash artifact\n" {
		t.Fatalf("unexpectedly modified pre-existing file: %q %v", string(data), err)
	}
}

func TestDiscussionManualInboxExplicitBlockFailRetryHandoff(t *testing.T) {
	for _, provider := range []string{"claude", "agy"} {
		for _, method := range []string{"block", "fail"} {
			t.Run(provider+"/"+method, func(t *testing.T) {
				r, h, _ := setupDiscussion(t)
				started := r.call("discuss.start", obj{
					"title":      "Manual Retry Handoff",
					"topic":      "Verify manualInbox recycle after explicit " + method,
					"max_rounds": 2,
					"participants": []obj{
						{"key": "manual", "agent": provider},
						{"key": "peer", "agent": "pi"},
					},
				})
				teamID := started["team"].(string)
				discID := started["discussion"].(string)
				r.tick()
				if len(h.launches) != 2 {
					t.Fatalf("expected 2 launches, got %d", len(h.launches))
				}
				var manualLaunch, peerLaunch Launch
				for _, l := range h.launches {
					if l.Provider == provider {
						manualLaunch = l
					} else {
						peerLaunch = l
					}
				}
				wManual := r.worker(manualLaunch)
				wPeer := r.worker(peerLaunch)
				if provider == "claude" || provider == "agy" {
					wManual.call("event", obj{"kind": "start", "session": "sess-1", "turn": "t1", "text": manualLaunch.Prompt})
				}
				evManual := wManual.take()
				evPeer := wPeer.take()

				// Manual worker explicitly reports block or fail while remaining online.
				wManual.call(method, obj{"delivery": evManual["id"], "text": "need retry"})
				if provider == "claude" || provider == "agy" {
					wManual.call("event", obj{"kind": "stop", "session": "sess-1", "turn": "t1"})
				}
				confirmAllRequired(wPeer, evPeer)
				wPeer.call("complete", obj{"delivery": evPeer["id"], "summary": "Peer ready", "stance": "propose"})

				// Retry the manual worker's turn.
				r.call("retry", obj{"task": evManual["task"]})
				r.tick()

				// Expire ExitAfter so manualInbox recycles the old online pane cleanly.
				if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
					m := tx.member(manualLaunch.Member)
					if m.ExitAfter == 0 {
						t.Fatalf("%s/%s: expected ExitAfter armed on retried manualInbox worker (ExitTask=%q Online=%v Active=%q)", provider, method, m.ExitTask, m.Online, m.Active)
					}
					m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
					tx.dirty = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				r.tick() // retires old pane + revokes old token
				r.tick() // launches fresh session for retried task

				// Old token must be revoked.
				wManual.bad("read", obj{"ref": "self"})
				if len(h.launches) != 3 {
					t.Fatalf("%s/%s: expected fresh launch after retry recycle, launches=%d", provider, method, len(h.launches))
				}
				wFresh := r.worker(h.launches[2])
				evFresh := wFresh.take()
				confirmAllRequired(wFresh, evFresh)
				wFresh.call("complete", obj{"delivery": evFresh["id"], "summary": "Recovered on fresh session", "stance": "propose"})

				info := r.call("read", obj{"ref": discID})
				if int(info["round"].(float64)) != 2 || info["state"] != "running" {
					t.Fatalf("expected round 2 running after manual retry, got %+v", info)
				}
			})
		}
	}
}

func TestDiscussionBlockedCapacityAndSequentialFailWatcherLiveness(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Sequential Fail Liveness",
		"topic":      "Verify capacity reservation and watcher liveness on sequential fail.",
		"mode":       "sequential",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "first", "agent": "pi"},
			{"key": "second", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	teamID := started["team"].(string)
	cursor := int64(started["cursor"].(float64))
	r.tick()

	w1 := r.worker(h.launches[0])
	ev1 := w1.take()
	w1.call("fail", obj{"delivery": ev1["id"], "text": "transient tool error"})
	w1.call("offline", nil)

	// H6: Blocked discussion must keep its 2 participant slots reserved so a 5-worker discussion cannot exceed 6.
	r.bad("discuss.start", obj{
		"title":      "Overflow Capacity",
		"topic":      "Should fail because 2 + 5 > 6.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "p1", "agent": "pi"},
			{"key": "p2", "agent": "pi"},
			{"key": "p3", "agent": "pi"},
			{"key": "p4", "agent": "pi"},
			{"key": "p5", "agent": "pi"},
		},
	})

	// H7: WaitEvents must report AllDone == false and dashboard Summary.Active() == true while blocked!
	request := r.waitFor(teamID)
	request.After = cursor
	waitRes, err := r.b.WaitEvents(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if waitRes.AllDone {
		t.Fatalf("WaitEvents reported AllDone=true while sequential discussion is blocked: %+v", waitRes)
	}
	if len(waitRes.Events) == 0 || waitRes.Events[0].Kind != "discussion.blocked" {
		t.Fatalf("expected discussion.blocked event, got %+v", waitRes.Events)
	}
	summaries, err := r.b.ListDashboard(context.Background())
	if err != nil || len(summaries) != 1 {
		t.Fatalf("ListDashboard: %v %+v", err, summaries)
	}
	if !summaries[0].Active() || summaries[0].ActiveDiscussions != 1 {
		t.Fatalf("expected team active while discussion is blocked: %+v", summaries[0])
	}

	// Retry -> complete R1 & R2 -> converged -> NOW AllDone == true.
	r.call("retry", obj{"task": ev1["task"]})
	r.tick()
	w1b := r.worker(h.launches[1])
	ev1b := w1b.take()
	confirmAllRequired(w1b, ev1b)
	w1b.call("complete", obj{"delivery": ev1b["id"], "summary": "R1 first", "stance": "propose"})

	r.tick()
	w2 := r.worker(h.launches[2])
	ev2 := w2.take()
	confirmAllRequired(w2, ev2)
	w2.call("complete", obj{"delivery": ev2["id"], "summary": "R1 second", "stance": "propose"})

	r.tick()
	w1b.call("next", nil)
	ev3 := w1b.take()
	confirmAllRequired(w1b, ev3)
	w1b.call("complete", obj{"delivery": ev3["id"], "summary": "R2 first agree", "stance": "agree"})

	r.tick()
	w2.call("next", nil)
	ev4 := w2.take()
	confirmAllRequired(w2, ev4)
	w2.call("complete", obj{"delivery": ev4["id"], "summary": "R2 second agree", "stance": "agree"})

	info := r.call("read", obj{"ref": discID})
	if info["state"] != "converged" {
		t.Fatalf("expected converged, got %+v", info)
	}
	waitDone, err := r.b.WaitEvents(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !waitDone.AllDone {
		t.Fatalf("expected AllDone=true after convergence, got %+v", waitDone)
	}
}

func TestDiscussionUTF8BoundaryTruncationPagedRead(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "UTF8 Boundary Check",
		"topic":      "Test multi-byte UTF-8 truncation at 512 KiB.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	ev1, ev2 := w1.take(), w2.take()

	// Write a body whose multi-byte UTF-8 runes straddle maxCompiledTurnBodyBytes (512 KiB).
	// Use 2-byte (é), 3-byte (€), and 4-byte (🚀) characters right across the boundary.
	draft := w1.call("result.prepare", nil)
	bigBody := strings.Repeat("a", maxCompiledTurnBodyBytes-1) + "\u20ac\U0001f680\u00e9 trailing text\n"
	if err := os.WriteFile(draft["path"].(string), []byte(bigBody), 0600); err != nil {
		t.Fatal(err)
	}
	confirmAllRequired(w1, ev1)
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "Huge report", "result_ref": draft["result_ref"], "stance": "propose"})

	confirmAllRequired(w2, ev2)
	w2.call("complete", obj{"delivery": ev2["id"], "summary": "Short report", "stance": "concerns"})

	// Round 2 participant reads the compiled round-1.md completely via paged read(view:"full").
	r.tick()
	w2.call("next", nil)
	ev2r2 := w2.take()
	info := r.call("read", obj{"ref": discID})
	round1DocRef := info["rounds"].([]any)[0].(obj)["doc_ref"].(string)
	var after int64
	pages := 0
	for {
		pageRes := w2.call("read", obj{"ref": round1DocRef, "view": "full", "after": after})
		pages++
		next, ok := pageRes["cursor"]
		if !ok || int64(next.(float64)) == 0 {
			break
		}
		after = int64(next.(float64))
		if pages > 500 {
			t.Fatal("pagination did not terminate")
		}
	}
	if pages < 2 {
		t.Fatalf("expected multi-page read of truncated round doc, got %d pages", pages)
	}
	// Confirm remaining required docs (topic) and ensure w2 can complete without plan_read_required.
	for _, item := range ev2r2["required"].([]any) {
		doc := item.(obj)
		if doc["ref"] != round1DocRef {
			w2.call("plan.confirm", obj{"ref": doc["ref"], "digest": doc["digest"]})
		}
	}
	w2.call("complete", obj{"delivery": ev2r2["id"], "summary": "Read round 1 fully", "stance": "agree"})
}

func TestDiscussionLiveTurnStateAwaitingPlanSyncAndImmutableEvents(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Live State And Events",
		"topic":      "Sync awaiting_plan and keep immutable event snapshots.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	w1.call("event", obj{"kind": "start", "turn": "t1", "text": h.launches[0].Prompt})
	ev1 := w1.take()
	ev2 := w2.take()

	// M2: read(dc...) must reflect live "running" state after worker receives turn.
	info := r.call("read", obj{"ref": discID})
	turns := info["rounds"].([]any)[0].(obj)["turns"].([]any)
	if turns[0].(obj)["state"] != "running" {
		t.Fatalf("expected live turn state running in read(dc...), got %+v", turns[0])
	}

	// Stop hook without stance -> task enters awaiting_plan, discussion must sync to blocked and emit discussion.blocked.
	confirmAllRequired(w1, ev1)
	stopRes := w1.call("event", obj{"kind": "stop", "turn": "t1", "text": "Forgot to pass stance"})
	if stopRes["status"] != "blocked" {
		t.Fatalf("expected blocked stop result, got %+v", stopRes)
	}
	info = r.call("read", obj{"ref": discID})
	if info["state"] != "blocked" {
		t.Fatalf("expected discussion state blocked on awaiting_plan, got %+v", info)
	}
	turns = info["rounds"].([]any)[0].(obj)["turns"].([]any)
	if turns[0].(obj)["state"] != "awaiting_plan" {
		t.Fatalf("expected live turn state awaiting_plan, got %+v", turns[0])
	}

	// M3: Even if participant resolves awaiting_plan via explicit complete BEFORE root reads inbox,
	// stale queued discussion.blocked should be retired; and if received BEFORE recovery, it shows blocked snapshot.
	evs := events(r.call("receive", nil))
	if len(evs) != 1 || evs[0].(obj)["type"] != "discussion.blocked" || evs[0].(obj)["task_state"] != "blocked" {
		t.Fatalf("want discussion.blocked snapshot, got %+v", evs)
	}

	// Worker completes explicitly with original delivery -> discussion auto-restores to running!
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "Explicit stance", "stance": "propose"})
	info = r.call("read", obj{"ref": discID})
	if info["state"] != "running" {
		t.Fatalf("expected discussion auto-restored to running after explicit complete, got %+v", info)
	}

	// Complete w2 so Round 1 finishes and verify L1 (CompletedOrder) + L2 (early conclude counts 1 completed round).
	confirmAllRequired(w2, ev2)
	w2.call("complete", obj{"delivery": ev2["id"], "summary": "Peer R1", "stance": "concerns"})

	// Check L1: CompletedOrder monotonically increases (w1 finished before w2).
	info = r.call("read", obj{"ref": discID})
	r1Turns := info["rounds"].([]any)[0].(obj)["turns"].([]any)
	orderA := int(r1Turns[0].(obj)["completed_order"].(float64))
	orderB := int(r1Turns[1].(obj)["completed_order"].(float64))
	if orderA != 1 || orderB != 2 {
		t.Fatalf("expected completed_order 1 and 2, got %d and %d", orderA, orderB)
	}

	// L2: Conclude during Round 2 before any Round 2 turn completes -> summary says 1/2 completed rounds (not 2/2).
	concluded := r.call("discuss.conclude", obj{"discussion": discID})
	summaryBody := r.call("read", obj{"ref": concluded["summary_ref"], "view": "full"})["text"].(string)
	if !strings.Contains(summaryBody, "Rounds completed: `1/2`") {
		t.Fatalf("expected summary to report 1/2 completed rounds, got:\n%s", summaryBody)
	}
}

func TestDiscussionDeterministicReferencesAndImmutableBlockedEventAfterRetry(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	// Create a plan with colliding keys: tasks/cache.md AND sections/cache.md, plus unique sections/r1-arch.md.
	draft := r.call("plan.prepare", obj{"title": "Colliding Keys Plan"})
	dir := draft["directory"].(string)
	for name, text := range map[string]string{
		"plan.md":             "# Colliding Keys Plan\n",
		"sections/cache.md":   "# Cache Section\n",
		"sections/r1-arch.md": "# Named r1-arch\n",
		"tasks/cache.md":      "---\nkey: cache\ntitle: Cache Task\nrequires:\n  - cache\n---\nTask body.\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	planRef := r.call("plan.create", obj{"draft_id": draft["draft_id"]})["plan_ref"].(string)

	started := r.call("discuss.start", obj{
		"title":      "Reference Namespace",
		"plan_ref":   planRef,
		"max_rounds": 2,
		"participants": []obj{
			{"key": "arch", "agent": "pi"},
			{"key": "ops", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	r.tick()
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	ev1, ev2 := w1.take(), w2.take()

	// Check M5 on Round 1 references: both relative paths present, ambiguous "cache" alias omitted, unique "r1-arch" preserved.
	refs1 := ev1["references"].(obj)
	if refs1["tasks/cache.md"] == nil || refs1["sections/cache.md"] == nil {
		t.Fatalf("expected full relative paths in references, got %+v", refs1)
	}
	if _, ambiguous := refs1["cache"]; ambiguous {
		t.Fatalf("ambiguous short key 'cache' should not be set: %+v", refs1)
	}
	if refs1["r1-arch"] == nil || refs1["sections/r1-arch.md"] == nil {
		t.Fatalf("expected unique plan key r1-arch preserved: %+v", refs1)
	}
	r1ArchPlanRef := refs1["sections/r1-arch.md"].(string)

	// Finish Round 1 without consensus -> Round 2 has earlier turn refs under turn/r1/<participant>.
	confirmAllRequired(w1, ev1)
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "R1 arch", "stance": "propose"})
	confirmAllRequired(w2, ev2)
	w2.call("complete", obj{"delivery": ev2["id"], "summary": "R1 ops", "stance": "concerns"})

	r.tick()
	w1.call("next", nil)
	ev1r2 := w1.take()
	refs2 := ev1r2["references"].(obj)
	if refs2["turn/r1/arch"] == nil || refs2["turn/r1/ops"] == nil {
		t.Fatalf("expected turn/r1/* namespace in Round 2 references, got %+v", refs2)
	}
	if refs2["r1-arch"] != r1ArchPlanRef {
		t.Fatalf("turn reference overwrote plan file r1-arch: got %v, want %v", refs2["r1-arch"], r1ArchPlanRef)
	}

	// Also verify M3: if root does NOT drain discussion.blocked before calling retry, the queued blocked notice is retired.
	w1.call("block", obj{"delivery": ev1r2["id"], "text": "blocked briefly"})
	// Root reads discussion without draining inbox, then retries.
	if r.call("read", obj{"ref": discID})["state"] != "blocked" {
		t.Fatal("expected blocked")
	}
	r.call("retry", obj{"task": ev1r2["task"]})
	if leftover := events(r.call("receive", nil)); len(leftover) != 0 {
		t.Fatalf("expected superseded queued discussion.blocked to be retired on retry, got %+v", leftover)
	}
}

func TestTruncateUTF8AllRuneWidths(t *testing.T) {
	samples := []string{
		strings.Repeat("a", 10) + "\u00e9" + "z",     // 2-byte rune
		strings.Repeat("a", 10) + "\u20ac" + "z",     // 3-byte rune
		strings.Repeat("a", 10) + "\U0001f680" + "z", // 4-byte rune
	}
	for _, s := range samples {
		for limit := 0; limit <= len(s)+1; limit++ {
			got := truncateUTF8(s, limit)
			if len(got) > limit {
				t.Fatalf("truncateUTF8(%q, %d) len=%d > limit", s, limit, len(got))
			}
			if !strings.HasPrefix(s, got) {
				t.Fatalf("truncateUTF8(%q, %d) = %q is not a prefix", s, limit, got)
			}
			for _, r := range got {
				if r == '\uFFFD' {
					t.Fatalf("truncateUTF8(%q, %d) produced invalid UTF-8: %q", s, limit, got)
				}
			}
		}
	}
}

func TestDiscussionManualInboxRetryPreservesHoldAndUnreadMail(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Manual Retry Guards",
		"topic":      "Hold and unread mail must protect manualInbox worker on retry.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "manual", "agent": "agy"},
			{"key": "peer", "agent": "pi"},
		},
	})
	teamID := started["team"].(string)
	r.tick()
	var manualLaunch Launch
	for _, l := range h.launches {
		if l.Provider == "agy" {
			manualLaunch = l
		}
	}
	wManual := r.worker(manualLaunch)
	wManual.call("event", obj{"kind": "start", "session": "s1", "turn": "t1", "text": manualLaunch.Prompt})
	evManual := wManual.take()
	wManual.call("block", obj{"delivery": evManual["id"], "text": "blocked"})
	wManual.call("event", obj{"kind": "stop", "session": "s1", "turn": "t1"})

	// Send an unread question to manual worker before retry.
	r.call("send", obj{"to": manualLaunch.Member, "task": evManual["task"], "text": "Are you still inspecting?"})
	r.call("retry", obj{"task": evManual["task"]})
	r.tick()
	if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
		m := tx.member(manualLaunch.Member)
		if m.ExitAfter != 0 {
			m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
		}
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()
	// Unread mail must keep the old worker online and NOT close it.
	if len(h.closed) != 0 {
		t.Fatalf("unread mail should have prevented recycle, closed=%v", h.closed)
	}
	// Hold must also protect the worker after unread mail is drained.
	wManual.call("hold", nil)
	wManual.call("next", nil)
	q := wManual.take()
	wManual.call("send", obj{"reply_to": q["id"], "text": "answered"})
	r.tick()
	if len(h.closed) != 0 {
		t.Fatalf("hold should have prevented recycle, closed=%v", h.closed)
	}
}

func TestOpenCodeTakeoverBeforeAndAfterRetryNeverClosesPane(t *testing.T) {
	for _, kind := range []string{"discussion", "delegate"} {
		for _, order := range []string{"before_retry", "after_retry"} {
			t.Run(kind+"/"+order, func(t *testing.T) {
				r, h, _ := setupDiscussion(t)
				var teamID string
				var taskID string
				var ocLaunch Launch
				if kind == "discussion" {
					started := r.call("discuss.start", obj{
						"title":      "OpenCode Takeover Guard",
						"topic":      "Takeover must survive retry.",
						"max_rounds": 2,
						"participants": []obj{
							{"key": "oc", "agent": "opencode"},
							{"key": "peer", "agent": "pi"},
						},
					})
					teamID = started["team"].(string)
					r.tick()
					for _, l := range h.launches {
						if l.Provider == "opencode" {
							ocLaunch = l
						}
					}
					taskID = ocLaunch.Task
				} else {
					del := r.call("delegate", obj{"agent": "opencode", "task": "inspect repo"})
					teamID = del["team"].(string)
					r.tick()
					ocLaunch = h.launches[0]
					taskID = ocLaunch.Task
				}
				wOC := r.worker(ocLaunch)
				wOC.call("event", obj{"kind": "start", "session": "oc-s1", "turn": "oc-t1", "text": ocLaunch.Prompt})
				ev := wOC.take()
				wOC.call("block", obj{"delivery": ev["id"], "text": "need user input"})
				wOC.call("event", obj{"kind": "stop", "session": "oc-s1", "turn": "oc-t1"})

				if order == "before_retry" {
					// User takes over OpenCode pane BEFORE root retries.
					wOC.call("event", obj{"kind": "takeover", "session": "oc-s1", "turn": "oc-t1"})
					r.call("retry", obj{"task": taskID})
				} else {
					r.call("retry", obj{"task": taskID})
					r.tick()
					// User takes over OpenCode pane AFTER retry queued replacement.
					wOC.call("event", obj{"kind": "takeover", "session": "oc-s1", "turn": "oc-t1"})
				}
				r.tick()
				if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
					m := tx.member(ocLaunch.Member)
					if m.ExitAfter != 0 {
						m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
					}
					tx.dirty = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				r.tick()
				r.tick()
				if len(h.closed) != 0 {
					t.Fatalf("%s/%s: taken-over OpenCode pane was closed: %v", kind, order, h.closed)
				}
				// Worker identity must remain alive.
				wOC.call("read", obj{"ref": "self"})
			})
		}
	}
}

func TestDiscussionManualInboxStopAwaitingRetryAndHoldReleaseHandoff(t *testing.T) {
	t.Run("stop_awaiting_plan_and_result_retry", func(t *testing.T) {
		for _, mode := range []string{"awaiting_plan", "awaiting_result"} {
			t.Run(mode, func(t *testing.T) {
				r, h, _ := setupDiscussion(t)
				started := r.call("discuss.start", obj{
					"title":      "Manual Stop Retry",
					"topic":      "Verify manualInbox retry after " + mode,
					"max_rounds": 2,
					"participants": []obj{
						{"key": "cl", "agent": "claude"},
						{"key": "peer", "agent": "pi"},
					},
				})
				teamID := started["team"].(string)
				discID := started["discussion"].(string)
				r.tick()
				var clLaunch, peerLaunch Launch
				for _, l := range h.launches {
					if l.Provider == "claude" {
						clLaunch = l
					} else {
						peerLaunch = l
					}
				}
				wCl := r.worker(clLaunch)
				wPeer := r.worker(peerLaunch)
				wCl.call("event", obj{"kind": "start", "session": "cl-1", "turn": "t1", "text": clLaunch.Prompt})
				evCl := wCl.take()
				evPeer := wPeer.take()
				confirmAllRequired(wCl, evCl)
				if mode == "awaiting_plan" {
					wCl.call("event", obj{"kind": "stop", "session": "cl-1", "turn": "t1", "text": "Forgot stance"})
				} else {
					wCl.call("event", obj{"kind": "stop", "session": "cl-1", "turn": "t1", "text": ""})
				}
				confirmAllRequired(wPeer, evPeer)
				wPeer.call("complete", obj{"delivery": evPeer["id"], "summary": "Peer ready", "stance": "propose"})

				// Retry should schedule recycle & fresh launch for manualInbox Claude.
				r.call("retry", obj{"task": evCl["task"]})
				r.tick()
				if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
					m := tx.member(clLaunch.Member)
					if m.ExitAfter == 0 {
						t.Fatalf("%s: expected ExitAfter armed on manualInbox retry (ExitTask=%q State=%q)", mode, m.ExitTask, tx.task(evCl["task"].(string)).State)
					}
					m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
					tx.dirty = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				r.tick()
				r.tick()
				if len(h.launches) != 3 {
					t.Fatalf("%s: expected fresh launch for retried manualInbox worker, got %d launches", mode, len(h.launches))
				}
				wFresh := r.worker(h.launches[2])
				evFresh := wFresh.take()
				confirmAllRequired(wFresh, evFresh)
				wFresh.call("complete", obj{"delivery": evFresh["id"], "summary": "Fresh recovery", "stance": "propose"})
				info := r.call("read", obj{"ref": discID})
				if int(info["round"].(float64)) != 2 || info["state"] != "running" {
					t.Fatalf("%s: expected round 2 running, got %+v", mode, info)
				}
			})
		}
	})

	t.Run("block_hold_retry_release_handoff", func(t *testing.T) {
		r, h, _ := setupDiscussion(t)
		started := r.call("discuss.start", obj{
			"title":      "Hold Retry Release",
			"topic":      "block -> hold -> retry -> release must recycle cleanly.",
			"max_rounds": 2,
			"participants": []obj{
				{"key": "agy", "agent": "agy"},
				{"key": "peer", "agent": "pi"},
			},
		})
		teamID := started["team"].(string)
		r.tick()
		var agyLaunch Launch
		for _, l := range h.launches {
			if l.Provider == "agy" {
				agyLaunch = l
			}
		}
		wAgy := r.worker(agyLaunch)
		wAgy.call("event", obj{"kind": "start", "session": "a1", "turn": "t1", "text": agyLaunch.Prompt})
		evAgy := wAgy.take()
		wAgy.call("block", obj{"delivery": evAgy["id"], "text": "paused"})
		wAgy.call("event", obj{"kind": "stop", "session": "a1", "turn": "t1"})

		// Hold BEFORE retry -> retry -> pane stays open while held -> release -> recycles!
		r.call("hold", obj{"agent": agyLaunch.Member})
		r.call("retry", obj{"task": evAgy["task"]})
		r.tick()
		if len(h.closed) != 0 {
			t.Fatalf("closed held worker: %v", h.closed)
		}
		r.call("release", obj{"agent": agyLaunch.Member})
		r.tick()
		if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
			m := tx.member(agyLaunch.Member)
			if m.ExitAfter == 0 {
				t.Fatalf("expected ExitAfter armed after release (ExitTask=%q)", m.ExitTask)
			}
			m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
			tx.dirty = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		r.tick()
		r.tick()
		if len(h.launches) != 3 {
			t.Fatalf("expected fresh launch after release, got %d launches", len(h.launches))
		}
	})
}

type failingWakeHost struct {
	discussionHost
	failWake bool
}

func (h *failingWakeHost) Wake(ctx context.Context, provider, session, prompt string) error {
	if h.failWake {
		return errors.New("codex queue busy")
	}
	return h.discussionHost.Wake(ctx, provider, session, prompt)
}

func TestDiscussionCodexLateWakeReceiptClearsBlockedAndDualBlockReasonUpdates(t *testing.T) {
	t.Run("codex_late_wake_receipt", func(t *testing.T) {
		d := t.TempDir()
		h := &failingWakeHost{}
		b, err := Open(filepath.Join(d, "state.db"), h)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = b.Close() })
		r := client{t, b, Request{Root: "s1", Directory: d, MainAgent: "pi"}}
		started := r.call("discuss.start", obj{
			"title":      "Codex Late Receipt",
			"topic":      "Verify late wake confirmation clears discussion.blocked.",
			"max_rounds": 2,
			"participants": []obj{
				{"key": "cx", "agent": "codex"},
				{"key": "peer", "agent": "pi"},
			},
		})
		discID := started["discussion"].(string)
		r.tick()
		var cxLaunch, peerLaunch Launch
		for _, l := range h.launches {
			if l.Provider == "codex" {
				cxLaunch = l
			} else {
				peerLaunch = l
			}
		}
		wCx := r.worker(cxLaunch)
		wPeer := r.worker(peerLaunch)
		wCx.call("event", obj{"kind": "start", "session": "cx-thread", "turn": "r1", "text": cxLaunch.Prompt})
		evCx1 := wCx.take()
		confirmAllRequired(wCx, evCx1)
		wCx.call("complete", obj{"delivery": evCx1["id"], "summary": "R1 cx", "stance": "propose"})
		wCx.call("event", obj{"kind": "stop", "session": "cx-thread", "turn": "r1"})

		evPeer1 := wPeer.take()
		confirmAllRequired(wPeer, evPeer1)
		// Fail Codex wake for Round 2!
		h.failWake = true
		wPeer.call("complete", obj{"delivery": evPeer1["id"], "summary": "R1 peer", "stance": "concerns"})

		// Tick queues R2, Wake fails -> awaits result -> discussion blocked!
		r.tick()
		r.tick()
		if info := r.call("read", obj{"ref": discID}); info["state"] != "blocked" {
			t.Fatalf("expected blocked after Codex wake failure, got %+v", info)
		}

		// Codex receives the original delivery late (without retry) -> confirmDelivery must clear blocked & retire discussion.blocked!
		wCx.r.CodexThread = "cx-thread"
		evCx2 := wCx.take()
		if info := r.call("read", obj{"ref": discID}); info["state"] != "running" {
			t.Fatalf("expected running after late receipt confirmDelivery, got %+v", info)
		}
		confirmAllRequired(wCx, evCx2)
		wCx.call("complete", obj{"delivery": evCx2["id"], "summary": "R2 cx agree", "stance": "agree"})
		wPeer.call("next", nil)
		evPeer2 := wPeer.take()
		confirmAllRequired(wPeer, evPeer2)
		wPeer.call("complete", obj{"delivery": evPeer2["id"], "summary": "R2 peer agree", "stance": "agree"})

		evs := events(r.call("receive", nil))
		if len(evs) != 1 || evs[0].(obj)["type"] != "discussion.converged" {
			t.Fatalf("expected only discussion.converged (no stale discussion.blocked), got %+v", evs)
		}
	})

	t.Run("parallel_dual_block_updates_reason_in_both_orders", func(t *testing.T) {
		for _, recoverFirst := range []string{"a", "b"} {
			t.Run("recover_"+recoverFirst, func(t *testing.T) {
				r, h, _ := setupDiscussion(t)
				started := r.call("discuss.start", obj{
					"title":      "Dual Block Reason",
					"topic":      "Reason must track remaining blocked participant.",
					"max_rounds": 2,
					"participants": []obj{
						{"key": "a", "agent": "pi"},
						{"key": "b", "agent": "pi"},
					},
				})
				discID := started["discussion"].(string)
				r.tick()
				wA, wB := r.worker(h.launches[0]), r.worker(h.launches[1])
				evA, evB := wA.take(), wB.take()
				wA.call("block", obj{"delivery": evA["id"], "text": "alpha issue"})
				wB.call("block", obj{"delivery": evB["id"], "text": "beta issue"})

				if recoverFirst == "b" {
					r.call("retry", obj{"task": evB["task"]})
					info := r.call("read", obj{"ref": discID})
					if info["state"] != "blocked" || !strings.Contains(info["reason"].(string), "alpha issue") {
						t.Fatalf("after retrying b, reason should point to still-blocked a: %+v", info)
					}
				} else {
					r.call("retry", obj{"task": evA["task"]})
					info := r.call("read", obj{"ref": discID})
					if info["state"] != "blocked" || !strings.Contains(info["reason"].(string), "beta issue") {
						t.Fatalf("after retrying a, reason should point to still-blocked b: %+v", info)
					}
				}
			})
		}
	})
}

func TestDiscussionCancelAfterConvergenceClearsSummaryAndRejectsSummaryNUL(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Cancel Summary And NUL",
		"topic":      "Verify cancel clears SummaryRef and summary rejects NUL.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)
	teamID := started["team"].(string)
	r.tick()
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	ev1, ev2 := w1.take(), w2.take()

	// #7: summary containing NUL byte alongside valid result_ref must be rejected!
	draft := w1.call("result.prepare", nil)
	if err := os.WriteFile(draft["path"].(string), []byte("Clean valid markdown body.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	confirmAllRequired(w1, ev1)
	r.t.Log("testing NUL summary rejection with valid result_ref")
	w1.bad("complete", obj{"delivery": ev1["id"], "summary": "bad\x00summary", "result_ref": draft["result_ref"], "stance": "propose"})

	// Complete cleanly so Round 1 & Round 2 converge.
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "Clean summary", "result_ref": draft["result_ref"], "stance": "propose"})
	confirmAllRequired(w2, ev2)
	w2.call("complete", obj{"delivery": ev2["id"], "summary": "Peer R1", "stance": "propose"})
	r.tick()
	for _, w := range []client{w1, w2} {
		w.call("next", nil)
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "Agree", "stance": "agree"})
	}
	convInfo := r.call("read", obj{"ref": discID})
	oldSumRef := convInfo["summary_ref"].(string)

	// #6: Cancel after convergence must clear SummaryRef (moving it to summary_history) and keep historical doc state "converged".
	r.call("discuss.cancel", obj{"discussion": discID})
	afterCancel := r.call("read", obj{"ref": discID})
	if afterCancel["summary_ref"] != nil && afterCancel["summary_ref"] != "" {
		t.Fatalf("expected summary_ref cleared after cancel, got %+v", afterCancel["summary_ref"])
	}
	fullCancelled := r.call("read", obj{"ref": discID, "view": "full"})
	if fullCancelled["ref"] == oldSumRef {
		t.Fatalf("read(full) after cancel served stale converged summary %s", oldSumRef)
	}
	snap, err := r.b.WatchDashboard(context.Background(), teamID, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range snap.Documents {
		if doc.Ref == oldSumRef && doc.State != "converged" {
			t.Fatalf("historical summary doc state overwritten to %q, want converged", doc.State)
		}
	}
}

func TestManualStartDuringAwaitingPlanOrResultSetsTakenOver(t *testing.T) {
	for _, provider := range []string{"claude", "agy"} {
		for _, mode := range []string{"awaiting_plan", "awaiting_result"} {
			t.Run(provider+"/"+mode, func(t *testing.T) {
				r, h, _ := setupDiscussion(t)
				started := r.call("discuss.start", obj{
					"title":      "Manual Takeover While Awaiting",
					"topic":      "Manual start during " + mode + " must protect pane from recycle.",
					"max_rounds": 2,
					"participants": []obj{
						{"key": "manual", "agent": provider},
						{"key": "peer", "agent": "pi"},
					},
				})
				teamID := started["team"].(string)
				r.tick()
				var targetLaunch Launch
				for _, l := range h.launches {
					if l.Provider == provider {
						targetLaunch = l
					}
				}
				w := r.worker(targetLaunch)
				w.call("event", obj{"kind": "start", "session": "s1", "turn": "t1", "text": targetLaunch.Prompt})
				ev := w.take()
				confirmAllRequired(w, ev)
				if mode == "awaiting_plan" {
					w.call("event", obj{"kind": "stop", "session": "s1", "turn": "t1", "text": "Forgot stance"})
				} else {
					w.call("event", obj{"kind": "stop", "session": "s1", "turn": "t1", "text": ""})
					if provider == "agy" {
						// agy requests one continuation before entering awaiting_result.
						w.call("event", obj{"kind": "stop", "session": "s1", "turn": "t1", "text": ""})
					}
				}
				taskInfo := r.call("read", obj{"ref": ev["task"]})
				if taskInfo["state"] != mode {
					t.Fatalf("expected task state %s, got %+v", mode, taskInfo)
				}

				// User sends a manual prompt (no Agenta delivery marker) while task is in awaiting_plan/awaiting_result.
				w.call("event", obj{"kind": "start", "session": "s1", "turn": "manual-1", "text": "User taking over manually"})
				w.call("event", obj{"kind": "stop", "session": "s1", "turn": "manual-1", "text": "Manual answer"})

				// Parent retries the task; because the user took over the pane, it must NOT be recycled/closed.
				r.call("retry", obj{"task": ev["task"]})
				r.tick()
				if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
					m := tx.member(targetLaunch.Member)
					if m.ExitAfter != 0 {
						m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
					}
					tx.dirty = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				r.tick()
				r.tick()
				if len(h.closed) != 0 {
					t.Fatalf("%s/%s: taken-over pane was closed on retry: %v", provider, mode, h.closed)
				}
				w.call("read", obj{"ref": "self"})
			})
		}
	}
}

type crashBeforeWakeHost struct {
	discussionHost
	wakeErr   error
	wakeCount int
}

func (h *crashBeforeWakeHost) Wake(ctx context.Context, provider, session, prompt string) error {
	h.wakeCount++
	if h.wakeErr != nil {
		return h.wakeErr
	}
	return h.discussionHost.Wake(ctx, provider, session, prompt)
}

func TestCodexUncertainDeliveryCrashRecovery(t *testing.T) {
	for _, recovery := range []string{"late_receipt", "retry"} {
		t.Run(recovery, func(t *testing.T) {
			d := t.TempDir()
			dbPath := filepath.Join(d, "state.db")
			h1 := &crashBeforeWakeHost{}
			b1, err := Open(dbPath, h1)
			if err != nil {
				t.Fatal(err)
			}
			r1 := client{t, b1, Request{Root: "s1", Directory: d, MainAgent: "pi"}}
			started := r1.call("discuss.start", obj{
				"title":      "Codex Crash Recovery",
				"topic":      "Daemon crash while Round 2 delivery is delivering must recover cleanly.",
				"max_rounds": 2,
				"participants": []obj{
					{"key": "cx", "agent": "codex"},
					{"key": "peer", "agent": "pi"},
				},
			})
			teamID := started["team"].(string)
			discID := started["discussion"].(string)
			r1.tick()
			var cxLaunch, peerLaunch Launch
			for _, l := range h1.launches {
				if l.Provider == "codex" {
					cxLaunch = l
				} else {
					peerLaunch = l
				}
			}
			wCx1 := r1.worker(cxLaunch)
			wPeer1 := r1.worker(peerLaunch)
			wCx1.call("event", obj{"kind": "start", "session": "cx-thread", "turn": "r1", "text": cxLaunch.Prompt})
			evCx1 := wCx1.take()
			confirmAllRequired(wCx1, evCx1)
			wCx1.call("complete", obj{"delivery": evCx1["id"], "summary": "R1 cx", "stance": "propose"})
			wCx1.call("event", obj{"kind": "stop", "session": "cx-thread", "turn": "r1"})

			evPeer1 := wPeer1.take()
			confirmAllRequired(wPeer1, evPeer1)
			wPeer1.call("complete", obj{"delivery": evPeer1["id"], "summary": "R1 peer", "stance": "concerns"})

			// Tick assigns Round 2 and commits delivery state='delivering' with a.Current=m.ID;
			// closing the broker before Codex reports start/receive simulates a daemon crash
			// between wake()'s DB commit and Codex confirming queue delivery.
			r1.tick()
			var r2TaskID, r2MsgID string
			if err := b1.update(context.Background(), teamID, func(tx *transaction) error {
				a := tx.member(cxLaunch.Member)
				if a.Active == "" || a.Current == "" {
					t.Fatalf("expected Codex assigned to Round 2 in delivering state, got Active=%q Current=%q", a.Active, a.Current)
				}
				m, err := tx.message(a.Current)
				if err != nil {
					return err
				}
				if m.State != "delivering" {
					t.Fatalf("expected Round 2 delivery in delivering state before crash, got %q", m.State)
				}
				r2TaskID = a.Active
				r2MsgID = m.ID
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := b1.Close(); err != nil {
				t.Fatal(err)
			}

			// Reopen broker: Open() converts delivering -> uncertain and recover() must unblock/surface it.
			h2 := &crashBeforeWakeHost{}
			b2, err := Open(dbPath, h2)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = b2.Close() })
			r2 := client{t, b2, Request{Root: "s1", Directory: d, MainAgent: "pi"}}
			wCx2 := r2.worker(cxLaunch)
			wCx2.r.CodexThread = "cx-thread"
			wPeer2 := r2.worker(peerLaunch)

			taskBefore := r2.call("read", obj{"ref": r2TaskID})
			if taskBefore["state"] != "awaiting_result" || taskBefore["delivery"] != "uncertain" {
				t.Fatalf("expected recovered task in awaiting_result/uncertain, got %+v", taskBefore)
			}
			discBefore := r2.call("read", obj{"ref": discID})
			if discBefore["state"] != "blocked" {
				t.Fatalf("expected discussion blocked after uncertain crash recovery, got %+v", discBefore)
			}
			// Ticking must NOT auto-replay Wake while uncertain.
			r2.tick()
			if h2.wakeCount != 0 {
				t.Fatalf("expected zero auto-replayed wakes for uncertain delivery, got %d", h2.wakeCount)
			}

			if recovery == "retry" {
				blockedEv := r2.take()
				if blockedEv["type"] != "discussion.blocked" {
					t.Fatalf("expected discussion.blocked notice, got %+v", blockedEv)
				}
				r2.call("retry", obj{"task": r2TaskID})
				r2.tick()
				if h2.wakeCount != 1 {
					t.Fatalf("expected explicit retry to wake Codex once, got %d", h2.wakeCount)
				}
				evCx2 := wCx2.take()
				if evCx2["id"] == r2MsgID {
					t.Fatalf("retry should issue a fresh delivery, got old %s", r2MsgID)
				}
				confirmAllRequired(wCx2, evCx2)
				wCx2.call("complete", obj{"delivery": evCx2["id"], "summary": "R2 retried", "stance": "agree"})
			} else {
				// Late receipt of original delivery recovers without retry and retires discussion.blocked.
				evCx2 := wCx2.take()
				if evCx2["id"] != r2MsgID {
					t.Fatalf("expected original delivery %s on late receipt, got %v", r2MsgID, evCx2["id"])
				}
				if info := r2.call("read", obj{"ref": discID}); info["state"] != "running" {
					t.Fatalf("expected discussion running after late receipt, got %+v", info)
				}
				confirmAllRequired(wCx2, evCx2)
				wCx2.call("complete", obj{"delivery": evCx2["id"], "summary": "R2 late", "stance": "agree"})
			}

			wPeer2.call("next", nil)
			evPeer2 := wPeer2.take()
			confirmAllRequired(wPeer2, evPeer2)
			wPeer2.call("complete", obj{"delivery": evPeer2["id"], "summary": "R2 peer", "stance": "agree"})

			evs := events(r2.call("receive", nil))
			if len(evs) != 1 || evs[0].(obj)["type"] != "discussion.converged" {
				t.Fatalf("%s: expected only discussion.converged, got %+v", recovery, evs)
			}
		})
	}
}

func TestDiscussionRejectsNULAndInvalidUTF8InInputsAndRole(t *testing.T) {
	r, _, _ := setupDiscussion(t)
	r.bad("discuss.start", obj{
		"title": "NUL Role Test",
		"topic": "Clean topic",
		"participants": []obj{
			{"key": "a", "agent": "pi", "role": "bad\x00role"},
			{"key": "b", "agent": "pi"},
		},
	})
	r.bad("discuss.start", obj{
		"title": "NUL Focus Test",
		"topic": "Clean topic",
		"participants": []obj{
			{"key": "a", "agent": "pi", "focus": "bad\x00focus"},
			{"key": "b", "agent": "pi"},
		},
	})
	r.bad("discuss.start", obj{
		"title": "NUL Topic Test",
		"topic": "bad\x00topic",
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	// Direct choke-point check for raw invalid UTF-8, NUL, empty, and oversized bodies.
	tx := &transaction{team: &team{Documents: map[string]document{}}, files: map[string]string{}}
	for _, badBody := range []string{"", "   \n", "has\x00nul", string([]byte{0xff, 0xfe})} {
		if err := tx.stageDiscussionDoc(document{Ref: "f1", Path: "discussions/t/d/f1/topic.md"}, badBody); err == nil {
			t.Fatalf("stageDiscussionDoc accepted invalid body %q", badBody)
		}
	}
	started := r.call("discuss.start", obj{
		"title": "Valid Discussion",
		"topic": "Clean topic",
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	// Verify valid discussion's topic is readable via markdown.Read without error.
	readFull := r.call("read", obj{"ref": started["discussion"], "view": "full"})
	if text, ok := readFull["text"].(string); !ok || !strings.Contains(text, "Clean topic") {
		t.Fatalf("unexpected topic body: %+v", readFull)
	}
	list := r.call("discuss.list", nil)["discussions"].([]any)
	if len(list) != 1 {
		t.Fatalf("expected only 1 valid discussion persisted, got %d", len(list))
	}
}

func TestLateReceiveAfterEmptyStopClearsDiscussionBlockedAndPreservesPeerBlock(t *testing.T) {
	t.Run("single_blocker_retires_alert_and_resumes", func(t *testing.T) {
		r, h, _ := setupDiscussion(t)
		started := r.call("discuss.start", obj{
			"title":      "Late Receive Empty Stop",
			"topic":      "Late receive after blank stop must clear discussion.blocked.",
			"max_rounds": 2,
			"participants": []obj{
				{"key": "a", "agent": "pi"},
				{"key": "b", "agent": "pi"},
			},
		})
		discID := started["discussion"].(string)
		r.tick()
		wA, wB := r.worker(h.launches[0]), r.worker(h.launches[1])
		// Matching start + blank stop BEFORE receive puts task A into awaiting_result and blocks discussion.
		wA.call("event", obj{"kind": "start", "session": "sA", "turn": "tA1", "text": h.launches[0].Prompt})
		wA.call("event", obj{"kind": "stop", "session": "sA", "turn": "tA1", "text": ""})
		if info := r.call("read", obj{"ref": discID}); info["state"] != "blocked" {
			t.Fatalf("expected blocked after blank stop, got %+v", info)
		}

		// Late receive accepts the delivery -> must clear awaiting_result reason, restore discussion to running, and retire stale discussion.blocked!
		evA := wA.take()
		taskA := r.call("read", obj{"ref": evA["task"]})
		if taskA["state"] != "running" || taskA["reason"] != "" {
			t.Fatalf("expected task A running with empty reason after receive, got %+v", taskA)
		}
		if info := r.call("read", obj{"ref": discID}); info["state"] != "running" || info["reason"] != nil {
			t.Fatalf("expected discussion running with cleared reason after late receive, got %+v", info)
		}

		confirmAllRequired(wA, evA)
		wA.call("complete", obj{"delivery": evA["id"], "summary": "A R1", "stance": "propose"})
		evB := wB.take()
		confirmAllRequired(wB, evB)
		wB.call("complete", obj{"delivery": evB["id"], "summary": "B R1", "stance": "propose"})
		r.tick()
		for _, w := range []client{wA, wB} {
			w.call("next", nil)
			ev := w.take()
			confirmAllRequired(w, ev)
			w.call("complete", obj{"delivery": ev["id"], "summary": "Agree", "stance": "agree"})
		}

		evs := events(r.call("receive", nil))
		if len(evs) != 1 || evs[0].(obj)["type"] != "discussion.converged" {
			t.Fatalf("expected only discussion.converged (no stale discussion.blocked), got %+v", evs)
		}
	})

	t.Run("preserves_independent_peer_block", func(t *testing.T) {
		r, h, _ := setupDiscussion(t)
		started := r.call("discuss.start", obj{
			"title":      "Late Receive Peer Block",
			"topic":      "Late receive on A must preserve independent block on B.",
			"max_rounds": 2,
			"participants": []obj{
				{"key": "a", "agent": "pi"},
				{"key": "b", "agent": "pi"},
			},
		})
		discID := started["discussion"].(string)
		r.tick()
		wA, wB := r.worker(h.launches[0]), r.worker(h.launches[1])
		wA.call("event", obj{"kind": "start", "session": "sA", "turn": "tA1", "text": h.launches[0].Prompt})
		wA.call("event", obj{"kind": "stop", "session": "sA", "turn": "tA1", "text": ""})
		evB := wB.take()
		wB.call("block", obj{"delivery": evB["id"], "text": "peer b failure"})

		// A accepts its delivery late -> discussion must STAY blocked pointing to peer B, and peer B's alert must remain queued.
		_ = wA.take()
		info := r.call("read", obj{"ref": discID})
		if info["state"] != "blocked" || !strings.Contains(info["reason"].(string), "peer b failure") {
			t.Fatalf("expected discussion still blocked by peer B, got %+v", info)
		}
		evs := events(r.call("receive", nil))
		if len(evs) != 1 || !strings.Contains(evs[0].(obj)["text"].(string), "peer b failure") {
			t.Fatalf("expected only peer B's discussion.blocked alert, got %+v", evs)
		}
	})
}

func TestDiscussionRejectsInvalidRawUTF8JSONAndPreservesLegitimateReplacementChar(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	rawCall := func(method string, raw []byte) (any, error) {
		req := r.r
		req.Method = method
		req.Params = json.RawMessage(raw)
		return r.b.Handle(context.Background(), req)
	}

	// Raw malformed UTF-8 bytes in topic, focus, and role must be rejected before json.Unmarshal turns them into U+FFFD.
	badPayloads := [][]byte{
		append(append([]byte(`{"title":"Raw UTF8 Topic","topic":"bad`), 0xff), []byte(`topic","participants":[{"key":"a","agent":"pi"},{"key":"b","agent":"pi"}]}`)...),
		append(append([]byte(`{"title":"Raw UTF8 Focus","topic":"ok","participants":[{"key":"a","agent":"pi","focus":"bad`), 0xff), []byte(`focus"},{"key":"b","agent":"pi"}]}`)...),
		append(append([]byte(`{"title":"Raw UTF8 Role","topic":"ok","participants":[{"key":"a","agent":"pi","role":"bad`), 0xff), []byte(`role"},{"key":"b","agent":"pi"}]}`)...),
	}
	for i, payload := range badPayloads {
		if _, err := rawCall("discuss.start", payload); err == nil {
			t.Fatalf("bad raw UTF-8 payload #%d should have failed", i)
		}
	}
	// Verify zero discussions were persisted on rejection.
	if list := r.call("discuss.list", nil)["discussions"].([]any); len(list) != 0 {
		t.Fatalf("rejected raw UTF-8 calls mutated state: %+v", list)
	}

	// Legitimate U+FFFD replacement character in valid UTF-8 MUST still be accepted.
	okRaw := []byte(`{"title":"Legit Replacement","topic":"Check ` + "\uFFFD" + ` marker","max_rounds":2,"participants":[{"key":"a","agent":"pi","role":"role-` + "\uFFFD" + `","focus":"focus-` + "\uFFFD" + `"},{"key":"b","agent":"pi"}]}`)
	startedAny, err := rawCall("discuss.start", okRaw)
	if err != nil {
		t.Fatalf("legitimate U+FFFD should succeed, got err: %v", err)
	}
	discID := startedAny.(object)["discussion"].(string)

	// Run discussion to convergence so we can test discuss.continue raw UTF-8 rejection & legitimate U+FFFD.
	r.tick()
	w1, w2 := r.worker(h.launches[0]), r.worker(h.launches[1])
	for round := range 2 {
		for _, w := range []client{w1, w2} {
			if round > 0 {
				w.call("next", nil)
			}
			ev := w.take()
			confirmAllRequired(w, ev)
			stance := "propose"
			if round > 0 {
				stance = "agree"
			}
			w.call("complete", obj{"delivery": ev["id"], "summary": "ok", "stance": stance})
		}
		if round == 0 {
			r.tick()
		}
	}

	badGuidance := append(append([]byte(`{"discussion":"`+discID+`","guidance":"bad`), 0xff), []byte(`guidance","rounds":1}`)...)
	if _, err := rawCall("discuss.continue", badGuidance); err == nil {
		t.Fatal("raw invalid UTF-8 guidance should have failed")
	}
	if info := r.call("read", obj{"ref": discID}); info["state"] != "converged" {
		t.Fatalf("rejected continue mutated discussion state: %+v", info)
	}
	okGuidance := []byte(`{"discussion":"` + discID + `","guidance":"Legit ` + "\uFFFD" + ` guidance","rounds":1}`)
	if _, err := rawCall("discuss.continue", okGuidance); err != nil {
		t.Fatalf("legitimate U+FFFD guidance should succeed, got err: %v", err)
	}
}

func TestNativeUnboundFirstDeliveryRestartRecoveryAndRetry(t *testing.T) {
	for _, provider := range []string{"codex", "claude"} {
		for _, mode := range []string{
			"late_receipt",
			"retry_fresh_launch",
			"retry_honors_hold",
			"manual_start_before_retry",
			"manual_start_during_grace",
		} {
			t.Run(provider+"/"+mode, func(t *testing.T) {
				d := t.TempDir()
				dbPath := filepath.Join(d, "state.db")
				h1 := &crashBeforeWakeHost{}
				b1, err := Open(dbPath, h1)
				if err != nil {
					t.Fatal(err)
				}
				r1 := client{t, b1, Request{Root: "s1", Directory: d, MainAgent: "pi"}}
				started := r1.call("discuss.start", obj{
					"title":      "Native Unbound First Launch",
					"topic":      "First native pane without bound Session must recover on restart and retry.",
					"max_rounds": 2,
					"participants": []obj{
						{"key": "nat", "agent": provider},
						{"key": "peer", "agent": "pi"},
					},
				})
				teamID := started["team"].(string)
				discID := started["discussion"].(string)
				// Tick launches both workers; peer accepts its delivery cleanly while the
				// native worker stays in 'delivering' with empty Session before restart.
				r1.tick()
				var natLaunch, peerLaunch Launch
				for _, l := range h1.launches {
					if l.Provider == provider {
						natLaunch = l
					} else {
						peerLaunch = l
					}
				}
				r1.worker(peerLaunch).take()
				if err := b1.Close(); err != nil {
					t.Fatal(err)
				}

				// Reopen daemon: Open() turns delivering -> uncertain, recover() marks awaiting_result & blocks discussion.
				h2 := &crashBeforeWakeHost{}
				b2, err := Open(dbPath, h2)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = b2.Close() })
				r2 := client{t, b2, Request{Root: "s1", Directory: d, MainAgent: "pi"}}
				wNat := r2.worker(natLaunch)
				wPeer := r2.worker(peerLaunch)

				before := r2.call("read", obj{"ref": natLaunch.Task})
				if before["state"] != "awaiting_result" || before["delivery"] != "uncertain" {
					t.Fatalf("expected awaiting_result/uncertain on unbound first %s restart, got %+v", provider, before)
				}
				if info := r2.call("read", obj{"ref": discID}); info["state"] != "blocked" {
					t.Fatalf("expected discussion blocked after restart, got %+v", info)
				}

				assertPaneProtectedAndUnbound := func() {
					t.Helper()
					// Advance any timer past the 3-second grace window and tick repeatedly.
					if err := b2.update(context.Background(), teamID, func(tx *transaction) error {
						m := tx.member(natLaunch.Member)
						if m.Session != "" {
							t.Fatalf("manual unmarked start must not bind unrelated session, got %q", m.Session)
						}
						if m.ExitAfter != 0 {
							m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
							tx.dirty = true
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					r2.tick()
					r2.tick()
					if len(h2.closed) != 0 {
						t.Fatalf("manual interactive %s pane was closed past grace expiry: %v", provider, h2.closed)
					}
					if len(h2.launches) != 0 {
						t.Fatalf("manual interactive %s pane should not spawn replacement launch: %d", provider, len(h2.launches))
					}
					// The unrelated manual session must NOT gain delivery authority to complete the task via stop.
					wNat.call("event", obj{"kind": "stop", "session": "user-manual", "turn": "manual-1", "text": "manual answer"})
					if got := r2.call("read", obj{"ref": natLaunch.Task}); got["state"] == "done" {
						t.Fatalf("manual session gained delivery authority and completed task: %+v", got)
					}
				}

				switch mode {
				case "late_receipt":
					if provider == "codex" {
						wNat.r.CodexThread = "cx-late-thread"
					} else {
						wNat.r.ClaudeSession = "cl-late-session"
					}
					evNat := wNat.take()
					if info := r2.call("read", obj{"ref": discID}); info["state"] != "running" {
						t.Fatalf("expected discussion running after late receipt, got %+v", info)
					}
					confirmAllRequired(wNat, evNat)
					wNat.call("complete", obj{"delivery": evNat["id"], "summary": "Late R1", "stance": "propose"})
				case "retry_fresh_launch":
					r2.call("retry", obj{"task": natLaunch.Task})
					// Old delivery must be fenced.
					wNat.bad("complete", obj{"delivery": before["message"], "summary": "stale", "stance": "propose"})
					r2.tick()
					// Advance idle handoff timer and verify fresh pane launches!
					if err := b2.update(context.Background(), teamID, func(tx *transaction) error {
						m := tx.member(natLaunch.Member)
						if m.ExitAfter == 0 {
							t.Fatalf("expected ExitAfter armed for unbound %s retry (ExitTask=%q State=%q)", provider, m.ExitTask, tx.task(natLaunch.Task).State)
						}
						m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
						tx.dirty = true
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					r2.tick()
					r2.tick()
					if len(h2.launches) != 1 || h2.launches[0].Provider != provider {
						t.Fatalf("expected fresh %s launch after unbound retry, got launches=%+v", provider, h2.launches)
					}
					wFresh := r2.worker(h2.launches[0])
					evFresh := wFresh.take()
					confirmAllRequired(wFresh, evFresh)
					wFresh.call("complete", obj{"delivery": evFresh["id"], "summary": "Fresh R1", "stance": "propose"})
				case "retry_honors_hold":
					r2.call("hold", obj{"agent": natLaunch.Member})
					r2.call("retry", obj{"task": natLaunch.Task})
					r2.tick()
					if len(h2.closed) != 0 || len(h2.launches) != 0 {
						t.Fatalf("held unbound %s pane should not recycle: closed=%v launches=%d", provider, h2.closed, len(h2.launches))
					}
					r2.call("release", obj{"agent": natLaunch.Member})
					r2.tick()
					if err := b2.update(context.Background(), teamID, func(tx *transaction) error {
						m := tx.member(natLaunch.Member)
						if m.ExitAfter == 0 {
							t.Fatalf("expected ExitAfter armed after releasing hold on unbound %s", provider)
						}
						m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
						tx.dirty = true
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					r2.tick()
					r2.tick()
					if len(h2.launches) != 1 {
						t.Fatalf("expected fresh launch after releasing hold, got %d", len(h2.launches))
					}
				case "manual_start_before_retry":
					// Real unmarked native start hook before retry must protect the pane without binding Session.
					wNat.call("event", obj{"kind": "start", "session": "user-manual", "turn": "manual-1", "text": "help me debug this"})
					r2.call("retry", obj{"task": natLaunch.Task})
					r2.tick()
					assertPaneProtectedAndUnbound()
				case "manual_start_during_grace":
					// Retry arms the 3s close timer; real unmarked native start hook during grace must cancel closure.
					r2.call("retry", obj{"task": natLaunch.Task})
					r2.tick()
					if err := b2.update(context.Background(), teamID, func(tx *transaction) error {
						if tx.member(natLaunch.Member).ExitAfter == 0 {
							t.Fatalf("expected ExitAfter armed for %s before manual prompt during grace", provider)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					wNat.call("event", obj{"kind": "start", "session": "user-manual", "turn": "manual-1", "text": "wait stop closing my pane"})
					if err := b2.update(context.Background(), teamID, func(tx *transaction) error {
						m := tx.member(natLaunch.Member)
						if m.ExitAfter != 0 || m.ExitTask != "" || !m.TakenOver {
							t.Fatalf("manual start during grace did not cancel closure: TakenOver=%v ExitTask=%q ExitAfter=%d", m.TakenOver, m.ExitTask, m.ExitAfter)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					assertPaneProtectedAndUnbound()
				}
				_ = wPeer
			})
		}
	}
}

type nthLaunchInterruptHost struct {
	*restartWorkerHost
	targetLaunch int
}

func (h *nthLaunchInterruptHost) Start(ctx context.Context, launch Launch) (string, string, error) {
	if len(h.launches)+1 != h.targetLaunch {
		return h.fakeHost.Start(ctx, launch)
	}
	return h.restartWorkerHost.Start(ctx, launch)
}

func TestDiscussionInterruptedLaunchRecoveryWithPeerBlock(t *testing.T) {
	for _, action := range []string{"confirm_pane", "retry", "cancel"} {
		t.Run(action, func(t *testing.T) {
			root, host, db := setup(t)
			base := &restartWorkerHost{fakeHost: host, panePID: 456}
			controller := &nthLaunchInterruptHost{restartWorkerHost: base, targetLaunch: 2}
			root.b.host = controller
			started := root.call("discuss.start", obj{
				"title":      "Interrupted Launch Discussion",
				"topic":      "Crash during Start must block discussion and emit discussion.blocked.",
				"max_rounds": 2,
				"participants": []obj{
					{"key": "a", "agent": "pi"},
					{"key": "b", "agent": "agy"},
				},
			})
			discID := started["discussion"].(string)
			controller.paneTeam = "session:" + started["team"].(string)
			// Crash right when the second participant ("agy") is inside Start();
			// participant "a" has already accepted its delivery cleanly.
			var evA obj
			controller.interrupt = func() {
				evA = root.worker(host.launches[0]).take()
				if err := root.b.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := root.b.Tick(t.Context()); err == nil {
				t.Fatal("expected broker close during Start to fail Tick")
			}
			controller.interrupt = nil

			reopened, err := Open(db, controller)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			root.b = reopened

			// Discussion MUST report blocked (not running) and queue discussion.blocked!
			info := root.call("read", obj{"ref": discID})
			if info["state"] != "blocked" || !strings.Contains(info["reason"].(string), launchUncertainReason) {
				t.Fatalf("expected discussion blocked with launchUncertainReason, got %+v", info)
			}
			list := root.call("discuss.list", nil)["discussions"].([]any)
			if list[0].(obj)["state"] != "blocked" {
				t.Fatalf("discuss.list did not report blocked: %+v", list[0])
			}

			launchA, launchB := host.launches[0], host.launches[1]
			wA, wB := root.worker(launchA), root.worker(launchB)

			switch action {
			case "confirm_pane":
				// Also test preserving an independent peer block on A when B confirms its pane!
				wA.call("block", obj{"delivery": evA["id"], "text": "peer a independent block"})
				pane := obj{"block": "block:replacement", "pid": controller.panePID, "proof": launchB.PaneProof}
				if got := wB.call("worker.pane", pane); got["status"] != "registered" {
					t.Fatalf("expected registered pane, got %+v", got)
				}
				// B's uncertain launch is resolved, so reason must now point to still-blocked A.
				afterConfirm := root.call("read", obj{"ref": discID})
				if afterConfirm["state"] != "blocked" || !strings.Contains(afterConfirm["reason"].(string), "peer a independent block") {
					t.Fatalf("expected peer A block preserved after B pane confirmed, got %+v", afterConfirm)
				}
				// Only A's discussion.blocked should remain in root inbox (B's was retired).
				evs := events(root.call("receive", nil))
				if len(evs) != 1 || !strings.Contains(evs[0].(obj)["text"].(string), "peer a independent block") {
					t.Fatalf("expected only peer A discussion.blocked after B confirmed, got %+v", evs)
				}
			case "retry":
				evs := events(root.call("receive", nil))
				if len(evs) == 0 || evs[0].(obj)["type"] != "discussion.blocked" {
					t.Fatalf("expected discussion.blocked notice on interrupted launch, got %+v", evs)
				}
				root.call("retry", obj{"task": launchB.Task})
				wB.bad("receive", nil)
				afterRetry := root.call("read", obj{"ref": discID})
				if afterRetry["state"] != "running" {
					t.Fatalf("expected discussion running after retrying unconfirmed launch, got %+v", afterRetry)
				}
				root.tick()
				if len(host.launches) != 3 {
					t.Fatalf("expected fresh launch for B after retry, got %d", len(host.launches))
				}
			case "cancel":
				root.call("discuss.cancel", obj{"discussion": discID})
				evs := events(root.call("receive", nil))
				if len(evs) != 0 {
					t.Fatalf("cancel should retire queued discussion.blocked, got %+v", evs)
				}
			}
		})
	}
}

func TestDiscussionSuccessiveFailuresReplaceQueuedAlert(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Successive Failure Dedup",
		"topic":      "Successive failures on one execution must replace prior queued discussion.blocked.",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
	})
	_ = started
	r.tick()
	wA, wB := r.worker(h.launches[0]), r.worker(h.launches[1])
	// A does matching start + blank stop (queues awaiting_result discussion.blocked), then immediately goes offline!
	wA.call("event", obj{"kind": "start", "session": "sA", "turn": "tA", "text": h.launches[0].Prompt})
	wA.call("event", obj{"kind": "stop", "session": "sA", "turn": "tA", "text": ""})
	wA.call("offline", nil)
	// Peer B blocks independently.
	evB := wB.take()
	wB.call("block", obj{"delivery": evB["id"], "text": "peer b independent"})

	// Root drains inbox: must see ONLY 2 alerts (A's latest "worker exit", NOT the stale blank-stop alert, plus B's alert).
	evs := events(r.call("receive", nil))
	if len(evs) != 2 {
		t.Fatalf("expected 2 deduplicated discussion.blocked alerts (latest A + peer B), got %d: %+v", len(evs), evs)
	}
	var sawAExit, sawStaleBlank, sawPeerB bool
	for _, raw := range evs {
		txt := raw.(obj)["text"].(string)
		if strings.Contains(txt, "worker exit") {
			sawAExit = true
		}
		if strings.Contains(txt, "No visible final response") {
			sawStaleBlank = true
		}
		if strings.Contains(txt, "peer b independent") {
			sawPeerB = true
		}
	}
	if !sawAExit || sawStaleBlank || !sawPeerB {
		t.Fatalf("unexpected alert set (sawAExit=%v sawStaleBlank=%v sawPeerB=%v): %+v", sawAExit, sawStaleBlank, sawPeerB, evs)
	}
}

func TestDiscussionDebateModeReviseStancePeerContextAndSummaryTrajectory(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"team_title": "Dialectical Storage Debate",
		"title":      "Storage Engine Debate",
		"topic":      "Should we use SQLite WAL or embedded Pebble for team state?",
		"mode":       "debate",
		"max_rounds": 3,
		"participants": []obj{
			{"key": "arch", "agent": "pi", "focus": "Simplicity and operational footprint"},
			{"key": "backend", "agent": "pi", "focus": "Write concurrency and durability"},
			{"key": "reviewer", "agent": "pi", "focus": "Failure modes and edge cases"},
		},
	})
	discID := started["discussion"].(string)
	if started["mode"] != "debate" {
		t.Fatalf("expected mode=debate, got %v", started["mode"])
	}

	// Round 1 in debate mode runs ALL 3 participants in PARALLEL (independent theses).
	r.tick()
	if len(h.launches) != 3 {
		t.Fatalf("expected 3 parallel launches in debate R1, got %d", len(h.launches))
	}
	workerByKey := map[string]client{}
	r1Events := map[string]obj{}
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		pKey := ev["discussion"].(obj)["participant"].(string)
		workerByKey[pKey] = w
		r1Events[pKey] = ev
	}

	// Verify dialectical anti-relay instructions and peer roster metadata.
	archMeta := r1Events["arch"]["discussion"].(obj)
	peers, ok := archMeta["peers"].([]any)
	if !ok || len(peers) != 2 {
		t.Fatalf("expected 2 peers in discussion metadata, got %+v", archMeta["peers"])
	}
	archText := r1Events["arch"]["text"].(string)
	if !strings.Contains(archText, "Do NOT merely summarize") || !strings.Contains(archText, "backend") || !strings.Contains(archText, "reviewer") {
		t.Fatalf("expected anti-relay instructions and peer listing in R1 prompt:\n%s", archText)
	}

	// Round 1 rejects "revise" (only propose/agree/concerns/object allowed in R1).
	confirmAllRequired(workerByKey["arch"], r1Events["arch"])
	requireStanceError(t, workerByKey["arch"], obj{"delivery": r1Events["arch"]["id"], "summary": "R1 revise invalid", "stance": "revise"})
	workerByKey["arch"].call("complete", obj{"delivery": r1Events["arch"]["id"], "summary": "SQLite WAL keeps zero extra deps", "stance": "propose"})

	confirmAllRequired(workerByKey["backend"], r1Events["backend"])
	workerByKey["backend"].call("complete", obj{"delivery": r1Events["backend"]["id"], "summary": "SQLite write lock contention risk", "stance": "concerns"})

	confirmAllRequired(workerByKey["reviewer"], r1Events["reviewer"])
	workerByKey["reviewer"].call("complete", obj{"delivery": r1Events["reviewer"]["id"], "summary": "Pebble lacks SQL queryability and adds recovery risk", "stance": "object"})

	// Round 2 in debate mode runs SEQUENTIALLY: ONLY arch receives R2 first!
	r.tick()
	if got := events(workerByKey["backend"].call("receive", nil)); len(got) != 0 {
		t.Fatalf("backend should wait for arch in debate R2, got %+v", got)
	}
	if got := events(workerByKey["reviewer"].call("receive", nil)); len(got) != 0 {
		t.Fatalf("reviewer should wait in debate R2, got %+v", got)
	}

	evArch2 := workerByKey["arch"].take()
	arch2Meta := evArch2["discussion"].(obj)
	hasRevise := false
	for _, v := range arch2Meta["allowed_stances"].([]any) {
		if v == "revise" {
			hasRevise = true
		}
	}
	if !hasRevise {
		t.Fatalf("expected revise in R2 allowed_stances, got %+v", arch2Meta["allowed_stances"])
	}
	arch2Text := evArch2["text"].(string)
	if strings.HasSuffix(arch2Text, "…") || !strings.Contains(arch2Text, "Cross-Examination") || !strings.Contains(arch2Text, "revise") {
		t.Fatalf("expected untruncated R2 cross-examination and revise guidance:\n%s", arch2Text)
	}
	confirmAllRequired(workerByKey["arch"], evArch2)
	arch2Res := workerByKey["arch"].call("complete", obj{
		"delivery": evArch2["id"],
		"summary":  "Revised unified proposal: SQLite WAL + busy_timeout + batched transactions",
		"stance":   "revise",
	})
	arch2Ref := arch2Res["ref"].(string)

	// Now backend receives R2 and MUST read BOTH round-1.md AND arch's R2 revision!
	r.tick()
	if got := events(workerByKey["reviewer"].call("receive", nil)); len(got) != 0 {
		t.Fatalf("reviewer should still wait for backend in debate R2, got %+v", got)
	}
	evBack2 := workerByKey["backend"].take()
	reqBack2 := evBack2["required"].([]any)
	sawArch2Req := false
	for _, raw := range reqBack2 {
		if raw.(obj)["ref"] == arch2Ref {
			sawArch2Req = true
		}
	}
	if !sawArch2Req {
		t.Fatalf("backend R2 must require arch R2 result %q, got %+v", arch2Ref, reqBack2)
	}
	confirmAllRequired(workerByKey["backend"], evBack2)
	back2Res := workerByKey["backend"].call("complete", obj{
		"delivery": evBack2["id"],
		"summary":  "Need explicit write-tx retry budget on SQLITE_BUSY",
		"stance":   "concerns",
	})
	back2Ref := back2Res["ref"].(string)

	// Now reviewer receives R2 and MUST read round-1.md + arch R2 + backend R2!
	r.tick()
	evRev2 := workerByKey["reviewer"].take()
	reqRev2 := evRev2["required"].([]any)
	sawArch2InRev, sawBack2InRev := false, false
	for _, raw := range reqRev2 {
		ref := raw.(obj)["ref"]
		if ref == arch2Ref {
			sawArch2InRev = true
		}
		if ref == back2Ref {
			sawBack2InRev = true
		}
	}
	if !sawArch2InRev || !sawBack2InRev {
		t.Fatalf("reviewer R2 must require arch (%v) and backend (%v) R2 results, got %+v", sawArch2InRev, sawBack2InRev, reqRev2)
	}
	confirmAllRequired(workerByKey["reviewer"], evRev2)
	workerByKey["reviewer"].call("complete", obj{
		"delivery": evRev2["id"],
		"summary":  "Agree with batched WAL plus retry budget",
		"stance":   "agree",
	})

	// Round 3: backend (speaker 1, AFTER arch already spoke) proposes one more
	// tweak ("revise"), arch & reviewer agree -> MUST NOT falsely converge
	// because arch has NOT verified backend's R3 revision! Hits max_rounds=3.
	r.tick()
	evArch3 := workerByKey["arch"].take()
	confirmAllRequired(workerByKey["arch"], evArch3)
	workerByKey["arch"].call("complete", obj{
		"delivery": evArch3["id"],
		"summary":  "Accepts current WAL + retry budget",
		"stance":   "agree",
	})
	r.tick()
	evBack3 := workerByKey["backend"].take()
	confirmAllRequired(workerByKey["backend"], evBack3)
	workerByKey["backend"].call("complete", obj{
		"delivery": evBack3["id"],
		"summary":  "Add 50ms jittered busy retry cap",
		"stance":   "revise",
	})
	r.tick()
	evRev3 := workerByKey["reviewer"].take()
	confirmAllRequired(workerByKey["reviewer"], evRev3)
	workerByKey["reviewer"].call("complete", obj{
		"delivery": evRev3["id"],
		"summary":  "Verified 50ms jittered busy retry cap",
		"stance":   "agree",
	})

	// Root wakes with max_rounds (NOT converged, because speaker 1 revised in R3).
	rootEvs := events(r.call("receive", nil))
	if len(rootEvs) != 1 || rootEvs[0].(obj)["type"] != "discussion.max_rounds" {
		t.Fatalf("expected discussion.max_rounds when R3 speaker 1 revises, got %+v", rootEvs)
	}
	fullSum3 := r.call("read", obj{"ref": discID, "view": "full"})["text"].(string)
	for _, want := range []string{
		"## Evolution Across Rounds",
		"R1 `propose` -> R2 `revise` -> R3 `agree`",
		"R1 `concerns` -> R2 `concerns` -> R3 `revise`",
		"## Unresolved Objections & Revisions",
		"backend",
	} {
		if !strings.Contains(fullSum3, want) {
			t.Fatalf("summary-r3 missing %q:\n%s", want, fullSum3)
		}
	}

	// Continue 1 more round -> all 3 agree -> converges cleanly!
	r.call("discuss.continue", obj{
		"discussion": discID,
		"guidance":   "Confirm final unified WAL + jittered retry design if no objections remain.",
		"rounds":     1,
	})
	for _, key := range []string{"arch", "backend", "reviewer"} {
		r.tick()
		ev := workerByKey[key].take()
		confirmAllRequired(workerByKey[key], ev)
		workerByKey[key].call("complete", obj{
			"delivery": ev["id"],
			"summary":  key + " signs off on final WAL + jittered retry design",
			"stance":   "agree",
		})
	}
	rootEvs2 := events(r.call("receive", nil))
	if len(rootEvs2) != 1 || rootEvs2[0].(obj)["type"] != "discussion.converged" {
		t.Fatalf("expected discussion.converged after unanimous R4 agree, got %+v", rootEvs2)
	}
}

func TestDiscussionSequentialSoleFirstReviseConvergesImmediately(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Fast Sequential Consensus",
		"topic":      "Choose wire encoding format.",
		"mode":       "debate",
		"max_rounds": 3,
		"participants": []obj{
			{"key": "arch", "agent": "pi"},
			{"key": "backend", "agent": "pi"},
			{"key": "reviewer", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)

	// R1 (parallel)
	r.tick()
	workers := map[string]client{}
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		pKey := ev["discussion"].(obj)["participant"].(string)
		workers[pKey] = w
		confirmAllRequired(w, ev)
		stance := "propose"
		if pKey != "arch" {
			stance = "concerns"
		}
		w.call("complete", obj{"delivery": ev["id"], "summary": pKey + " R1", "stance": stance})
	}

	// R2 (sequential): speaker 0 (arch) submits "revise", then speakers 1 & 2
	// BOTH read arch's R2 revision and submit "agree" -> converges immediately!
	r.tick()
	evA2 := workers["arch"].take()
	confirmAllRequired(workers["arch"], evA2)
	workers["arch"].call("complete", obj{"delivery": evA2["id"], "summary": "Unified JSONL framing", "stance": "revise"})

	r.tick()
	evB2 := workers["backend"].take()
	confirmAllRequired(workers["backend"], evB2)
	workers["backend"].call("complete", obj{"delivery": evB2["id"], "summary": "Verified JSONL framing", "stance": "agree"})

	r.tick()
	evR2 := workers["reviewer"].take()
	confirmAllRequired(workers["reviewer"], evR2)
	workers["reviewer"].call("complete", obj{"delivery": evR2["id"], "summary": "Approved JSONL framing", "stance": "agree"})

	evs := events(r.call("receive", nil))
	if len(evs) != 1 || evs[0].(obj)["type"] != "discussion.converged" {
		t.Fatalf("expected immediate convergence on sequential [revise, agree, agree], got %+v", evs)
	}
	info := r.call("read", obj{"ref": discID})
	if info["state"] != "converged" || int(info["round"].(float64)) != 2 {
		t.Fatalf("expected converged at round 2, got %+v", info)
	}
	// M7: accepted speaker-0 revise in a converged round must NOT appear under
	// Unresolved Objections & Revisions either before or after conclude.
	sumConverged := r.call("read", obj{"ref": discID, "view": "full"})["text"].(string)
	if strings.Contains(sumConverged, "## Unresolved Objections & Revisions") {
		t.Fatalf("converged [revise, agree, agree] summary falsely listed unresolved objections/revisions:\n%s", sumConverged)
	}
	r.call("discuss.conclude", obj{"discussion": discID})
	sumConcluded := r.call("read", obj{"ref": discID, "view": "full"})["text"].(string)
	if strings.Contains(sumConcluded, "## Unresolved Objections & Revisions") {
		t.Fatalf("concluded [revise, agree, agree] summary falsely listed unresolved objections/revisions:\n%s", sumConcluded)
	}
}

func TestDiscussionFinalRoundFunnelStallDetectionAndSynthesizerArbiter(t *testing.T) {
	// 1. Validation checks on synthesizer.
	rVal, _, _ := setupDiscussion(t)
	// Reject synthesizer on 1v1.
	rVal.bad("discuss.start", obj{
		"title":        "No Synth 1v1",
		"topic":        "Topic",
		"participants": []obj{{"key": "solo", "agent": "pi"}},
		"synthesizer":  obj{"agent": "pi"},
	})
	// Reject unknown participant reference.
	rVal.bad("discuss.start", obj{
		"title": "Bad Synth Participant",
		"topic": "Topic",
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
		"synthesizer": obj{"participant": "missing"},
	})
	// Reject mixing participant with agent.
	rVal.bad("discuss.start", obj{
		"title": "Mixed Synth",
		"topic": "Topic",
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
		"synthesizer": obj{"participant": "a", "agent": "pi"},
	})
	// Reject 6 participants + independent synthesizer (exceeds 6-worker cap).
	rVal.bad("discuss.start", obj{
		"title": "Seven Workers",
		"topic": "Topic",
		"participants": []obj{
			{"key": "p1", "agent": "pi"},
			{"key": "p2", "agent": "pi"},
			{"key": "p3", "agent": "pi"},
			{"key": "p4", "agent": "pi"},
			{"key": "p5", "agent": "pi"},
			{"key": "p6", "agent": "pi"},
		},
		"synthesizer": obj{"agent": "pi"},
	})

	// 2. Full end-to-end: 2 participants + independent synthesizer + stall + block/retry + continue.
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"team_title": "Arbitrated Cache Debate",
		"title":      "Cache Strategy Arbitration",
		"topic":      "Choose between write-through and async invalidation.",
		"mode":       "debate",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "arch", "agent": "pi", "focus": "Simplicity"},
			{"key": "backend", "agent": "pi", "focus": "Throughput"},
		},
		"synthesizer": obj{
			"agent": "pi",
			"focus": "Neutral arbiter prioritizing reliability",
		},
	})
	teamID := started["team"].(string)
	discID := started["discussion"].(string)

	// R1 (parallel): only the 2 debaters launch (synthesizer stays lazy until needed!).
	r.tick()
	if len(h.launches) != 2 {
		t.Fatalf("expected 2 debater launches in R1 (synthesizer lazy), got %d", len(h.launches))
	}
	workers := map[string]client{}
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		pKey := ev["discussion"].(obj)["participant"].(string)
		workers[pKey] = w
		confirmAllRequired(w, ev)
		stance := "concerns"
		if pKey == "backend" {
			stance = "object"
		}
		w.call("complete", obj{"delivery": ev["id"], "summary": pKey + " R1 objection", "stance": stance})
	}

	// R2 (FINAL ROUND, sequential): verify FINAL ROUND funnel text and no truncation.
	r.tick()
	evA2 := workers["arch"].take()
	a2Text := evA2["text"].(string)
	if strings.HasSuffix(a2Text, "…") || !strings.Contains(a2Text, "FINAL ROUND") {
		t.Fatalf("expected untruncated FINAL ROUND funnel prompt:\n%s", a2Text)
	}
	confirmAllRequired(workers["arch"], evA2)
	workers["arch"].call("complete", obj{"delivery": evA2["id"], "summary": "Still concerned about complexity", "stance": "concerns"})

	r.tick()
	evB2 := workers["backend"].take()
	confirmAllRequired(workers["backend"], evB2)
	workers["backend"].call("complete", obj{"delivery": evB2["id"], "summary": "Still objects to write amplification", "stance": "object"})

	// After R2 hits max_rounds without consensus, discussion enters synthesizing
	// (NOT max_rounds yet!) and detects stall across R1->R2!
	midInfo := r.call("read", obj{"ref": discID})
	if midInfo["state"] != "synthesizing" {
		t.Fatalf("expected state=synthesizing after unresolved final round, got %+v", midInfo)
	}
	if midInfo["stalled"] != true {
		t.Fatalf("expected stalled=true after persistent R1/R2 objections, got %+v", midInfo)
	}

	// Tick launches the independent synthesizer worker!
	r.tick()
	if len(h.launches) != 3 {
		t.Fatalf("expected 3rd launch for independent synthesizer, got %d", len(h.launches))
	}
	synthW := r.worker(h.launches[2])
	evSyn := synthW.take()
	synMeta := evSyn["discussion"].(obj)
	if synMeta["synthesis"] != true {
		t.Fatalf("expected discussion.synthesis=true on arbiter delivery, got %+v", synMeta)
	}
	synText := evSyn["text"].(string)
	if strings.HasSuffix(synText, "…") || !strings.Contains(synText, "Recommended Unified Design") {
		t.Fatalf("expected untruncated arbiter synthesis prompt:\n%s", synText)
	}

	// Test block -> retry recovery while synthesizing: must restore to synthesizing!
	synthW.call("block", obj{"delivery": evSyn["id"], "text": "temporary tool failure"})
	if st := r.call("read", obj{"ref": discID})["state"]; st != "blocked" {
		t.Fatalf("expected blocked when synthesizer blocks, got %v", st)
	}
	r.call("retry", obj{"task": evSyn["task"]})
	if st := r.call("read", obj{"ref": discID})["state"]; st != "synthesizing" {
		t.Fatalf("expected retry of synthesis task to restore state=synthesizing, got %v", st)
	}
	r.tick()
	evSyn2 := synthW.take()
	confirmAllRequired(synthW, evSyn2)
	draft := synthW.call("result.prepare", nil)
	synthBody := "## Recommended Unified Design\nUse write-through for hot metadata keys and bounded async invalidation for bulk entries.\n\n## Minority Objections & Residual Risks\nBackend noted write amplification under burst updates."
	if err := os.WriteFile(draft["path"].(string), []byte(synthBody), 0600); err != nil {
		t.Fatal(err)
	}
	// Synthesis turn completes WITHOUT stance!
	synthW.call("complete", obj{
		"delivery":   evSyn2["id"],
		"summary":    "Arbiter verdict: hybrid write-through for hot keys + async bulk invalidation",
		"result_ref": draft["result_ref"],
	})

	// Root wakes with discussion.synthesized (drain any earlier blocked notice first).
	evs := events(r.call("receive", nil))
	sawSynthesized := false
	for _, raw := range evs {
		if raw.(obj)["type"] == "discussion.synthesized" {
			sawSynthesized = true
		}
	}
	if !sawSynthesized {
		t.Fatalf("expected discussion.synthesized root wakeup, got %+v", evs)
	}

	sumDoc := r.call("read", obj{"ref": discID, "view": "full"})["text"].(string)
	for _, want := range []string{
		"## Stall / Deadlock Detected",
		"## Arbiter Synthesis & Final Recommendation",
		"Use write-through for hot metadata keys",
	} {
		if !strings.Contains(sumDoc, want) {
			t.Fatalf("synthesized summary missing %q:\n%s", want, sumDoc)
		}
	}

	// Verify dashboard snapshot & chat projection include Stalled + Synthesis.
	snap, err := r.b.WatchDashboard(t.Context(), teamID, "", 0, 0)
	if err != nil {
		t.Fatalf("WatchDashboard: %v", err)
	}
	if len(snap.Discussions) != 1 || snap.Discussions[0].State != "synthesized" || !snap.Discussions[0].Stalled || snap.Discussions[0].Synthesis == nil {
		t.Fatalf("unexpected dashboard discussion projection: %+v", snap.Discussions)
	}
	sawChatSynth := false
	for _, cm := range snap.Chat {
		if cm.Stance == "synthesis" && strings.Contains(cm.Summary, "Arbiter verdict") {
			sawChatSynth = true
		}
	}
	if !sawChatSynth {
		t.Fatalf("expected synthesis message in Snapshot.Chat, got %+v", snap.Chat)
	}

	// Verify discuss.continue works cleanly from synthesized state!
	r.call("discuss.continue", obj{
		"discussion": discID,
		"guidance":   "Accept arbiter hybrid unless blocking bugs remain.",
		"rounds":     1,
	})
	for _, key := range []string{"arch", "backend"} {
		r.tick()
		ev := workers[key].take()
		confirmAllRequired(workers[key], ev)
		workers[key].call("complete", obj{"delivery": ev["id"], "summary": key + " signs off", "stance": "agree"})
	}
	if st := r.call("read", obj{"ref": discID})["state"]; st != "converged" {
		t.Fatalf("expected converged after follow-up round, got %v", st)
	}

	// 3. Reusing an existing participant as synthesizer allows 6 participants (0 extra slots).
	r6, h6, _ := setupDiscussion(t)
	s6 := r6.call("discuss.start", obj{
		"title":      "Six Plus Reuse Synth",
		"topic":      "Check 6-slot reuse",
		"mode":       "parallel",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "p1", "agent": "pi"},
			{"key": "p2", "agent": "pi"},
			{"key": "p3", "agent": "pi"},
			{"key": "p4", "agent": "pi"},
			{"key": "p5", "agent": "pi"},
			{"key": "p6", "agent": "pi"},
		},
		"synthesizer": obj{"participant": "p1"},
	})
	d6 := s6["discussion"].(string)
	r6.tick()
	if len(h6.launches) != 6 {
		t.Fatalf("expected 6 launches, got %d", len(h6.launches))
	}
	w6 := map[string]client{}
	for _, l := range h6.launches {
		w := r6.worker(l)
		ev := w.take()
		k := ev["discussion"].(obj)["participant"].(string)
		w6[k] = w
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": k + " R1", "stance": "concerns"})
	}
	r6.tick()
	for _, k := range []string{"p1", "p2", "p3", "p4", "p5", "p6"} {
		ev := w6[k].take()
		confirmAllRequired(w6[k], ev)
		w6[k].call("complete", obj{"delivery": ev["id"], "summary": k + " R2", "stance": "concerns"})
	}
	// p1 receives synthesis turn in its EXISTING session (no 7th launch!).
	r6.tick()
	if len(h6.launches) != 6 {
		t.Fatalf("reused participant synthesizer should not launch 7th worker, got %d", len(h6.launches))
	}
	evSyn6 := w6["p1"].take()
	confirmAllRequired(w6["p1"], evSyn6)
	w6["p1"].call("complete", obj{"delivery": evSyn6["id"], "summary": "p1 arbiter verdict"})
	if st := r6.call("read", obj{"ref": d6})["state"]; st != "synthesized" {
		t.Fatalf("expected synthesized on 6-participant reused synth, got %v", st)
	}
}

func TestDiscussionParallelRoundNeverLeaksSameRoundPeerOnStaggeredReceiveOrRetry(t *testing.T) {
	for _, mode := range []string{"parallel", "debate"} {
		t.Run(mode, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			started := r.call("discuss.start", obj{
				"title":      "Parallel Blindness Invariant " + mode,
				"topic":      "Parallel peers must not see same-round answers via delivery or read.",
				"mode":       mode,
				"max_rounds": 2,
				"participants": []obj{
					{"key": "arch", "agent": "pi"},
					{"key": "backend", "agent": "pi"},
				},
			})
			discID := started["discussion"].(string)
			r.tick()
			if len(h.launches) != 2 {
				t.Fatalf("expected 2 launches, got %d", len(h.launches))
			}

			var launchArch, launchBack Launch
			for _, l := range h.launches {
				if strings.Contains(l.Prompt, "arch") {
					launchArch = l
				} else {
					launchBack = l
				}
			}
			if launchArch.Task == "" || launchBack.Task == "" {
				launchArch, launchBack = h.launches[0], h.launches[1]
			}
			wA := r.worker(launchArch)
			wB := r.worker(launchBack)

			// Arch receives and completes R1 BEFORE backend ever calls receive!
			evA1 := wA.take()
			aKey := evA1["discussion"].(obj)["participant"].(string)
			aTaskID := evA1["task"].(string)
			confirmAllRequired(wA, evA1)
			resA1 := wA.call("complete", obj{"delivery": evA1["id"], "summary": "SECRET_SAME_ROUND_THESIS", "stance": "propose"})
			aRef := resA1["ref"].(string)

			assertReadBlockedForB := func(phase string) {
				t.Helper()
				// 1. read on discussion ID must hide arch's R1 stance, summary, result_ref, result_path.
				discView := wB.call("read", obj{"ref": discID})
				rawJSON, _ := json.Marshal(discView)
				if strings.Contains(string(rawJSON), "SECRET_SAME_ROUND_THESIS") || strings.Contains(string(rawJSON), aRef) {
					t.Fatalf("%s: worker B read(discID) leaked peer A R1 answer: %s", phase, rawJSON)
				}
				for _, rawP := range discView["participants"].([]any) {
					pm := rawP.(obj)
					if pm["key"] == aKey && pm["latest_stance"] != "" {
						t.Fatalf("%s: worker B read(discID) leaked peer A latest_stance=%q", phase, pm["latest_stance"])
					}
				}
				// 2. read on peer A's task ID and result ref must be denied to worker B!
				wB.bad("read", obj{"ref": aTaskID})
				wB.bad("read", obj{"ref": aRef})
				// 3. Root STILL sees complete visibility!
				rootView := r.call("read", obj{"ref": discID})
				rootJSON, _ := json.Marshal(rootView)
				if !strings.Contains(string(rootJSON), "SECRET_SAME_ROUND_THESIS") || !strings.Contains(string(rootJSON), aRef) {
					t.Fatalf("%s: root lost visibility of peer A R1 answer: %s", phase, rootJSON)
				}
			}

			// Even BEFORE backend receives, backend cannot peek at arch's R1 answer via read!
			assertReadBlockedForB("pre-receive R1")

			evB1 := wB.take()
			assertNoLeak := func(label string, ev obj) {
				t.Helper()
				txt := ev["text"].(string)
				if strings.Contains(txt, "SECRET_SAME_ROUND_THESIS") {
					t.Fatalf("%s leaked same-round peer summary into text:\n%s", label, txt)
				}
				peers := ev["discussion"].(obj)["peers"].([]any)
				for _, raw := range peers {
					pm := raw.(obj)
					if pm["key"] == aKey {
						if pm["latest_stance"] != nil && pm["latest_stance"] != "" {
							t.Fatalf("%s leaked same-round peer stance %q into peers: %+v", label, pm["latest_stance"], pm)
						}
						if pm["latest_summary"] != nil && pm["latest_summary"] != "" {
							t.Fatalf("%s leaked same-round peer summary %q into peers: %+v", label, pm["latest_summary"], pm)
						}
					}
				}
			}
			assertNoLeak("staggered R1 receive", evB1)
			assertReadBlockedForB("post-receive R1")

			// Retry backend's R1 task after arch completed R1: STILL must not leak via delivery or read!
			wB.call("block", obj{"delivery": evB1["id"], "text": "transient"})
			r.call("retry", obj{"task": evB1["task"]})
			assertReadBlockedForB("during retry before tick")
			r.tick()
			evB1Retry := wB.take()
			assertNoLeak("retried R1 receive", evB1Retry)
			assertReadBlockedForB("after retry receive")

			confirmAllRequired(wB, evB1Retry)
			wB.call("complete", obj{"delivery": evB1Retry["id"], "summary": "Backend independent R1", "stance": "concerns"})

			// In R2, backend MUST now see arch's R1 answer via delivery AND read!
			r.tick()
			if mode == "debate" {
				// Sequential R2: arch speaks first, then backend can see BOTH arch R1 and arch R2!
				evA2 := wA.take()
				confirmAllRequired(wA, evA2)
				resA2 := wA.call("complete", obj{"delivery": evA2["id"], "summary": "ARCH_R2_REVISION", "stance": "revise"})
				r.tick()
				evB2 := wB.take()
				sawArchR2 := false
				for _, raw := range evB2["discussion"].(obj)["peers"].([]any) {
					pm := raw.(obj)
					if pm["key"] == aKey && pm["latest_stance"] == "revise" && pm["latest_summary"] == "ARCH_R2_REVISION" {
						sawArchR2 = true
					}
				}
				if !sawArchR2 {
					t.Fatalf("expected sequential R2 delivery to include arch's R2 revision, got %+v", evB2["discussion"])
				}
				// Backend CAN read arch's R1 result AND arch's earlier sequential R2 result!
				wB.call("read", obj{"ref": aRef})
				wB.call("read", obj{"ref": resA2["ref"]})
				return
			}

			evB2 := wB.take()
			sawArchR1 := false
			for _, raw := range evB2["discussion"].(obj)["peers"].([]any) {
				pm := raw.(obj)
				if pm["key"] == aKey && pm["latest_stance"] == "propose" && pm["latest_summary"] == "SECRET_SAME_ROUND_THESIS" {
					sawArchR1 = true
				}
			}
			if !sawArchR1 {
				t.Fatalf("expected R2 delivery to include arch's R1 stance/summary, got %+v", evB2["discussion"])
			}
			// Backend CAN read arch's R1 task & result in R2!
			wB.call("read", obj{"ref": aTaskID})
			wB.call("read", obj{"ref": aRef})
		})
	}
}

func TestDiscussionParallelRoundHidesPeerBlockReasonAndTaskThreads(t *testing.T) {
	for _, mode := range []string{"parallel", "debate"} {
		t.Run(mode, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			started := r.call("discuss.start", obj{
				"title":      "Hidden Block Reason And Thread " + mode,
				"topic":      "Parallel peer must not see peer block reason or task-linked questions.",
				"mode":       mode,
				"max_rounds": 2,
				"participants": []obj{
					{"key": "a", "agent": "pi"},
					{"key": "b", "agent": "pi"},
				},
			})
			discID := started["discussion"].(string)
			r.tick()
			wA, wB := r.worker(h.launches[0]), r.worker(h.launches[1])
			evA, evB := wA.take(), wB.take()
			aTaskID := evA["task"].(string)
			_ = evB

			// A asks root a question linked to A's R1 task, then blocks with a distinct secret marker.
			rootID := r.call("read", obj{"ref": "self"})["self"].(string)
			asked := wA.call("send", obj{"to": rootID, "kind": "question", "task": aTaskID, "text": "SECRET_QUESTION_PROPOSAL"})
			msgID := asked["id"].(string)
			threadID := asked["thread"].(string)
			wA.call("block", obj{"delivery": evA["id"], "text": "SECRET_BLOCK_PROPOSAL"})

			// 1. B calling read(discID), discuss.list, and read("team") MUST NOT see SECRET_BLOCK_PROPOSAL!
			for name, resp := range map[string]obj{
				"read(disc)":   wB.call("read", obj{"ref": discID}),
				"discuss.list": wB.call("discuss.list", nil),
				"read(team)":   wB.call("read", obj{"ref": "team"}),
			} {
				raw, _ := json.Marshal(resp)
				if strings.Contains(string(raw), "SECRET_BLOCK_PROPOSAL") {
					t.Fatalf("%s as peer B leaked peer A block reason: %s", name, raw)
				}
			}

			// 2. B calling read on A's task threads, thread ID, or direct message MUST NOT see SECRET_QUESTION_PROPOSAL!
			wB.bad("read", obj{"ref": aTaskID, "view": "threads"})
			thResp := wB.call("read", obj{"ref": threadID})
			if rawTh, _ := json.Marshal(thResp); strings.Contains(string(rawTh), "SECRET_QUESTION_PROPOSAL") {
				t.Fatalf("peer B read(threadID) leaked peer A task question: %s", rawTh)
			}
			wB.bad("question.status", obj{"ref": msgID})
			wB.bad("read", obj{"ref": msgID})
			for _, participant := range []client{wA, r} {
				participant.call("question.status", obj{"ref": msgID})
			}

			// 2b. When A also sends a direct message to B linked to A's hidden task,
			// B CAN list its own message via read(aTaskID, view="threads") while
			// A's unrelated question to root remains strictly hidden!
			bID := wB.call("read", obj{"ref": "self"})["self"].(string)
			direct := wA.call("send", obj{"to": bID, "kind": "question", "task": aTaskID, "text": "DIRECT_MSG_TO_B"})
			wB.call("question.status", obj{"ref": direct["id"]})
			wB.call("read", obj{"ref": direct["id"]})
			bThreads := wB.call("read", obj{"ref": aTaskID, "view": "threads"})
			rawBThreads, _ := json.Marshal(bThreads)
			if !strings.Contains(string(rawBThreads), "DIRECT_MSG_TO_B") {
				t.Fatalf("peer B could not read its own direct message on A's task via view=threads: %s", rawBThreads)
			}
			if strings.Contains(string(rawBThreads), "SECRET_QUESTION_PROPOSAL") {
				t.Fatalf("peer B view=threads leaked A-to-root question alongside B's direct message: %s", rawBThreads)
			}

			// 3. Root STILL sees full block reason and A's question!
			rootDisc := r.call("read", obj{"ref": discID})
			if rawR, _ := json.Marshal(rootDisc); !strings.Contains(string(rawR), "SECRET_BLOCK_PROPOSAL") {
				t.Fatalf("root lost block reason visibility: %s", rawR)
			}
			rootThreads := r.call("read", obj{"ref": aTaskID, "view": "threads"})
			if rawRT, _ := json.Marshal(rootThreads); !strings.Contains(string(rawRT), "SECRET_QUESTION_PROPOSAL") {
				t.Fatalf("root lost task thread visibility: %s", rawRT)
			}
		})
	}
}

func TestDiscussionSynthesizerLaunchAndWakePromptsOmitStance(t *testing.T) {
	// 1. Independent synthesizer launch prompt must NOT request stance.
	r, h, _ := setupDiscussion(t)
	r.call("discuss.start", obj{
		"title":      "Independent Synth Prompt Check",
		"topic":      "Verify launch prompt omits stance on synthesis.",
		"mode":       "parallel",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "pi"},
			{"key": "b", "agent": "pi"},
		},
		"synthesizer": obj{"agent": "pi"},
	})
	r.tick()
	var wInd []client
	for _, l := range h.launches {
		w := r.worker(l)
		wInd = append(wInd, w)
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "R1 concern", "stance": "concerns"})
	}
	r.tick()
	for _, w := range wInd {
		ev := w.take()
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": "R2 concern", "stance": "concerns"})
	}
	r.tick()
	if len(h.launches) != 3 {
		t.Fatalf("expected 3rd launch for independent synthesizer, got %d", len(h.launches))
	}
	launchPrompt := h.launches[2].Prompt
	if strings.Contains(launchPrompt, `including "stance"`) || !strings.Contains(launchPrompt, "omit stance") {
		t.Fatalf("independent synthesizer launch prompt must instruct omitting stance, got:\n%s", launchPrompt)
	}

	// 2. Reused participant synthesizer wake prompt (codex in-place wake) must also omit stance.
	r2, h2, _ := setupDiscussion(t)
	r2.call("discuss.start", obj{
		"title":      "Reused Synth Prompt Check",
		"topic":      "Verify wake delivery omits stance on synthesis.",
		"mode":       "parallel",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "a", "agent": "codex"},
			{"key": "b", "agent": "pi"},
		},
		"synthesizer": obj{"participant": "a"},
	})
	r2.tick()
	wByKey := map[string]client{}
	for _, l := range h2.launches {
		w := r2.worker(l)
		if l.Provider == "codex" {
			w.call("event", obj{"kind": "start", "session": "cx-synth-1", "turn": "t1", "text": l.Prompt})
		}
		ev := w.take()
		k := ev["discussion"].(obj)["participant"].(string)
		wByKey[k] = w
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": k + " R1 concern", "stance": "concerns"})
		if l.Provider == "codex" {
			w.call("event", obj{"kind": "stop", "session": "cx-synth-1", "turn": "t1", "text": "done"})
		}
	}
	r2.tick()
	for _, k := range []string{"a", "b"} {
		if k == "a" {
			if len(h2.wakes) != 1 {
				t.Fatalf("expected a single second-round wake, got %v", h2.wakes)
			}
			// Only the actual wake carries the delivery ID. Free text starts a manual turn.
			prompt := strings.TrimPrefix(h2.wakes[0], "codex:cx-synth-1:")
			wByKey[k].call("event", obj{"kind": "start", "session": "cx-synth-1", "turn": "t2", "text": prompt})
		}
		ev := wByKey[k].take()
		confirmAllRequired(wByKey[k], ev)
		wByKey[k].call("complete", obj{"delivery": ev["id"], "summary": k + " R2 concern", "stance": "concerns"})
		if k == "a" {
			wByKey[k].call("event", obj{"kind": "stop", "session": "cx-synth-1", "turn": "t2", "text": "done"})
		}
	}
	r2.tick()
	if len(h2.wakes) < 2 {
		t.Fatalf("expected wake prompt for reused codex synthesizer, wakes=%v", h2.wakes)
	}
	lastWake := h2.wakes[len(h2.wakes)-1]
	if strings.Contains(lastWake, `including "stance"`) || !strings.Contains(lastWake, "omit stance") {
		t.Fatalf("reused synthesizer wake prompt must instruct omitting stance, got:\n%s", lastWake)
	}
	evSyn := wByKey["a"].take()
	synText := evSyn["text"].(string)
	if strings.Contains(synText, `including "stance"`) || !strings.Contains(synText, "no stance required") {
		t.Fatalf("reused synthesizer delivery must not ask for stance, got:\n%s", synText)
	}
	// Passing stance on synthesis must be rejected; omitting stance succeeds.
	confirmAllRequired(wByKey["a"], evSyn)
	wByKey["a"].bad("complete", obj{"delivery": evSyn["id"], "summary": "bad", "stance": "agree"})
	wByKey["a"].call("complete", obj{"delivery": evSyn["id"], "summary": "clean synthesis"})
}

func TestDiscussionCloseAfterFailureRetiresIdleWorkersAndHonorsHoldTakeover(t *testing.T) {
	for _, closeMethod := range []string{"discuss.conclude", "discuss.cancel"} {
		t.Run(closeMethod, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			started := r.call("discuss.start", obj{
				"title":      "Close After Block " + closeMethod,
				"topic":      "Closing after failure must retire idle workers cleanly.",
				"mode":       "parallel",
				"max_rounds": 2,
				"participants": []obj{
					{"key": "a", "agent": "pi"},
					{"key": "b", "agent": "pi"},
				},
			})
			teamID := started["team"].(string)
			discID := started["discussion"].(string)
			r.tick()
			lA, lB := h.launches[0], h.launches[1]
			wA, wB := r.worker(lA), r.worker(lB)
			evA, evB := wA.take(), wB.take()
			confirmAllRequired(wA, evA)
			wA.call("complete", obj{"delivery": evA["id"], "summary": "A done", "stance": "propose"})
			// Worker B blocks (which clears Active and ExitTask on member B).
			wB.call("block", obj{"delivery": evB["id"], "text": "B crashed"})

			// Close discussion immediately while B is blocked.
			r.call(closeMethod, obj{"discussion": discID})
			r.tick()

			// Both idle workers must now have ExitAfter armed; expire them and tick.
			if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
				for _, mid := range []string{lA.Member, lB.Member} {
					m := tx.member(mid)
					if m == nil || !m.Online {
						continue
					}
					if m.ExitAfter == 0 {
						t.Fatalf("%s: expected ExitAfter armed on idle worker %s (ExitTask=%q Active=%q)", closeMethod, mid, m.ExitTask, m.Active)
					}
					m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
				}
				tx.dirty = true
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			r.tick()
			if len(h.closed) != 2 {
				t.Fatalf("%s: expected both idle workers retired after grace, closed=%v", closeMethod, h.closed)
			}
		})
	}

	// Held and TakenOver workers must stay open even after conclude!
	t.Run("preserves_held_and_taken_over", func(t *testing.T) {
		r, h, _ := setupDiscussion(t)
		started := r.call("discuss.start", obj{
			"title":      "Guard Held And Takeover",
			"topic":      "Do not retire held or taken-over workers on close.",
			"mode":       "parallel",
			"max_rounds": 2,
			"participants": []obj{
				{"key": "a", "agent": "pi"},
				{"key": "b", "agent": "pi"},
			},
		})
		teamID := started["team"].(string)
		discID := started["discussion"].(string)
		r.tick()
		lA, lB := h.launches[0], h.launches[1]
		wA, wB := r.worker(lA), r.worker(lB)
		evA, evB := wA.take(), wB.take()
		wA.call("block", obj{"delivery": evA["id"], "text": "A blocked"})
		wB.call("block", obj{"delivery": evB["id"], "text": "B blocked"})

		// Hold A and mark B TakenOver.
		r.call("hold", obj{"agent": lA.Member})
		if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
			tx.member(lB.Member).TakenOver = true
			tx.dirty = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		r.call("discuss.conclude", obj{"discussion": discID})
		r.tick()
		r.tick()
		if len(h.closed) != 0 {
			t.Fatalf("held/taken-over workers must not be retired on close, closed=%v", h.closed)
		}

		// Releasing held worker A AFTER close must now retire A cleanly while keeping taken-over B open!
		r.call("release", obj{"agent": lA.Member})
		r.tick()
		if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
			m := tx.member(lA.Member)
			if m.ExitAfter == 0 {
				t.Fatalf("expected ExitAfter armed for released worker A after close (ExitTask=%q)", m.ExitTask)
			}
			m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
			tx.dirty = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		r.tick()
		if len(h.closed) != 1 || h.closed[0] != "block"+lA.Member {
			t.Fatalf("expected only released worker A closed after release, got closed=%v", h.closed)
		}
	})

	// H3: Native worker receives start hook (Busy=true), blocks, root concludes/cancels BEFORE stop ->
	// must NOT close while Busy, and MUST retire cleanly once stop arrives!
	for _, closeMethod := range []string{"discuss.conclude", "discuss.cancel"} {
		t.Run("block_before_stop_"+closeMethod, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			started := r.call("discuss.start", obj{
				"title":      "Block Before Stop " + closeMethod,
				"topic":      "Closing while blocked worker is still busy must retire after stop.",
				"mode":       "parallel",
				"max_rounds": 2,
				"participants": []obj{
					{"key": "a", "agent": "codex"},
					{"key": "b", "agent": "pi"},
				},
			})
			teamID := started["team"].(string)
			discID := started["discussion"].(string)
			r.tick()
			var lCodex, lPi Launch
			for _, l := range h.launches {
				if l.Provider == "codex" {
					lCodex = l
				} else {
					lPi = l
				}
			}
			wC, wP := r.worker(lCodex), r.worker(lPi)
			wC.call("event", obj{"kind": "start", "session": "cx-blk-1", "turn": "t1", "text": lCodex.Prompt})
			evC := wC.take()
			evP := wP.take()
			confirmAllRequired(wP, evP)
			wP.call("complete", obj{"delivery": evP["id"], "summary": "P done", "stance": "propose"})
			// Codex blocks BEFORE sending its stop hook (Busy stays true while Active/Current/ExitTask clear).
			wC.call("block", obj{"delivery": evC["id"], "text": "codex blocked before stop"})

			// Root closes discussion BEFORE codex stop hook arrives!
			r.call(closeMethod, obj{"discussion": discID})
			r.tick()
			if slices.Contains(h.closed, "block"+lCodex.Member) {
				t.Fatalf("%s: closed codex pane while still Busy before stop", closeMethod)
			}

			// Now codex stop hook arrives -> clears Busy, next tick arms grace -> expires -> retires!
			wC.call("event", obj{"kind": "stop", "session": "cx-blk-1", "turn": "t1", "text": "stopped"})
			r.tick()
			if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
				for _, mid := range []string{lCodex.Member, lPi.Member} {
					m := tx.member(mid)
					if m == nil || !m.Online {
						continue
					}
					if m.ExitAfter == 0 {
						t.Fatalf("%s: expected ExitAfter armed on %s after stop (ExitTask=%q Busy=%v Turn=%q)", closeMethod, mid, m.ExitTask, m.Busy, m.Turn)
					}
					m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
				}
				tx.dirty = true
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			r.tick()
			if len(h.closed) != 2 {
				t.Fatalf("%s: expected both codex and pi workers retired after stop, closed=%v", closeMethod, h.closed)
			}
		})
	}
}

func TestDiscussionPartialContinuationObjectionNotHiddenByPriorConvergence(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Partial Continue Objection",
		"topic":      "New objection in partial continuation must not be hidden by prior round convergence.",
		"mode":       "debate",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "arch", "agent": "pi"},
			{"key": "backend", "agent": "pi"},
		},
	})
	discID := started["discussion"].(string)

	// R1 (parallel)
	r.tick()
	workers := map[string]client{}
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		k := ev["discussion"].(obj)["participant"].(string)
		workers[k] = w
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": k + " R1", "stance": "propose"})
	}
	// R2 (sequential): arch revises, backend agrees -> R2 converges!
	r.tick()
	evA2 := workers["arch"].take()
	confirmAllRequired(workers["arch"], evA2)
	workers["arch"].call("complete", obj{"delivery": evA2["id"], "summary": "Unified R2 proposal", "stance": "revise"})
	r.tick()
	evB2 := workers["backend"].take()
	confirmAllRequired(workers["backend"], evB2)
	workers["backend"].call("complete", obj{"delivery": evB2["id"], "summary": "Agree with R2", "stance": "agree"})

	if st := r.call("read", obj{"ref": discID})["state"]; st != "converged" {
		t.Fatalf("expected R2 converged, got %v", st)
	}

	// Continue into R3; arch raises a NEW objection in R3, and root concludes BEFORE backend finishes R3!
	r.call("discuss.continue", obj{
		"discussion": discID,
		"guidance":   "Check edge case discovered after R2.",
		"rounds":     1,
	})
	r.tick()
	evA3 := workers["arch"].take()
	confirmAllRequired(workers["arch"], evA3)
	workers["arch"].call("complete", obj{"delivery": evA3["id"], "summary": "NEW_R3_BLOCKING_OBJECTION", "stance": "object"})

	r.call("discuss.conclude", obj{"discussion": discID})
	sumText := r.call("read", obj{"ref": discID, "view": "full"})["text"].(string)
	if !strings.Contains(sumText, "## Unresolved Objections & Revisions") || !strings.Contains(sumText, "NEW_R3_BLOCKING_OBJECTION") {
		t.Fatalf("partial continuation R3 objection was suppressed by prior R2 convergence:\n%s", sumText)
	}
}

func TestDiscussionContinuePreservesPriorSynthesisInRequiredAndBoard(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	started := r.call("discuss.start", obj{
		"title":      "Continue After Synthesis",
		"topic":      "Follow-up rounds must read prior arbiter synthesis.",
		"mode":       "debate",
		"max_rounds": 2,
		"participants": []obj{
			{"key": "arch", "agent": "pi"},
			{"key": "backend", "agent": "pi"},
		},
		"synthesizer": obj{"agent": "pi"},
	})
	teamID := started["team"].(string)
	discID := started["discussion"].(string)
	// R1 (parallel)
	r.tick()
	workers := map[string]client{}
	for _, l := range h.launches {
		w := r.worker(l)
		ev := w.take()
		k := ev["discussion"].(obj)["participant"].(string)
		workers[k] = w
		confirmAllRequired(w, ev)
		w.call("complete", obj{"delivery": ev["id"], "summary": k + " R1", "stance": "concerns"})
	}
	// R2 (sequential)
	for _, k := range []string{"arch", "backend"} {
		r.tick()
		ev := workers[k].take()
		confirmAllRequired(workers[k], ev)
		workers[k].call("complete", obj{"delivery": ev["id"], "summary": k + " R2", "stance": "concerns"})
	}
	r.tick()
	synthW := r.worker(h.launches[2])
	evSyn := synthW.take()
	confirmAllRequired(synthW, evSyn)
	synRes := synthW.call("complete", obj{"delivery": evSyn["id"], "summary": "R2 arbiter verdict"})
	synRef := synRes["ref"].(string)

	// Continue into Round 3.
	r.call("discuss.continue", obj{
		"discussion": discID,
		"guidance":   "Review the arbiter verdict and verify edge cases.",
		"rounds":     1,
	})
	r.tick()
	evA3 := workers["arch"].take()

	assertHasSynthRef := func(label string, ev obj) {
		t.Helper()
		foundReq := false
		for _, raw := range ev["required"].([]any) {
			if raw.(obj)["ref"] == synRef {
				foundReq = true
			}
		}
		if !foundReq {
			t.Fatalf("%s missing prior synthesis ref %q in required: %+v", label, synRef, ev["required"])
		}
		refs, ok := ev["references"].(obj)
		if !ok || refs["synthesis/r2"] != synRef {
			t.Fatalf("%s missing synthesis/r2 (%q) in references: %+v", label, synRef, ev["references"])
		}
	}
	assertHasSynthRef("initial R3 after continue", evA3)

	// Retry arch's R3 task and verify synthesis ref survives retry!
	workers["arch"].call("block", obj{"delivery": evA3["id"], "text": "retry check"})
	r.call("retry", obj{"task": evA3["task"]})
	r.tick()
	evA3Retry := workers["arch"].take()
	assertHasSynthRef("retried R3 after continue", evA3Retry)

	// Verify WatchDashboard exposes archived SynthesisHistory with Round=2.
	snap, err := r.b.WatchDashboard(t.Context(), teamID, "", 0, 0)
	if err != nil {
		t.Fatalf("WatchDashboard: %v", err)
	}
	if len(snap.Discussions) != 1 || len(snap.Discussions[0].SynthesisHistory) != 1 {
		t.Fatalf("expected 1 archived synthesis in board.Discussion.SynthesisHistory, got %+v", snap.Discussions)
	}
	if got := snap.Discussions[0].SynthesisHistory[0]; got.Round != 2 || got.ResultRef != synRef {
		t.Fatalf("unexpected SynthesisHistory entry: %+v", got)
	}
}

func TestDiscussionPlanBoundSingleRoundIncludesFinalRoundFunnel(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	planRef := r.draftPlanOnly()

	// 1. Multi-agent plan-bound with max_rounds=1 MUST include FINAL ROUND funnel.
	r.call("discuss.start", obj{
		"title":      "Single Round Plan Review",
		"topic":      "Review the attached plan in one round.",
		"plan_ref":   planRef,
		"mode":       "parallel",
		"max_rounds": 1,
		"participants": []obj{
			{"key": "arch", "agent": "pi"},
			{"key": "backend", "agent": "pi"},
		},
	})
	r.tick()
	ev := r.worker(h.launches[0]).take()
	txt := ev["text"].(string)
	if strings.HasSuffix(txt, "…") || !strings.Contains(txt, "FINAL ROUND") {
		t.Fatalf("plan-bound multi-agent max_rounds=1 missing untruncated FINAL ROUND funnel:\n%s", txt)
	}

	// 2. 1v1 plan-bound with max_rounds=1 must NOT include multi-agent FINAL ROUND funnel.
	r1v1, h1v1, _ := setupDiscussion(t)
	planRef2 := r1v1.draftPlanOnly()
	r1v1.call("discuss.start", obj{
		"title":        "Single Round 1v1",
		"topic":        "Solo review.",
		"plan_ref":     planRef2,
		"max_rounds":   1,
		"participants": []obj{{"key": "solo", "agent": "pi"}},
	})
	r1v1.tick()
	ev1v1 := r1v1.worker(h1v1.launches[0]).take()
	if strings.Contains(ev1v1["text"].(string), "FINAL ROUND") {
		t.Fatalf("1v1 max_rounds=1 should not include multi-agent FINAL ROUND funnel:\n%s", ev1v1["text"])
	}
}

func TestDiscussionStallDetectionRequiresTwoConsecutiveZeroReviseRounds(t *testing.T) {
	participants := []discussionParticipant{{Key: "p1"}, {Key: "p2"}}
	makeRound := func(round int, stances []string) discussionRound {
		turns := make([]discussionTurn, len(stances))
		for i, st := range stances {
			turns[i] = discussionTurn{
				Participant: fmt.Sprintf("p%d", i+1),
				State:       "done",
				Stance:      st,
			}
		}
		return discussionRound{Round: round, Turns: turns, FinishedAt: int64(1700000000 + round)}
	}

	// Case 1: R2 had a revise, R3 had zero revise -> NOT stalled (only 1 zero-revise round).
	dRevPrev := &discussion{
		Participants: participants,
		Rounds: []discussionRound{
			makeRound(1, []string{"propose", "object"}),
			makeRound(2, []string{"revise", "object"}),
			makeRound(3, []string{"agree", "object"}),
		},
	}
	if stalled, reason := dRevPrev.detectStall(); stalled {
		t.Fatalf("expected NOT stalled when previous round had revise, got stalled=%v reason=%q", stalled, reason)
	}

	// Case 2: Shrinking blockers R1 [object, concerns] -> R2 [agree, object] -> NOT stalled.
	dShrink := &discussion{
		Participants: participants,
		Rounds: []discussionRound{
			makeRound(1, []string{"object", "concerns"}),
			makeRound(2, []string{"agree", "object"}),
		},
	}
	if stalled, reason := dShrink.detectStall(); stalled {
		t.Fatalf("expected NOT stalled when blockers shrank from 2 to 1, got stalled=%v reason=%q", stalled, reason)
	}

	// Case 3: Two consecutive zero-revise rounds with non-shrinking blockers -> STALLED.
	dStalled := &discussion{
		Participants: participants,
		Rounds: []discussionRound{
			makeRound(1, []string{"propose", "object"}),
			makeRound(2, []string{"agree", "object"}),
			makeRound(3, []string{"agree", "object"}),
		},
	}
	if stalled, _ := dStalled.detectStall(); !stalled {
		t.Fatalf("expected stalled on two consecutive zero-revise rounds with persistent blocker")
	}
}
