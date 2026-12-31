package bus

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	// Too few participants.
	r.bad("discuss.start", obj{
		"title":        "Too Small",
		"topic":        "Discuss caching",
		"participants": []obj{{"key": "arch", "agent": "codex"}},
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

	// Now that discussion is finished, codex SHOULD retire after 3s grace!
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
		t.Fatalf("expected codex to retire after discussion converged, closed=%v", h.closed)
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
