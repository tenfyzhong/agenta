package bus

import (
	"context"
	"errors"
	"testing"
	"time"
)

type failingStartHost struct {
	*discussionHost
	failNext bool
}

func (h *failingStartHost) Start(ctx context.Context, l Launch) (string, string, error) {
	if h.failNext {
		h.failNext = false
		return "", "", errors.New("resume session missing")
	}
	return h.discussionHost.Start(ctx, l)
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
			const sessID = "conv_resume_01"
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
			const sessID = "sess_1v1_01"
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
			waitRes, err := r.b.WaitEvents(context.Background(), WaitRequest{Team: teamID, After: cursor, Until: "any"})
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

			// For manualInbox providers (agy/claude), let idle timer retire the pane and save ResumeSession.
			// For persistent providers (codex/opencode/pi), the pane must stay live!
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
				if len(h.closed) != 1 {
					t.Fatalf("%s should retire idle pane while saving ResumeSession, closed=%v", provider, h.closed)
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
