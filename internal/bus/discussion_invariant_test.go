package bus

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

// TestDiscussionInvariantsMatrix systematically verifies core discussion state
// machine invariants across modes, participant counts, plan bindings, mixed
// provider lifecycles, and stance sequences.
func TestDiscussionInvariantsMatrix(t *testing.T) {
	modes := []string{"parallel", "sequential", "debate"}
	planBindings := []bool{false, true}
	providerSets := [][]string{
		{"pi", "pi"},
		{"codex", "claude"},
		{"pi", "agy", "codex"},
	}
	stancePatterns := [][][]string{
		// Converges on round 2 (or round 1 if plan-bound with all agree).
		{{"propose", "concerns", "propose"}, {"agree", "agree", "agree"}},
		// Round 1 all agree: converges in R1 ONLY when plan_ref != "".
		{{"agree", "agree", "agree"}, {"agree", "agree", "agree"}},
		// Round 2 speaker-0 revise: converges in R2 for sequential/debate, R3 for parallel.
		{{"propose", "concerns", "propose"}, {"revise", "agree", "agree"}, {"agree", "agree", "agree"}},
		// Round 2 speaker-1 revise: never converges in R2 (speaker 0 hasn't read it); converges in R3.
		{{"propose", "concerns", "propose"}, {"agree", "revise", "agree"}, {"agree", "agree", "agree"}},
		// Never converges -> hits max_rounds.
		{{"propose", "object", "concerns"}, {"agree", "concerns", "agree"}, {"agree", "object", "agree"}},
	}

	for _, mode := range modes {
		for _, withPlan := range planBindings {
			for pIdx, providers := range providerSets {
				for sIdx, pattern := range stancePatterns {
					name := fmt.Sprintf("%s/plan=%v/p%d/s%d", mode, withPlan, pIdx, sIdx)
					t.Run(name, func(t *testing.T) {
						r, h, _ := setupDiscussion(t)
						participants := make([]obj, len(providers))
						for i, prov := range providers {
							participants[i] = obj{
								"key":   fmt.Sprintf("p%d", i+1),
								"agent": prov,
								"focus": fmt.Sprintf("Perspective %d", i+1),
							}
						}
						req := obj{
							"title":        "Matrix Debate",
							"topic":        "Evaluate unified architecture options.",
							"mode":         mode,
							"max_rounds":   len(pattern),
							"participants": participants,
						}
						if withPlan {
							req["plan_ref"] = r.draftPlanOnly()
						}
						started := r.call("discuss.start", req)
						teamID := started["team"].(string)
						discID := started["discussion"].(string)

						memberToken := map[string]string{}
						memberSession := map[string]int{}
						memberTurn := map[string]string{}
						launchIdx := 0

						assertInvariants := func(step string) {
							t.Helper()
							err := r.b.update(context.Background(), teamID, func(tx *transaction) error {
								if capUsed := tx.capacityUsed(); capUsed > 6 {
									return fmt.Errorf("%s: capacityUsed=%d > 6", step, capUsed)
								}
								d := tx.discussion(discID)
								if d == nil {
									return fmt.Errorf("%s: missing discussion", step)
								}
								// Verify every published discussion document exists and matches SHA-256.
								refs := []string{d.TopicRef}
								if d.SummaryRef != "" {
									refs = append(refs, d.SummaryRef)
								}
								for _, g := range d.Guidance {
									refs = append(refs, g.Ref)
								}
								for _, rd := range d.Rounds {
									if rd.DocRef != "" {
										refs = append(refs, rd.DocRef)
									}
								}
								if err := tx.verifyFiles(refs); err != nil {
									return fmt.Errorf("%s: verifyFiles: %w", step, err)
								}
								// actorTasksAllDone must be false whenever discussion is running.
								allDone := actorTasksAllDone(tx.team, tx.rootMember().ID)
								if d.State == "running" && allDone {
									return fmt.Errorf("%s: actorTasksAllDone=true while discussion running", step)
								}
								// No round R+1 turns may exist before every round R turn is done.
								for i := 0; i+1 < len(d.Rounds); i++ {
									for _, turn := range d.Rounds[i].Turns {
										if turn.State != "done" {
											return fmt.Errorf("%s: round %d exists while round %d turn %s is %s",
												step, d.Rounds[i+1].Round, d.Rounds[i].Round, turn.Participant, turn.State)
										}
									}
								}
								return nil
							})
							if err != nil {
								t.Fatal(err)
							}
						}

						assertInvariants("after-start")

						maxSteps := len(pattern)*len(providers) + 4
						for step := 0; step < maxSteps; step++ {
							info := r.call("read", obj{"ref": discID})
							if info["state"] != "running" {
								break
							}
							// First tick assigns Round R+1 / wakes codex / arms ExitAfter on manualInbox workers.
							r.tick()
							// Expire any manualInbox ExitAfter so recycling completes synchronously.
							_ = r.b.update(context.Background(), teamID, func(tx *transaction) error {
								for _, m := range tx.Members {
									if m.manualInbox() && m.ExitAfter != 0 {
										m.ExitAfter = time.Now().Add(-5 * time.Second).UnixMilli()
										tx.dirty = true
									}
								}
								return nil
							})
							r.tick()
							r.tick()
							for ; launchIdx < len(h.launches); launchIdx++ {
								l := h.launches[launchIdx]
								memberToken[l.Member] = l.Token
								memberSession[l.Member]++
								turnID := fmt.Sprintf("turn-%d", launchIdx)
								memberTurn[l.Member] = turnID
								w := r.worker(l)
								if l.Provider == "codex" || l.Provider == "claude" || l.Provider == "agy" {
									w.call("event", obj{
										"kind":    "start",
										"session": fmt.Sprintf("%s-s%d", l.Member, memberSession[l.Member]),
										"turn":    turnID,
										"text":    l.Prompt,
									})
								}
							}
							assertInvariants(fmt.Sprintf("step-%d-after-tick", step))

							// Deliver any active assigned turns across participants.
							progressed := false
							for _, part := range started["participants"].([]any) {
								pm := part.(obj)
								memID := pm["agent"].(string)
								tok := memberToken[memID]
								if tok == "" {
									continue
								}
								w := client{t, r.b, Request{Token: tok}}
								prov := pm["provider"].(string)
								if prov == "pi" || prov == "omp" {
									_, _ = w.run("next", nil)
								}
								rec, err := w.run("receive", nil)
								if err != nil {
									// Retired manualInbox worker had its old token revoked until relaunch.
									continue
								}
								evs := events(rec)
								for _, rawEv := range evs {
									ev := rawEv.(obj)
									if ev["type"] != "task.assign" {
										continue
									}
									progressed = true
									meta := ev["discussion"].(obj)
									roundNum := int(meta["round"].(float64))
									pKey := meta["participant"].(string)
									var pIndex int
									_, _ = fmt.Sscanf(pKey, "p%d", &pIndex)
									stance := pattern[roundNum-1][pIndex-1]

									// Verify required doc count invariant.
									reqDocs := ev["required"].([]any)
									if len(reqDocs) == 0 {
										t.Fatalf("step %d: empty required docs for %s R%d", step, pKey, roundNum)
									}
									// Cannot complete before confirming required docs when unread.
									if ev["plan_read_required"] == true {
										requireUnreadPlan(t, w, ev["id"])
									}
									for _, dItem := range reqDocs {
										doc := dItem.(obj)
										// Ensure file actually exists on disk.
										if _, err := os.Stat(doc["path"].(string)); err != nil {
											t.Fatalf("missing required file %s: %v", doc["path"], err)
										}
										w.call("plan.confirm", obj{"ref": doc["ref"], "digest": doc["digest"]})
									}
									w.call("complete", obj{
										"delivery": ev["id"],
										"summary":  fmt.Sprintf("%s R%d %s", pKey, roundNum, stance),
										"stance":   stance,
									})
									if prov == "codex" || prov == "claude" || prov == "agy" {
										turnID := memberTurn[memID]
										if roundNum > 1 && prov == "codex" {
											turnID = fmt.Sprintf("turn-%d-%d", step, pIndex)
										}
										w.call("event", obj{
											"kind":    "stop",
											"session": fmt.Sprintf("%s-s%d", memID, memberSession[memID]),
											"turn":    turnID,
											"text":    "done",
										})
									}
									assertInvariants(fmt.Sprintf("step-%d-after-%s", step, pKey))
								}
							}
							if !progressed {
								t.Fatalf("step %d: no progress while discussion still running", step)
							}
						}

						// Verify exact expected terminal state matches convergence invariant.
						wantState := "max_rounds"
						wantRound := len(pattern)
						for rIdx, row := range pattern {
							roundNum := rIdx + 1
							seqRound := mode == "sequential" || (mode == "debate" && roundNum >= 2)
							allAgree := true
							soleFirstRevise := seqRound && row[0] == "revise"
							for p := 0; p < len(providers); p++ {
								if row[p] != "agree" {
									allAgree = false
									if p > 0 {
										soleFirstRevise = false
									}
								}
							}
							if (allAgree || soleFirstRevise) && (roundNum >= 2 || withPlan) {
								wantState = "converged"
								wantRound = roundNum
								break
							}
						}
						finalInfo := r.call("read", obj{"ref": discID})
						if finalInfo["state"] != wantState || int(finalInfo["round"].(float64)) != wantRound {
							t.Fatalf("got state=%v round=%v, want state=%s round=%d",
								finalInfo["state"], finalInfo["round"], wantState, wantRound)
						}
						assertInvariants("final")
					})
				}
			}
		}
	}
}
