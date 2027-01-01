package bus

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tenfyzhong/agenta/internal/workspace"
)

type checkpointTestHost struct{ *fakeHost }

func (checkpointTestHost) CaptureTransfer(_ context.Context, _, _, base, _ string) (*workspace.Transfer, error) {
	return &workspace.Transfer{Base: base, Commit: base}, nil
}

func TestTaskHandoffRequiresCurrentCheckpointAndFencesPreviousDelivery(t *testing.T) {
	root, host, _ := setup(t)
	job := root.call("delegate", obj{"agent": "pi", "title": "Inspect API", "task": "Check the response contract"})
	root.tick()
	original := root.worker(host.launches[0])
	assign := original.take()
	first := original.call("task.checkpoint", obj{
		"task": job["task"], "execution": assign["execution"], "summary": "Started locating the response schema",
	})
	checkpoint := original.call("task.checkpoint", obj{
		"task": job["task"], "execution": assign["execution"], "summary": "Located the response schema",
		"outstanding": []string{"Confirm empty-page semantics"},
	})
	transfer := obj{"task": job["task"], "checkpoint_ref": checkpoint["ref"], "agent": "omp"}
	root.bad("task.handoff", obj{"task": job["task"], "checkpoint_ref": first["ref"], "agent": "omp"})
	original.bad("task.handoff", transfer)
	root.bad("task.handoff", obj{"task": job["task"], "checkpoint_ref": checkpoint["ref"], "agent": "omp", "mode": "write"})
	root.call("task.handoff", transfer)
	root.bad("task.handoff", transfer)
	original.bad("complete", obj{"delivery": assign["id"], "summary": "stale"})
	root.tick()
	if len(host.launches) != 2 || host.launches[1].Provider != "omp" {
		t.Fatalf("replacement did not launch: %+v", host.launches)
	}
	replacement := root.worker(host.launches[1])
	next := replacement.take()
	if next["task"] != job["task"] || next["execution"] == assign["execution"] {
		t.Fatalf("replacement assignment did not fence the old run: %+v", next)
	}
	replacement.bad("complete", obj{"delivery": next["id"], "summary": "not read"})
	doc := replacement.call("read", obj{"ref": checkpoint["ref"], "view": "full"})
	if !strings.Contains(doc["text"].(string), "Confirm empty-page semantics") {
		t.Fatal(doc)
	}
	replacement.call("complete", obj{"delivery": next["id"], "summary": "Semantics verified"})
	root.call("read", obj{"ref": first["ref"], "view": "full"})
}

func TestDiscussionPlanImportPinsConcludedDecision(t *testing.T) {
	root, _, _ := setup(t)
	discussion := root.call("discuss.start", obj{
		"title": "Select Pagination", "topic": "Pick a stable pagination scheme",
		"participants": []obj{{"key": "reviewer", "agent": "pi"}},
	})
	root.bad("plan.prepare", obj{"from_discussion": discussion["discussion"]})
	root.bad("discuss.conclude", obj{
		"discussion": discussion["discussion"], "proposal_ref": discussion["topic_ref"],
	})
	closed := root.call("discuss.conclude", obj{
		"discussion": discussion["discussion"], "decision": "Use cursor pagination",
		"unresolved": []string{"Choose the default page size"},
	})
	prepared := root.call("plan.prepare", obj{"from_discussion": discussion["discussion"]})
	source, err := os.ReadFile(prepared["discussion_source"].(string))
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"Use cursor pagination", "Choose the default page size", closed["summary_ref"].(string)} {
		if !strings.Contains(string(source), marker) {
			t.Fatalf("missing %q in %s", marker, source)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := prepared["directory"].(string)
	write(prepared["plan_file"].(string), "# Pagination\nUse the cited decision.\n")
	write(filepath.Join(dir, "sources", "request.md"), "Implement pagination.\n")
	write(filepath.Join(dir, "tasks", "api.md"), "---\nkey: api\nchecks:\n  - id: contract\n    source: request\n    requirement: Pagination\n    acceptance: Stable cursors\n---\nImplement the API.\n")
	write(prepared["discussion_source"].(string), "Unreviewed replacement.\n")
	root.bad("plan.create", obj{"draft_id": prepared["draft_id"]})
	write(prepared["discussion_source"].(string), string(source))
	created := root.call("plan.create", obj{"draft_id": prepared["draft_id"]})
	if created["state"] != "draft" || created["discussion_summary_ref"] != closed["summary_ref"] {
		t.Fatalf("expected a draft pinned to the closed discussion, got %v", created)
	}
	root.bad("delegate", obj{"agent": "pi", "mode": "write", "task_key": "api", "plan_ref": created["plan_ref"]})
}

func TestHandoffRetainsEveryReviewerReportAndRequiresFreshReview(t *testing.T) {
	root, host, _ := setup(t)
	root.b.host = checkpointTestHost{host}
	job := root.call("delegate", obj{
		"agent": "pi", "mode": "write", "task_key": "api", "plan_ref": root.mappedPlan(),
		"reviewers": []obj{{"agent": "omp"}, {"agent": "agy"}},
	})
	root.tick()
	original := root.worker(host.launches[0])
	assignment := original.take()
	evidence := obj{"R1": "Checked duplicate timestamps"}
	original.readAssignment(assignment)
	original.call("plan.check", obj{"delivery": assignment["id"], "assessment": "Reviewed source"})
	original.call("complete", obj{"delivery": assignment["id"], "summary": "First implementation", "evidence": evidence})
	root.tick()
	feedback := make([]any, 0, 2)
	takeReview := func(launch Launch) {
		t.Helper()
		reviewer := root.worker(launch)
		delivery := reviewer.take()
		reviewer.readAssignment(delivery)
		report := reviewer.call("complete", obj{
			"delivery": delivery["id"], "summary": "Further verification required", "verdict": "gaps", "evidence": evidence,
			"reviewed_commit": delivery["review_commit"],
		})
		feedback = append(feedback, report["ref"])
	}
	takeReview(host.launches[1])
	checkpoint := obj{"task": job["task"], "execution": assignment["execution"], "summary": "Preserved files and the prior candidate"}
	first := root.call("task.checkpoint", checkpoint)
	takeReview(host.launches[2])
	transfer := obj{"task": job["task"], "checkpoint_ref": first["ref"], "agent": "claude"}
	root.bad("task.handoff", transfer)
	second := root.call("task.checkpoint", checkpoint)
	transfer["checkpoint_ref"] = second["ref"]
	root.call("task.handoff", transfer)
	root.tick()
	replacement := root.worker(host.launches[3])
	next := replacement.take()
	for _, ref := range feedback {
		if !strings.Contains(asJSON(next["required"]), ref.(string)) {
			t.Fatalf("replacement lost reviewer report %s", ref)
		}
	}
	replacement.readAssignment(next)
	replacement.call("plan.check", obj{"delivery": next["id"], "assessment": "Read both gaps reports"})
	replacement.call("complete", obj{"delivery": next["id"], "summary": "Corrected both gaps", "evidence": evidence})
	root.bad("accept", obj{"task": job["task"]})
}

type handoffInputTestHost struct {
	*fakeHost
	onPrepare func(Launch)
}

func (h *handoffInputTestHost) Prepare(ctx context.Context, l Launch, deps []string) (string, string, error) {
	if h.onPrepare != nil {
		h.onPrepare(l)
	}
	return h.fakeHost.Prepare(ctx, l, deps)
}

func TestHandoffPinsInputsUntilExplicitRefresh(t *testing.T) {
	for _, state := range []string{"waiting", "paused", "preparing", "waiting_after_restart"} {
		t.Run(state, func(t *testing.T) {
			root, host, path := setup(t)
			h := &handoffInputTestHost{fakeHost: host}
			root.b.host = h
			producerJob := root.call("delegate", obj{"agent": "pi", "task": "Publish the contract"})
			root.tick()
			producer := root.worker(host.launches[0])
			a := producer.take()
			publish := func(text string) obj {
				return producer.call("artifact.publish", obj{"key": "contract", "text": text,
					"delivery": a["id"], "input_revision": a["input_revision"]})
			}
			original := publish("API v1")
			job := root.call("delegate", obj{"agent": "pi", "tasks": []obj{
				{"key": "consumer", "task": "Use the contract",
					"artifact_inputs": []obj{{"task": producerJob["task"], "key": "contract"}}},
			}})
			root.tick()
			reader := root.worker(host.launches[1])
			assignment := reader.take()
			checkpoint := reader.call("task.checkpoint", obj{"task": job["task"], "execution": assignment["execution"], "summary": "Reviewed API v1"})
			root.call("task.handoff", obj{"task": job["task"], "checkpoint_ref": checkpoint["ref"], "agent": "omp"})
			if state == "waiting_after_restart" {
				if err := root.b.Close(); err != nil {
					t.Fatal(err)
				}
				b, err := Open(path, h)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = b.Close() })
				root.b, producer.b = b, b
			}
			if state == "paused" {
				root.call("pause", obj{"task": job["task"]})
			}
			var revised obj
			if state == "preparing" {
				h.onPrepare = func(l Launch) {
					if l.Task == job["task"] {
						h.onPrepare = nil
						revised = publish("API v2")
					}
				}
			} else {
				revised = publish("API v2")
			}
			root.tick()
			info := root.call("read", obj{"ref": job["task"]})
			contexts, _ := info["context"].([]any)
			if len(host.launches) != 2 || info["hold"] != true || len(contexts) != 1 || contexts[0].(map[string]any)["ref"] != original["ref"] {
				t.Fatalf("handoff launched stale work or lost its pinned input: %v", info)
			}
			root.call("refresh", obj{"task": job["task"]})
			if state == "paused" {
				root.call("resume", obj{"task": job["task"]})
			}
			root.tick()
			replacement := root.worker(host.launches[2])
			next := replacement.take()
			if got := next["context"].([]any)[0].(map[string]any)["ref"]; got != revised["ref"] {
				t.Fatalf("refreshed input = %v, want %v", got, revised["ref"])
			}
			replacement.readAssignment(next)
			replacement.call("complete", obj{"delivery": next["id"], "summary": "Reviewed API v2"})
		})
	}
}

type gitHandoffTestHost struct{ *gitDAGHost }

func (h gitHandoffTestHost) Prepare(ctx context.Context, l Launch, deps []string) (string, string, error) {
	if l.Transfer == nil {
		return h.gitDAGHost.Prepare(ctx, l, deps)
	}
	dir, err := workspace.PrepareTransfer(ctx, l.Root, l.Team, l.Member, l.Title, *l.Transfer)
	if err != nil {
		return "", "", err
	}
	head, err := workspace.Check(ctx, dir, l.Mode, deps)
	return dir, head, err
}

func (gitHandoffTestHost) CaptureTransfer(ctx context.Context, root, dir, base, ref string) (*workspace.Transfer, error) {
	return workspace.CaptureTransfer(ctx, root, dir, base, ref)
}

func TestHandoffRefreshUsesCheckpointBaseOnlyUntilIntegration(t *testing.T) {
	for _, state := range []string{"review", "review_git_change", "done"} {
		t.Run(state, func(t *testing.T) {
			f := newGitDAGRepo(t)
			r := f.owner
			r.b.host = gitHandoffTestHost{f.host}
			dependency := r.call("delegate", obj{"agent": "pi", "mode": "write", "task": "Write the prerequisite", "plan_ref": r.approved("# Write prerequisite")})
			r.tick()
			dep := r.worker(f.host.launches[0])
			event := dep.take()
			dep.readAssignment(event)
			gitDAGCommit(t, f.host.launches[0].Dir, "dependency.txt", "v1")
			dep.call("complete", obj{"delivery": event["id"], "summary": "Prerequisite v1"})
			r.tick()
			originalBase := gitDAGCommand(t, f.root, "rev-parse", "HEAD")

			job := r.call("delegate", obj{
				"agent": "pi", "mode": "write", "plan_ref": r.mappedPlan(),
				"reviewer": obj{"agent": "omp"}, "review_loop": obj{"mode": "until_pass"},
				"tasks": []obj{{"key": "api", "depends_on": []any{dependency["task"]}}},
			})
			r.tick()
			orig := r.worker(f.host.launches[1])
			first := orig.take()
			gitDAGFile(t, f.host.launches[1].Dir, "consumer.txt", "checkpoint")
			saved := orig.call("task.checkpoint", obj{"task": job["task"], "execution": first["execution"], "summary": "Saved existing implementation"})
			r.call("task.handoff", obj{"task": job["task"], "checkpoint_ref": saved["ref"], "agent": "pi"})
			r.tick()
			writerLaunch := f.host.launches[2]
			w := r.worker(writerLaunch)
			assigned := w.take()
			gitDAGCommand(t, writerLaunch.Dir, "commit", "--amend", "--reset-author", "-s", "--no-edit")
			candidate := gitDAGCommand(t, writerLaunch.Dir, "rev-parse", "HEAD")
			completeWrite := func(m obj) {
				w.readAssignment(m)
				w.call("plan.check", obj{"delivery": m["id"], "assessment": "Checked the updated inputs"})
				w.call("complete", obj{"delivery": m["id"], "summary": "Implemented", "evidence": obj{"R1": "Tested API"}})
				r.tick()
			}
			completeWrite(assigned)
			reviewerLaunch := f.host.launches[3]
			reviewer := r.worker(reviewerLaunch)
			review := reviewer.take()
			approve := func(m obj) {
				reviewer.readAssignment(m)
				reviewer.call("complete", obj{"delivery": m["id"], "summary": "Passed", "evidence": obj{"R1": "Verified API"},
					"verdict": "pass", "reviewed_commit": m["review_commit"]})
				r.tick()
			}
			if state == "done" {
				approve(review)
				if info := r.call("read", obj{"ref": job["task"]}); info["state"] != "done" {
					t.Fatalf("first candidate never integrated: %v", info)
				}
			}
			update := obj{"task": dependency["task"], "text": "Prerequisite v2"}
			wantBase := originalBase
			if state == "done" || state == "review_git_change" {
				wantBase = gitDAGCommit(t, f.root, "dependency.txt", "v2")
				update["commit"] = wantBase
			}
			r.call("publish", update)
			if state == "review_git_change" {
				if _, err := r.run("refresh", obj{"task": job["task"]}); err == nil || !strings.Contains(err.Error(), "handoff Git dependencies changed") {
					t.Fatalf("expected actionable base change error, got %v", err)
				}
				info := r.call("read", obj{"ref": job["task"]})
				if info["state"] != "review" || info["hold"] != true ||
					info["handoff_active"] != true || info["base"] != originalBase {
					t.Fatalf("failed refresh changed the pinned review candidate: %v", info)
				}
				r.bad("accept", obj{"task": job["task"]})
				return
			}
			r.call("refresh", obj{"task": job["task"]})
			r.tick()
			info := r.call("read", obj{"ref": job["task"]})
			if info["state"] != "assigned" || info["base"] != wantBase ||
				info["handoff_ref"] != saved["ref"] || info["handoff_active"] != (state == "review") {
				t.Fatalf("refreshed assignment did not use the expected base or preserve history: %v", info)
			}
			refreshed := w.take()
			if state == "done" {
				if gitDAGCommand(t, writerLaunch.Dir, "rev-parse", "HEAD") != wantBase ||
					strings.Contains(asJSON(refreshed["required"]), saved["ref"].(string)) {
					t.Fatal("completed handoff still drives the refreshed assignment")
				}
				gitDAGCommit(t, writerLaunch.Dir, "consumer.txt", "refreshed after integration")
			} else {
				reviewer.bad("complete", obj{"delivery": review["id"], "summary": "Late pass", "verdict": "pass", "reviewed_commit": candidate})
				gitDAGFile(t, writerLaunch.Dir, "consumer.txt", "refreshed before integration")
				gitDAGCommand(t, writerLaunch.Dir, "add", "--", "consumer.txt")
				gitDAGCommand(t, writerLaunch.Dir, "commit", "--amend", "-s", "--no-edit")
			}
			completeWrite(refreshed)
			reviews := events(reviewer.call("receive", obj{"type": "task.assign"}))
			if len(reviews) != 1 {
				t.Fatalf("expected one fresh review, got %v", reviews)
			}
			freshReview := reviews[0].(map[string]any)
			if freshReview["review_base"] != wantBase || freshReview["review_commit"] == candidate {
				t.Fatalf("expected a fresh review on %s, got %v", wantBase, freshReview)
			}
			approve(freshReview)
		})
	}
}
