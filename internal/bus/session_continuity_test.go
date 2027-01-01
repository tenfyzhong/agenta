package bus

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
)

type failingStartHost struct {
	*discussionHost
	failNext bool
	closeErr error
}

func (h *failingStartHost) Start(ctx context.Context, l Launch) (string, string, error) {
	if h.failNext {
		h.failNext = false
		return "", "", errors.New("resume session missing")
	}
	return h.discussionHost.Start(ctx, l)
}

func (h *failingStartHost) CloseWorker(ctx context.Context, session, block string) error {
	if h.closeErr != nil {
		return h.closeErr
	}
	return h.discussionHost.CloseWorker(ctx, session, block)
}

func TestOpenCodeLiveSessionMultiTurnAndDiscussion(t *testing.T) {
	t.Run("delegate_queue_follow_up_stays_live", func(t *testing.T) {
		r, h, _ := setupDiscussion(t)
		d1 := r.call("delegate", obj{"agent": "opencode", "title": "Turn One", "task": "Analyze API design"})
		r.tick()
		if len(h.launches) != 1 {
			t.Fatalf("expected 1 launch, got %d", len(h.launches))
		}
		l := h.launches[0]
		w := r.worker(l)
		w.call("event", obj{"kind": "start", "session": "ses_oc1", "turn": "t1", "text": l.Prompt})
		ev1 := w.take()
		w.call("complete", obj{"delivery": ev1["id"], "summary": "First turn findings"})
		w.call("event", obj{"kind": "stop", "session": "ses_oc1", "turn": "t1"})

		// Enqueue follow-up on the same queue before idle exit expires.
		r.call("delegate", obj{"queue": d1["queue"], "title": "Turn Two", "task": "Compare tradeoff B"})
		r.tick()

		// OpenCode must stay live without closing or launching a second pane.
		if len(h.launches) != 1 || len(h.closed) != 0 {
			t.Fatalf("expected OpenCode follow-up to reuse live session, launches=%d closed=%v", len(h.launches), h.closed)
		}
		next := w.call("next", nil)
		prompt, _ := next["prompt"].(string)
		if prompt == "" {
			t.Fatal("expected OpenCode next prompt for follow-up delivery")
		}
		w.call("event", obj{"kind": "start", "session": "ses_oc1", "turn": "t2", "text": prompt})
		ev2 := w.take()
		if ev2["text"] != "Compare tradeoff B" {
			t.Fatalf("unexpected second turn assignment: %+v", ev2)
		}
		w.call("complete", obj{"delivery": ev2["id"], "summary": "Second turn findings"})
		w.call("event", obj{"kind": "stop", "session": "ses_oc1", "turn": "t2"})
	})

	t.Run("discussion_rounds_stay_live_without_closing", func(t *testing.T) {
		r, h, _ := setupDiscussion(t)
		started := r.call("discuss.start", obj{
			"title":      "OpenCode Live Debate",
			"topic":      "Compare storage formats",
			"max_rounds": 2,
			"participants": []obj{
				{"key": "oc", "agent": "opencode"},
				{"key": "pi", "agent": "pi"},
			},
		})
		teamID := started["team"].(string)
		discID := started["discussion"].(string)
		r.tick()
		if len(h.launches) != 2 {
			t.Fatalf("expected 2 launches, got %d", len(h.launches))
		}
		var ocLaunch, piLaunch Launch
		for _, l := range h.launches {
			if l.Provider == "opencode" {
				ocLaunch = l
			} else {
				piLaunch = l
			}
		}
		wOC := r.worker(ocLaunch)
		wPI := r.worker(piLaunch)
		wOC.call("event", obj{"kind": "start", "session": "ses_oc2", "turn": "r1", "text": ocLaunch.Prompt})
		evOC1 := wOC.take()
		confirmAllRequired(wOC, evOC1)
		wOC.call("complete", obj{"delivery": evOC1["id"], "summary": "OC R1", "stance": "propose"})
		wOC.call("event", obj{"kind": "stop", "session": "ses_oc2", "turn": "r1"})

		// Even if ExitAfter were somehow expired while peer is still working, OpenCode must stay live.
		r.tick()
		if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
			m := tx.member(ocLaunch.Member)
			if m.ExitAfter != 0 {
				t.Fatalf("live OpenCode participant in active discussion should not arm ExitAfter: %d", m.ExitAfter)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		evPI1 := wPI.take()
		confirmAllRequired(wPI, evPI1)
		wPI.call("complete", obj{"delivery": evPI1["id"], "summary": "PI R1", "stance": "concerns"})
		r.tick()

		if len(h.launches) != 2 || len(h.closed) != 0 {
			t.Fatalf("OpenCode discussion round 2 must reuse live pane, launches=%d closed=%v", len(h.launches), h.closed)
		}
		nextOC := wOC.call("next", nil)
		promptOC, _ := nextOC["prompt"].(string)
		if promptOC == "" {
			t.Fatal("expected round 2 prompt via next for OpenCode")
		}
		wOC.call("event", obj{"kind": "start", "session": "ses_oc2", "turn": "r2", "text": promptOC})
		evOC2 := wOC.take()
		confirmAllRequired(wOC, evOC2)
		wOC.call("complete", obj{"delivery": evOC2["id"], "summary": "OC R2", "stance": "agree"})
		wOC.call("event", obj{"kind": "stop", "session": "ses_oc2", "turn": "r2"})

		nextPI := wPI.call("next", nil)
		if nextPI["prompt"] == "" {
			t.Fatal("expected round 2 prompt via next for Pi")
		}
		evPI2 := wPI.take()
		confirmAllRequired(wPI, evPI2)
		wPI.call("complete", obj{"delivery": evPI2["id"], "summary": "PI R2", "stance": "agree"})

		info := r.call("read", obj{"ref": discID})
		if info["state"] != "converged" {
			t.Fatalf("expected converged discussion, got %+v", info)
		}
	})
}

func TestResumeSessionContinuityAcrossDelegateAndDiscussion(t *testing.T) {
	for _, provider := range []string{"agy", "claude"} {
		t.Run(provider+"/delegate_queue_resumes_and_preserves_plan_reads", func(t *testing.T) {
			r, baseHost, _ := setupDiscussion(t)
			h := &failingStartHost{discussionHost: baseHost}
			r.b.host = h

			planRef := r.draftPlanOnly()
			d1 := r.call("delegate", obj{
				"agent":    provider,
				"plan_ref": planRef,
				"title":    "First Turn",
				"task":     "Inspect cache plan",
			})
			teamID := d1["team"].(string)
			r.tick()
			if len(h.launches) != 1 || h.launches[0].ResumeSession != "" {
				t.Fatalf("initial launch must not set ResumeSession: %+v", h.launches)
			}
			l1 := h.launches[0]
			w1 := r.worker(l1)
			const sessID = "550e8400-e29b-41d4-a716-446655440000"
			w1.call("event", obj{"kind": "start", "session": sessID, "turn": "t1", "text": l1.Prompt})
			ev1 := w1.take()
			if ev1["plan_read_required"] != true {
				t.Fatalf("expected plan_read_required on initial turn, got %+v", ev1)
			}
			confirmAllRequired(w1, ev1)
			w1.call("complete", obj{"delivery": ev1["id"], "summary": "Analyzed plan"})
			w1.call("event", obj{"kind": "stop", "session": sessID, "turn": "t1"})

			// Retire idle worker after turn 1 completes.
			r.tick()
			if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
				m := tx.member(l1.Member)
				m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
				tx.dirty = true
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			r.tick()

			// Follow-up on same queue with same plan_ref must pass ResumeSession and preserve PlanReads.
			r.call("delegate", obj{
				"queue":    d1["queue"],
				"plan_ref": planRef,
				"title":    "Second Turn",
				"task":     "Dive into invalidation edge cases",
			})
			r.tick()
			if len(h.launches) != 2 {
				t.Fatalf("expected 2 launches, got %d", len(h.launches))
			}
			l2 := h.launches[1]
			if l2.ResumeSession != sessID {
				t.Fatalf("expected ResumeSession=%q on follow-up launch, got %q", sessID, l2.ResumeSession)
			}
			w2 := r.worker(l2)
			w2.call("event", obj{"kind": "start", "session": sessID, "turn": "t2", "text": l2.Prompt})
			ev2 := w2.take()
			if ev2["plan_read_required"] == true {
				t.Fatalf("resumed session %q should preserve PlanReads for unchanged plan_ref, got %+v", sessID, ev2)
			}
			w2.call("complete", obj{"delivery": ev2["id"], "summary": "Edge cases covered"})
			w2.call("event", obj{"kind": "stop", "session": sessID, "turn": "t2"})
			w2.call("offline", nil)

			// Third turn: simulate failed launch with stale ResumeSession -> retry must clear ResumeSession and fall back cleanly.
			h.failNext = true
			d3 := r.call("delegate", obj{
				"queue":    d1["queue"],
				"plan_ref": planRef,
				"title":    "Third Turn",
				"task":     "Verify fallback after failed resume",
			})
			r.tick()
			if len(h.launches) != 2 {
				t.Fatalf("failed start should not append to recorded launches, got %d", len(h.launches))
			}
			r.call("retry", obj{"task": d3["task"]})
			r.tick()
			if len(h.launches) != 3 {
				t.Fatalf("expected retry launch after failed resume, got %d", len(h.launches))
			}
			if h.launches[2].ResumeSession != "" {
				t.Fatalf("retry after failed launch must clear ResumeSession for fresh fallback, got %q", h.launches[2].ResumeSession)
			}
			w3 := r.worker(h.launches[2])
			w3.call("event", obj{"kind": "start", "session": "conv_fresh_02", "turn": "t3", "text": h.launches[2].Prompt})
			ev3 := w3.take()
			if ev3["plan_read_required"] != true {
				t.Fatalf("fresh fallback session must require reading plan_ref again, got %+v", ev3)
			}
		})

		t.Run(provider+"/taken_over_never_preserves_resume_session", func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			d1 := r.call("delegate", obj{"agent": provider, "title": "Takeover Test", "task": "Inspect code"})
			r.tick()
			l1 := h.launches[0]
			w1 := r.worker(l1)
			w1.call("event", obj{"kind": "start", "session": "conv_human_01", "turn": "t1", "text": l1.Prompt})
			ev1 := w1.take()
			w1.call("complete", obj{"delivery": ev1["id"], "summary": "Done"})
			w1.call("event", obj{"kind": "stop", "session": "conv_human_01", "turn": "t1"})
			// Human sends manual message in the pane -> TakenOver = true.
			w1.call("event", obj{"kind": "start", "session": "conv_human_01", "turn": "t_manual", "text": "human question"})
			w1.call("event", obj{"kind": "stop", "session": "conv_human_01", "turn": "t_manual"})
			w1.call("offline", nil)

			r.call("delegate", obj{"queue": d1["queue"], "title": "Next After Human", "task": "Separate task"})
			r.tick()
			if len(h.launches) != 2 {
				t.Fatalf("expected 2 launches, got %d", len(h.launches))
			}
			if h.launches[1].ResumeSession != "" {
				t.Fatalf("taken-over session must never be resumed automatically, got %q", h.launches[1].ResumeSession)
			}
		})
	}
}

func TestOneOnOneContinuousDiscussion(t *testing.T) {
	for _, provider := range []string{"codex", "opencode", "pi", "agy", "claude"} {
		t.Run(provider, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			started := r.call("discuss.start", obj{
				"title":      "1v1 Architecture Chat",
				"topic":      "Should we add a local write-ahead cache?",
				"max_rounds": 3,
				"participants": []obj{
					{"key": "partner", "agent": provider, "focus": "Latency and durability"},
				},
			})
			teamID := started["team"].(string)
			discID := started["discussion"].(string)
			cursor := int64(started["cursor"].(float64))
			r.tick()

			if len(h.launches) != 1 {
				t.Fatalf("expected 1 launch, got %d", len(h.launches))
			}
			l1 := h.launches[0]
			w1 := r.worker(l1)
			const sessID = "550e8400-e29b-41d4-a716-446655440001"
			if provider == "codex" || provider == "agy" || provider == "claude" || provider == "opencode" {
				w1.call("event", obj{"kind": "start", "session": sessID, "turn": "r1", "text": l1.Prompt})
			}
			ev1 := w1.take()
			confirmAllRequired(w1, ev1)
			w1.call("complete", obj{"delivery": ev1["id"], "summary": "Propose SQLite WAL with memory LRU", "stance": "propose"})
			if provider == "codex" || provider == "agy" || provider == "claude" || provider == "opencode" {
				w1.call("event", obj{"kind": "stop", "session": sessID, "turn": "r1"})
			}

			// After Round 1 in a 1v1 discussion, Broker must pause in awaiting_reply (NOT auto-queue Round 2)
			// and wake root with discussion.turn_ready + AllDone=true.
			info1 := r.call("read", obj{"ref": discID})
			if info1["state"] != "awaiting_reply" || int(info1["round"].(float64)) != 1 {
				t.Fatalf("expected awaiting_reply at round 1, got %+v", info1)
			}
			request := r.waitFor(teamID)
			request.After = cursor
			waitRes, err := r.b.WaitEvents(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if !waitRes.AllDone || len(waitRes.Events) != 1 || waitRes.Events[0].Kind != "discussion.turn_ready" {
				t.Fatalf("expected AllDone=true and discussion.turn_ready, got %+v", waitRes)
			}

			// Capacity slot must remain reserved while awaiting_reply (cannot add 6 more workers).
			r.bad("delegate", obj{"agent": "pi", "count": 6, "task": "should exceed 6"})

			// Drain discussion.turn_ready and tick idle exit logic.
			rootEvs := r.call("receive", obj{})["events"].([]any)
			if len(rootEvs) != 1 || rootEvs[0].(obj)["type"] != "discussion.turn_ready" {
				t.Fatalf("expected discussion.turn_ready in root inbox, got %+v", rootEvs)
			}
			r.tick()

			// All discussion workers stay open while idle in awaiting_reply so
			// neither the worker pane nor the team tab closes between turns.
			if provider == "agy" || provider == "claude" {
				if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
					m := tx.member(l1.Member)
					m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
					tx.dirty = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				r.tick()
				if len(h.closed) != 0 {
					t.Fatalf("%s must stay open while idle in awaiting_reply until next turn is assigned, closed=%v", provider, h.closed)
				}
			} else {
				if len(h.closed) != 0 {
					t.Fatalf("%s live worker must stay open during awaiting_reply, closed=%v", provider, h.closed)
				}
			}

			// Main agent replies via discuss.continue with guidance -> Round 2 runs on the SAME session!
			cont := r.call("discuss.continue", obj{
				"discussion": discID,
				"guidance":   "Memory budget is capped at 32 MiB. How do we bound LRU eviction?",
			})
			if cont["state"] != "running" || int(cont["round"].(float64)) != 2 || int(cont["max_rounds"].(float64)) != 3 {
				t.Fatalf("unexpected discuss.continue receipt: %+v", cont)
			}
			r.tick()
			if provider == "agy" || provider == "claude" {
				// Now that R2 is assigned (a.Active != ""), expiring the 3s grace
				// recycles ONLY the worker pane and immediately resumes with --resume.
				if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
					m := tx.member(l1.Member)
					m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
					tx.dirty = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				r.tick()
				r.tick()
			}

			var w2 client
			var r2Prompt string
			if provider == "agy" || provider == "claude" {
				if len(h.launches) != 2 {
					t.Fatalf("%s expected resumed launch for R2, got %d launches", provider, len(h.launches))
				}
				if h.launches[1].ResumeSession != sessID {
					t.Fatalf("%s expected R2 ResumeSession=%q, got %q", provider, sessID, h.launches[1].ResumeSession)
				}
				w2 = r.worker(h.launches[1])
				r2Prompt = h.launches[1].Prompt
				w2.call("event", obj{"kind": "start", "session": sessID, "turn": "r2", "text": r2Prompt})
			} else {
				if len(h.launches) != 1 || len(h.closed) != 0 {
					t.Fatalf("%s must reuse live pane for R2 without relaunch, launches=%d closed=%v", provider, len(h.launches), h.closed)
				}
				w2 = w1
				if provider == "codex" {
					if len(h.wakes) == 0 {
						t.Fatal("expected Codex wake for R2")
					}
					r2Prompt = h.wakes[len(h.wakes)-1]
					w2.call("event", obj{"kind": "start", "session": sessID, "turn": "r2", "text": r2Prompt})
				} else {
					next := w2.call("next", nil)
					r2Prompt, _ = next["prompt"].(string)
					if r2Prompt == "" {
						t.Fatalf("%s expected R2 prompt from next", provider)
					}
					if provider == "opencode" {
						w2.call("event", obj{"kind": "start", "session": sessID, "turn": "r2", "text": r2Prompt})
					}
				}
			}

			ev2 := w2.take()
			confirmAllRequired(w2, ev2)
			w2.call("complete", obj{"delivery": ev2["id"], "summary": "Cap LRU by byte weight at 32 MiB", "stance": "agree"})
			if provider == "codex" || provider == "agy" || provider == "claude" || provider == "opencode" {
				w2.call("event", obj{"kind": "stop", "session": sessID, "turn": "r2"})
			}

			// Round 2 finished (< max_rounds 3) -> back to awaiting_reply with queued discussion.turn_ready.
			info2 := r.call("read", obj{"ref": discID})
			if info2["state"] != "awaiting_reply" || int(info2["round"].(float64)) != 2 {
				t.Fatalf("expected awaiting_reply at round 2, got %+v", info2)
			}

			// Conclude directly without draining turn_ready -> must retire queued discussion.turn_ready cleanly.
			concluded := r.call("discuss.conclude", obj{"discussion": discID})
			if concluded["state"] != "concluded" || concluded["summary_ref"] == "" {
				t.Fatalf("unexpected conclude response: %+v", concluded)
			}
			leftover := r.call("receive", obj{})["events"].([]any)
			if len(leftover) != 0 {
				t.Fatalf("conclude must retire queued discussion.turn_ready, got %+v", leftover)
			}
		})
	}
}

func TestResumeBlockedUntilOldPaneConfirmedClosedOrMoved(t *testing.T) {
	for _, tc := range []struct {
		name     string
		closeErr error
	}{
		{"close_timeout_failure", errors.New("rex close timed out")},
		{"pane_moved_by_user", rex.ErrWorkerMoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, baseHost, _ := setupDiscussion(t)
			h := &failingStartHost{discussionHost: baseHost, closeErr: tc.closeErr}
			r.b.host = h

			planRef := r.draftPlanOnly()
			d1 := r.call("delegate", obj{"agent": "agy", "plan_ref": planRef, "title": "Turn 1", "task": "Inspect plan"})
			teamID := d1["team"].(string)
			r.tick()
			l1 := h.launches[0]
			w1 := r.worker(l1)
			w1.call("event", obj{"kind": "start", "session": "conv_old_pane", "turn": "t1", "text": l1.Prompt})
			ev1 := w1.take()
			confirmAllRequired(w1, ev1)
			w1.call("complete", obj{"delivery": ev1["id"], "summary": "Turn 1 done"})
			w1.call("event", obj{"kind": "stop", "session": "conv_old_pane", "turn": "t1"})

			// Retire idle pane, but CloseWorker fails or reports ErrWorkerMoved.
			r.tick()
			if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
				m := tx.member(l1.Member)
				m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
				tx.dirty = true
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			r.tick()

			// Enqueue follow-up while old pane was NOT confirmed closed.
			r.call("delegate", obj{"queue": d1["queue"], "plan_ref": planRef, "title": "Turn 2", "task": "Next step"})
			r.tick()
			if len(h.launches) != 2 {
				t.Fatalf("expected 2 launches, got %d", len(h.launches))
			}
			if h.launches[1].ResumeSession != "" {
				t.Fatalf("%s: must NOT resume while old pane is unclosed/moved, got ResumeSession=%q", tc.name, h.launches[1].ResumeSession)
			}
			w2 := r.worker(h.launches[1])
			w2.call("event", obj{"kind": "start", "session": "conv_new_pane", "turn": "t2", "text": h.launches[1].Prompt})
			ev2 := w2.take()
			if ev2["plan_read_required"] != true {
				t.Fatalf("%s: fresh fallback session must require plan read again, got %+v", tc.name, ev2)
			}
		})
	}
}

func TestClosedDiscussionNeverPreservesResumeSessionAfterGraceExit(t *testing.T) {
	for _, closeOrder := range []string{"close_before_exit", "exit_before_close"} {
		t.Run(closeOrder, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			started := r.call("discuss.start", obj{
				"title":      "Conclude Resume Guard",
				"topic":      "Verify closed discussion never leaks resume session.",
				"max_rounds": 3,
				"participants": []obj{
					{"key": "partner", "agent": "claude"},
				},
			})
			teamID := started["team"].(string)
			discID := started["discussion"].(string)
			part := started["participants"].([]any)[0].(obj)
			queue := part["queue"].(string)
			r.tick()
			l1 := h.launches[0]
			w1 := r.worker(l1)
			const sessID = "550e8400-e29b-41d4-a716-446655440099"
			w1.call("event", obj{"kind": "start", "session": sessID, "turn": "r1", "text": l1.Prompt})
			ev1 := w1.take()
			confirmAllRequired(w1, ev1)
			w1.call("complete", obj{"delivery": ev1["id"], "summary": "R1 complete", "stance": "propose"})
			w1.call("event", obj{"kind": "stop", "session": sessID, "turn": "r1"})

			// M3: While in awaiting_reply, read(ref=discID, view=full) must return Round 1 doc, NOT TopicRef.
			full1 := r.call("read", obj{"ref": discID, "view": "full"})
			if !strings.Contains(full1["text"].(string), "R1 complete") {
				t.Fatalf("awaiting_reply full read returned wrong doc (missing R1 response): %+v", full1)
			}

			expireAndRetire := func() {
				r.tick()
				if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
					m := tx.member(l1.Member)
					m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
					tx.dirty = true
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				r.tick()
			}

			if closeOrder == "close_before_exit" {
				r.call("discuss.conclude", obj{"discussion": discID})
				expireAndRetire()
			} else {
				// Queue Round 2 so manualInbox retires the old pane cleanly with
				// ResumeSession saved while offline, then conclude before R2 launches.
				r.call("discuss.continue", obj{"discussion": discID, "guidance": "Follow-up before conclude"})
				expireAndRetire()
				r.call("discuss.conclude", obj{"discussion": discID})
			}

			// Reusing the participant queue via delegate must NOT inherit the concluded discussion's session.
			r.call("delegate", obj{"queue": queue, "title": "Unrelated Task", "task": "Inspect unrelated file"})
			r.tick()
			if len(h.launches) != 2 {
				t.Fatalf("expected 2 launches, got %d", len(h.launches))
			}
			if h.launches[1].ResumeSession != "" {
				t.Fatalf("%s: closed discussion leaked ResumeSession=%q", closeOrder, h.launches[1].ResumeSession)
			}
		})
	}
}

func TestClaudeRejectsNonUUIDResumeAndFallsBackFresh(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	d1 := r.call("delegate", obj{"agent": "claude", "title": "Bad Session Name", "task": "Inspect code"})
	r.tick()
	l1 := h.launches[0]
	w1 := r.worker(l1)
	w1.call("event", obj{"kind": "start", "session": "my.search.term", "turn": "t1", "text": l1.Prompt})
	ev1 := w1.take()
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "Done"})
	w1.call("event", obj{"kind": "stop", "session": "my.search.term", "turn": "t1"})
	w1.call("offline", nil)

	r.call("delegate", obj{"queue": d1["queue"], "title": "Follow Up", "task": "Next check"})
	r.tick()
	if len(h.launches) != 2 {
		t.Fatalf("expected 2 launches, got %d", len(h.launches))
	}
	if h.launches[1].ResumeSession != "" {
		t.Fatalf("non-UUID Claude session must never be passed to --resume, got %q", h.launches[1].ResumeSession)
	}
}

func TestOpenCodeDeliveryFailedAllowsRetryAndLateConfirmation(t *testing.T) {
	for _, recovery := range []string{"retry", "late_start"} {
		t.Run(recovery, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			d1 := r.call("delegate", obj{"agent": "opencode", "title": "Turn 1", "task": "First check"})
			r.tick()
			l := h.launches[0]
			w := r.worker(l)
			w.call("event", obj{"kind": "start", "session": "ses_oc_fail", "turn": "t1", "text": l.Prompt})
			ev1 := w.take()
			w.call("complete", obj{"delivery": ev1["id"], "summary": "Done 1"})
			w.call("event", obj{"kind": "stop", "session": "ses_oc_fail", "turn": "t1"})
			r.take()

			d2 := r.call("delegate", obj{"queue": d1["queue"], "title": "Turn 2", "task": "Second check"})
			r.tick()
			next := w.call("next", nil)
			prompt := next["prompt"].(string)
			// Simulate OpenCode plugin prompt rejection reporting delivery_failed.
			taskInfo := r.call("read", obj{"ref": d2["task"]})
			w.call("event", obj{"kind": "delivery_failed", "session": "ses_oc_fail", "turn": taskInfo["message"], "text": "session busy"})

			blocked := r.take()
			if blocked["type"] != "task.blocked" {
				t.Fatalf("expected task.blocked notice on delivery_failed, got %+v", blocked)
			}
			state := r.call("read", obj{"ref": d2["task"]})["state"]
			if state != "awaiting_result" {
				t.Fatalf("expected awaiting_result after delivery_failed, got %v", state)
			}

			if recovery == "retry" {
				r.call("retry", obj{"task": d2["task"]})
				r.tick()
				retryNext := w.call("next", nil)
				if retryNext["prompt"] == "" {
					t.Fatal("expected retry prompt after delivery_failed")
				}
				w.call("event", obj{"kind": "start", "session": "ses_oc_fail", "turn": "t2", "text": retryNext["prompt"]})
			} else {
				// Late start hook confirms the original delivery without retry.
				w.call("event", obj{"kind": "start", "session": "ses_oc_fail", "turn": "t2", "text": prompt})
			}
			ev2 := w.take()
			w.call("complete", obj{"delivery": ev2["id"], "summary": "Recovered 2"})
			if got := r.call("read", obj{"ref": d2["task"]})["state"]; got != "done" {
				t.Fatalf("expected task done after %s recovery, got %v", recovery, got)
			}
		})
	}
}

func TestCloseTimeoutRevokesResumeEvenWhenLaterCleanupSucceeds(t *testing.T) {
	r, baseHost, _ := setupDiscussion(t)
	h := &failingStartHost{discussionHost: baseHost, closeErr: errors.New("rex close timed out")}
	r.b.host = h

	planRef := r.draftPlanOnly()
	d1 := r.call("delegate", obj{"agent": "agy", "plan_ref": planRef, "title": "Turn 1", "task": "Inspect plan"})
	teamID := d1["team"].(string)
	r.tick()
	l1 := h.launches[0]
	w1 := r.worker(l1)
	w1.call("event", obj{"kind": "start", "session": "conv_timed_out_close", "turn": "t1", "text": l1.Prompt})
	ev1 := w1.take()
	confirmAllRequired(w1, ev1)
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "Turn 1 done"})
	w1.call("event", obj{"kind": "stop", "session": "conv_timed_out_close", "turn": "t1"})

	// Retire pane; first close times out (identity already revoked, takeover unobservable).
	r.tick()
	if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
		m := tx.member(l1.Member)
		m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()

	// Later (after 15s backoff), cleanup retry succeeds BEFORE any new task is delegated.
	h.closeErr = nil
	if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
		for k, p := range tx.PendingCloses {
			p.RetryAfter = time.Now().Add(-5 * time.Second).Unix()
			tx.PendingCloses[k] = p
		}
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()

	// Now delegate Turn 2: later cleanup must NOT re-enable the invalidated resume candidate!
	r.call("delegate", obj{"queue": d1["queue"], "plan_ref": planRef, "title": "Turn 2", "task": "Next step"})
	r.tick()
	if len(h.launches) != 2 {
		t.Fatalf("expected 2 launches, got %d", len(h.launches))
	}
	if h.launches[1].ResumeSession != "" {
		t.Fatalf("later cleanup retry must NOT re-enable resume after initial close timeout, got %q", h.launches[1].ResumeSession)
	}
	w2 := r.worker(h.launches[1])
	w2.call("event", obj{"kind": "start", "session": "conv_fresh_after_timeout", "turn": "t2", "text": h.launches[1].Prompt})
	ev2 := w2.take()
	if ev2["plan_read_required"] != true {
		t.Fatalf("fresh launch after close timeout must require plan read again, got %+v", ev2)
	}
}

type blockingPrepareHost struct {
	*discussionHost
	onPrepare func(Launch)
}

func (h *blockingPrepareHost) Prepare(ctx context.Context, l Launch, deps []string) (string, string, error) {
	if h.onPrepare != nil {
		h.onPrepare(l)
	}
	return h.discussionHost.Prepare(ctx, l, deps)
}

func TestDiscussionClosedDuringPrepareClearsStaleResumeBeforeStart(t *testing.T) {
	for _, closeMethod := range []string{"discuss.conclude", "discuss.cancel"} {
		t.Run(closeMethod, func(t *testing.T) {
			r, baseHost, _ := setupDiscussion(t)
			h := &blockingPrepareHost{discussionHost: baseHost}
			r.b.host = h

			started := r.call("discuss.start", obj{
				"title":      "Prepare Race Guard",
				"topic":      "Verify concluding during Prepare never passes stale ResumeSession to Start.",
				"max_rounds": 3,
				"participants": []obj{
					{"key": "partner", "agent": "claude"},
				},
			})
			teamID := started["team"].(string)
			discID := started["discussion"].(string)
			part := started["participants"].([]any)[0].(obj)
			queue := part["queue"].(string)
			r.tick()
			l1 := h.launches[0]
			w1 := r.worker(l1)
			const sessID = "550e8400-e29b-41d4-a716-446655440077"
			w1.call("event", obj{"kind": "start", "session": sessID, "turn": "r1", "text": l1.Prompt})
			ev1 := w1.take()
			confirmAllRequired(w1, ev1)
			w1.call("complete", obj{"delivery": ev1["id"], "summary": "R1 complete", "stance": "propose"})
			w1.call("event", obj{"kind": "stop", "session": sessID, "turn": "r1"})

			// Queue an unrelated normal task on the same queue so manualInbox
			// retires partner cleanly with ResumeSession saved, then close the
			// discussion during the fresh launch's Prepare phase!
			r.call("delegate", obj{"queue": queue, "title": "Normal Task", "task": "Inspect normal file"})
			r.tick()
			if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
				m := tx.member(l1.Member)
				m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
				tx.dirty = true
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			r.tick() // retires old pane and requeues Normal Task with ResumeSession saved

			closedDuringPrepare := false
			h.onPrepare = func(l Launch) {
				if l.Task == l1.Task || closedDuringPrepare {
					return
				}
				closedDuringPrepare = true
				r.call(closeMethod, obj{"discussion": discID})
			}
			r.tick()
			if !closedDuringPrepare {
				t.Fatal("expected Prepare hook to close discussion")
			}
			if len(h.launches) != 2 {
				t.Fatalf("expected 2 launches, got %d", len(h.launches))
			}
			if h.launches[1].ResumeSession != "" {
				t.Fatalf("%s during Prepare must clear Launch.ResumeSession before Start, got %q", closeMethod, h.launches[1].ResumeSession)
			}
		})
	}
}

func TestOpenCodeLateStartAfterRetryDoesNotTriggerFalseTakeover(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	d1 := r.call("delegate", obj{"agent": "opencode", "title": "Turn 1", "task": "First check"})
	teamID := d1["team"].(string)
	r.tick()
	l := h.launches[0]
	w := r.worker(l)
	w.call("event", obj{"kind": "start", "session": "ses_oc_late", "turn": "t1", "text": l.Prompt})
	ev1 := w.take()
	w.call("complete", obj{"delivery": ev1["id"], "summary": "Done 1"})
	w.call("event", obj{"kind": "stop", "session": "ses_oc_late", "turn": "t1"})
	r.take()

	d2 := r.call("delegate", obj{"queue": d1["queue"], "title": "Turn 2", "task": "Second check"})
	r.tick()
	firstNext := w.call("next", nil)
	stalePrompt := firstNext["prompt"].(string)
	taskInfo := r.call("read", obj{"ref": d2["task"]})
	w.call("event", obj{"kind": "delivery_failed", "session": "ses_oc_late", "turn": taskInfo["message"], "text": "confirmation timed out"})
	r.take()

	// Owner explicitly retries -> cancels old message and queues a fresh delivery.
	r.call("retry", obj{"task": d2["task"]})
	r.tick()

	// Late inbox.delivered for the OLD cancelled prompt arrives before next claims the retry.
	w.call("event", obj{"kind": "start", "session": "ses_oc_late", "turn": "stale_t2", "text": stalePrompt})
	w.call("event", obj{"kind": "stop", "session": "ses_oc_late", "turn": "stale_t2"})

	// Worker must NOT be marked TakenOver; it must still pick up the retried delivery and finish.
	if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
		if tx.member(l.Member).TakenOver {
			t.Fatal("stale cancelled delivery start must NOT mark worker TakenOver")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	retryNext := w.call("next", nil)
	if retryNext["prompt"] == "" {
		t.Fatal("expected retried delivery prompt after stale turn finished")
	}
	w.call("event", obj{"kind": "start", "session": "ses_oc_late", "turn": "retry_t2", "text": retryNext["prompt"]})
	ev2 := w.take()
	w.call("complete", obj{"delivery": ev2["id"], "summary": "Recovered 2"})
	if got := r.call("read", obj{"ref": d2["task"]})["state"]; got != "done" {
		t.Fatalf("expected task done after interleaved retry, got %v", got)
	}
}

type cancellingCloseHost struct {
	*discussionHost
	cancelClose func()
	closeErr    error
}

func (h *cancellingCloseHost) CloseWorker(ctx context.Context, session, block string) error {
	if h.cancelClose != nil {
		h.cancelClose()
		h.cancelClose = nil
	}
	if h.closeErr != nil {
		return h.closeErr
	}
	return ctx.Err()
}

func TestCancelledCloseDuringDaemonShutdownNeverRestoresResumeAfterRestart(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bus.sqlite")
	baseHost := &discussionHost{}
	h := &cancellingCloseHost{discussionHost: baseHost}
	b, err := Open(dbPath, h)
	if err != nil {
		t.Fatal(err)
	}
	r := &client{t: t, b: b, r: Request{Directory: dir, Root: "root-shutdown"}}

	planRef := r.draftPlanOnly()
	d1 := r.call("delegate", obj{"agent": "agy", "plan_ref": planRef, "title": "Turn 1", "task": "Inspect plan"})
	teamID := d1["team"].(string)
	r.tick()
	l1 := baseHost.launches[0]
	w1 := r.worker(l1)
	w1.call("event", obj{"kind": "start", "session": "conv_shutdown_close", "turn": "t1", "text": l1.Prompt})
	ev1 := w1.take()
	confirmAllRequired(w1, ev1)
	w1.call("complete", obj{"delivery": ev1["id"], "summary": "Turn 1 done"})
	w1.call("event", obj{"kind": "stop", "session": "conv_shutdown_close", "turn": "t1"})

	// Expire idle timer so Tick retires worker and calls CloseWorker.
	r.tick()
	if err := b.update(context.Background(), teamID, func(tx *transaction) error {
		m := tx.member(l1.Member)
		m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate daemon shutdown cancelling ctx while CloseWorker is in flight.
	// First verify retrying Tick in the SAME broker (without reopening!) cannot
	// re-enable the session even when the post-close DB update was cancelled.
	tickCtx, cancelTick := context.WithCancel(context.Background())
	h.cancelClose = cancelTick
	_ = b.Tick(tickCtx)

	// Same broker recovers with a live context and CloseWorker now succeeds!
	h.cancelClose = nil
	h.closeErr = nil
	// Force RetryAfter ready if persisted, then Tick in the SAME broker.
	if err := b.update(context.Background(), teamID, func(tx *transaction) error {
		for k, p := range tx.PendingCloses {
			p.RetryAfter = time.Now().Add(-5 * time.Second).Unix()
			tx.PendingCloses[k] = p
		}
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.tick()

	// Delegate Turn 2 in the SAME broker: must NOT resume after the failed/cancelled close!
	r.call("delegate", obj{"queue": d1["queue"], "plan_ref": planRef, "title": "Turn 2 Same Broker", "task": "Next step same broker"})
	r.tick()
	if len(baseHost.launches) != 2 {
		t.Fatalf("expected 2 launches in same broker, got %d", len(baseHost.launches))
	}
	if baseHost.launches[1].ResumeSession != "" {
		t.Fatalf("same-broker cleanup retry must NOT re-enable resume after cancelled close, got %q", baseHost.launches[1].ResumeSession)
	}
	wSame := r.worker(baseHost.launches[1])
	wSame.call("event", obj{"kind": "start", "session": "conv_same_broker_fresh", "turn": "t2", "text": baseHost.launches[1].Prompt})
	evSame := wSame.take()
	if evSame["plan_read_required"] != true {
		t.Fatalf("fresh launch in same broker must require plan read again, got %+v", evSame)
	}
	confirmAllRequired(wSame, evSame)
	wSame.call("complete", obj{"delivery": evSame["id"], "summary": "Turn 2 done"})
	wSame.call("event", obj{"kind": "stop", "session": "conv_same_broker_fresh", "turn": "t2"})

	// Now also test the daemon-restart path: expire idle timer, cancel during CloseWorker, reopen DB.
	r.tick()
	if err := b.update(context.Background(), teamID, func(tx *transaction) error {
		m := tx.member(l1.Member)
		m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
		tx.dirty = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tickCtx2, cancelTick2 := context.WithCancel(context.Background())
	h.cancelClose = cancelTick2
	_ = b.Tick(tickCtx2)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}

	// Restart daemon on the same SQLite DB with a healthy host whose CloseWorker succeeds.
	restartedHost := &discussionHost{}
	b2, err := Open(dbPath, restartedHost)
	if err != nil {
		t.Fatal(err)
	}
	defer b2.Close()
	r2 := &client{t: t, b: b2, r: Request{Directory: dir, Root: "root-shutdown"}}

	// Cleanup succeeds on the first Tick after restart.
	r2.tick()

	// Delegate Turn 2 on the same queue: restarted cleanup must NEVER restore the pre-shutdown session or PlanReads.
	r2.call("delegate", obj{"queue": d1["queue"], "plan_ref": planRef, "title": "Turn 2", "task": "Next step"})
	r2.tick()
	if len(restartedHost.launches) != 1 {
		t.Fatalf("expected 1 launch after restart, got %d", len(restartedHost.launches))
	}
	if restartedHost.launches[0].ResumeSession != "" {
		t.Fatalf("daemon restart cleanup must NOT re-enable resume after cancelled close, got %q", restartedHost.launches[0].ResumeSession)
	}
	w2 := r2.worker(restartedHost.launches[0])
	w2.call("event", obj{"kind": "start", "session": "conv_fresh_restart", "turn": "t2", "text": restartedHost.launches[0].Prompt})
	ev2 := w2.take()
	if ev2["plan_read_required"] != true {
		t.Fatalf("fresh launch after restart must require plan read again, got %+v", ev2)
	}
}

func TestOpenCodeLateCancelledStartAfterReplacementStartedIsFenced(t *testing.T) {
	r, h, _ := setupDiscussion(t)
	d1 := r.call("delegate", obj{"agent": "opencode", "title": "Turn 1", "task": "First check"})
	r.tick()
	l := h.launches[0]
	w := r.worker(l)
	w.call("event", obj{"kind": "start", "session": "ses_oc_fence", "turn": "t1", "text": l.Prompt})
	ev1 := w.take()
	w.call("complete", obj{"delivery": ev1["id"], "summary": "Done 1"})
	w.call("event", obj{"kind": "stop", "session": "ses_oc_fence", "turn": "t1"})
	r.take()

	// Task 2 attempt A times out -> owner retries -> attempt B is claimed and started.
	d2 := r.call("delegate", obj{"queue": d1["queue"], "title": "Turn 2", "task": "Second check"})
	r.tick()
	promptA := w.call("next", nil)["prompt"].(string)
	taskInfo := r.call("read", obj{"ref": d2["task"]})
	w.call("event", obj{"kind": "delivery_failed", "session": "ses_oc_fence", "turn": taskInfo["message"], "text": "timed out"})
	r.take()

	r.call("retry", obj{"task": d2["task"]})
	r.tick()
	promptB := w.call("next", nil)["prompt"].(string)
	w.call("event", obj{"kind": "start", "session": "ses_oc_fence", "turn": "turn_B", "text": promptB})

	// Stale cancelled delivery A arrives AFTER replacement B is already active!
	res := w.call("event", obj{"kind": "start", "session": "ses_oc_fence", "turn": "turn_A_stale", "text": promptA})
	if res["status"] != "ignored" {
		t.Fatalf("expected stale cancelled start after B started to be ignored, got %+v", res)
	}

	// B must still complete and accept its matching stop hook cleanly without being blocked.
	evB := w.take()
	w.call("complete", obj{"delivery": evB["id"], "summary": "B finished cleanly"})
	stopRes := w.call("event", obj{"kind": "stop", "session": "ses_oc_fence", "turn": "turn_B"})
	if stopRes["status"] != "ok" {
		t.Fatalf("expected B stop hook to be accepted (status=ok), got %+v", stopRes)
	}
	if got := r.call("read", obj{"ref": d2["task"]})["state"]; got != "done" {
		t.Fatalf("expected task done after B finished, got %v", got)
	}
}

func TestSingleParticipantFinalRoundAgreeEntersMaxRoundsNotConverged(t *testing.T) {
	for _, tc := range []struct {
		name      string
		maxRounds int
		withPlan  bool
	}{
		{"max_rounds_1_with_plan_agree", 1, true},
		{"max_rounds_2_open_topic_agree", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h, _ := setupDiscussion(t)
			params := obj{
				"title":      "1v1 Terminal Event",
				"topic":      "Verify 1v1 terminal round emits discussion.max_rounds even on agree.",
				"max_rounds": tc.maxRounds,
				"participants": []obj{
					{"key": "partner", "agent": "codex"},
				},
			}
			if tc.withPlan {
				params["plan_ref"] = r.draftPlanOnly()
			}
			started := r.call("discuss.start", params)
			discID := started["discussion"].(string)
			r.tick()
			l := h.launches[0]
			w := r.worker(l)
			w.call("event", obj{"kind": "start", "session": "s_1v1_term", "turn": "t1", "text": l.Prompt})
			ev1 := w.take()
			confirmAllRequired(w, ev1)
			w.call("complete", obj{"delivery": ev1["id"], "summary": "Round 1 agree", "stance": "agree"})
			w.call("event", obj{"kind": "stop", "session": "s_1v1_term", "turn": "t1"})

			if tc.maxRounds == 2 {
				r1Ev := r.take()
				if r1Ev["type"] != "discussion.turn_ready" {
					t.Fatalf("expected discussion.turn_ready after R1, got %+v", r1Ev)
				}
				r.call("discuss.continue", obj{"discussion": discID, "guidance": "Final check"})
				r.tick()
				ev2 := w.take()
				confirmAllRequired(w, ev2)
				w.call("complete", obj{"delivery": ev2["id"], "summary": "Round 2 agree", "stance": "agree"})
				w.call("event", obj{"kind": "stop", "session": "s_1v1_term", "turn": "t2"})
			}

			termEv := r.take()
			if termEv["type"] != "discussion.max_rounds" {
				t.Fatalf("%s: expected discussion.max_rounds terminal event, got %+v", tc.name, termEv)
			}
			info := r.call("read", obj{"ref": discID})
			if info["state"] != "max_rounds" {
				t.Fatalf("%s: expected discussion state max_rounds, got %+v", tc.name, info)
			}
		})
	}
}

type cleanupSpyDiscussionHost struct {
	*discussionHost
	cleanups []string
	destroys []string
}

func (h *cleanupSpyDiscussionHost) CleanupSession(_ context.Context, session, team string, _ []string) (bool, error) {
	h.cleanups = append(h.cleanups, session+":"+team)
	return false, nil
}

func (h *cleanupSpyDiscussionHost) DestroyEmptySession(_ context.Context, session string) (bool, error) {
	h.destroys = append(h.destroys, session)
	return true, nil
}

func TestDiscussionNeverAutoClosesDashboardOrTeamTab(t *testing.T) {
	t.Run("push_workers_reuse_same_session_after_max_rounds_and_keep_dashboard_after_conclude", func(t *testing.T) {
		r, baseHost, _ := setupDiscussion(t)
		h := &cleanupSpyDiscussionHost{discussionHost: baseHost}
		r.b.host = h

		started := r.call("discuss.start", obj{
			"title":      "Persistent Session Debate",
			"topic":      "Compare storage engines.",
			"max_rounds": 1,
			"participants": []obj{
				{"key": "partner", "agent": "codex"},
			},
		})
		discID := started["discussion"].(string)
		teamID := started["team"].(string)
		r.tick()
		l := h.launches[0]
		w := r.worker(l)
		w.call("event", obj{"kind": "start", "session": "codex_keep_1", "turn": "t1", "text": l.Prompt})
		ev1 := w.take()
		confirmAllRequired(w, ev1)
		w.call("complete", obj{"delivery": ev1["id"], "summary": "Round 1 proposal", "stance": "propose"})
		w.call("event", obj{"kind": "stop", "session": "codex_keep_1", "turn": "t1"})

		if got := r.call("read", obj{"ref": discID})["state"]; got != "max_rounds" {
			t.Fatalf("expected max_rounds after R1, got %v", got)
		}

		// Even past the 3s idle grace window, codex MUST remain online in its
		// existing pane while the discussion is open (not yet concluded/cancelled)
		// and dashboard/session cleanup MUST NOT run.
		if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
			tx.member(l.Member).ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
			tx.dirty = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		r.tick()
		if len(h.closed) != 0 || len(h.cleanups) != 0 || len(h.destroys) != 0 {
			t.Fatalf("open discussion must keep worker pane, dashboard, and team tab open; closed=%v cleanups=%v destroys=%v",
				h.closed, h.cleanups, h.destroys)
		}

		// Follow-up via discuss.continue MUST wake the SAME codex session as a
		// new turn without launching a new session or reopening the team tab.
		r.call("discuss.continue", obj{"discussion": discID, "guidance": "Now evaluate write amplification.", "rounds": 1})
		r.tick()
		if len(h.launches) != 1 || len(h.wakes) != 1 || len(h.closed) != 0 {
			t.Fatalf("follow-up must wake same codex session in-place; launches=%d wakes=%d closed=%v",
				len(h.launches), len(h.wakes), h.closed)
		}
		w.call("event", obj{"kind": "start", "session": "codex_keep_1", "turn": "t2", "text": h.wakes[0]})
		ev2 := w.take()
		confirmAllRequired(w, ev2)
		w.call("complete", obj{"delivery": ev2["id"], "summary": "Round 2 analysis", "stance": "agree"})
		w.call("event", obj{"kind": "stop", "session": "codex_keep_1", "turn": "t2"})

		// Explicitly conclude -> worker pane retires after 3s grace,
		// BUT dashboard & team Rex session MUST NOT be auto-closed!
		r.call("discuss.conclude", obj{"discussion": discID})
		r.tick()
		if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
			tx.member(l.Member).ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
			tx.dirty = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		r.tick()
		r.tick()
		if len(h.closed) != 1 {
			t.Fatalf("expected worker pane to retire after discuss.conclude, closed=%v", h.closed)
		}
		if len(h.cleanups) != 0 || len(h.destroys) != 0 {
			t.Fatalf("discussion team must NEVER auto-close dashboard or Rex session, cleanups=%v destroys=%v",
				h.cleanups, h.destroys)
		}
		// Daemon idle check must still allow clean idle exit once workers are offline.
		busy, err := r.b.hasWork(context.Background(), teamID)
		if err != nil {
			t.Fatal(err)
		}
		if busy {
			t.Fatal("concluded discussion with all workers offline should not block daemon idle exit")
		}
	})

	t.Run("manual_inbox_keeps_team_tab_and_dashboard_across_resume_and_conclude", func(t *testing.T) {
		r, baseHost, _ := setupDiscussion(t)
		h := &cleanupSpyDiscussionHost{discussionHost: baseHost}
		r.b.host = h

		started := r.call("discuss.start", obj{
			"title":      "Agy Resume Tab Persistence",
			"topic":      "Review API design.",
			"max_rounds": 3,
			"participants": []obj{
				{"key": "partner", "agent": "agy"},
			},
		})
		discID := started["discussion"].(string)
		teamID := started["team"].(string)
		r.tick()
		l1 := h.launches[0]
		w1 := r.worker(l1)
		w1.call("event", obj{"kind": "start", "session": "agy_sess_keep", "turn": "t1", "text": l1.Prompt})
		ev1 := w1.take()
		confirmAllRequired(w1, ev1)
		w1.call("complete", obj{"delivery": ev1["id"], "summary": "R1 feedback", "stance": "propose"})
		w1.call("event", obj{"kind": "stop", "session": "agy_sess_keep", "turn": "t1"})

		// Idle in awaiting_reply: pane, dashboard, and team tab all stay open!
		if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
			tx.member(l1.Member).ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
			tx.dirty = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		r.tick()
		if len(h.closed) != 0 || len(h.cleanups) != 0 || len(h.destroys) != 0 {
			t.Fatalf("agy must stay open while idle in awaiting_reply; closed=%v cleanups=%v destroys=%v",
				h.closed, h.cleanups, h.destroys)
		}

		// Queue R2 -> recycles ONLY the agy pane and resumes inside the SAME team session.
		r.call("discuss.continue", obj{"discussion": discID, "guidance": "Address pagination."})
		r.tick()
		if err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
			tx.member(l1.Member).ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
			tx.dirty = true
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		r.tick()
		r.tick()
		if len(h.launches) != 2 || h.launches[1].ResumeSession != "agy_sess_keep" {
			t.Fatalf("expected resumed R2 launch on same session, launches=%+v", h.launches)
		}
		wantSession := "session:" + teamID
		if h.launches[1].RexSession != wantSession {
			t.Fatalf("expected R2 launch in same Rex team tab %q, got %q", wantSession, h.launches[1].RexSession)
		}
		if len(h.cleanups) != 0 || len(h.destroys) != 0 {
			t.Fatalf("team tab and dashboard must NOT close during agy resume recycle; cleanups=%v destroys=%v",
				h.cleanups, h.destroys)
		}
	})
}
