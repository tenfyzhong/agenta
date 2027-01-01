package bus

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const scopedAPI = `---
key: api
uses: [contract]
checks:
  - {id: R1, source: request, requirement: Stable cursor, acceptance: Test ties}
  - {id: A1, source: pagination, requirement: Preserve order, acceptance: Test duplicates}
---
Implement the cursor.
`

func (r client) sourceDraft(changes map[string]string) any {
	r.t.Helper()
	draft := r.call("plan.prepare", nil)
	files := map[string]string{
		"plan.md":                       "Shared constraints and decisions",
		"tasks/api.md":                  scopedAPI,
		"tasks/ui.md":                   "---\nkey: ui\nchecks:\n  - {id: U1, source: labels, requirement: Show labels, acceptance: Test text}\n---\nImplement labels",
		"sources/request.md":            "Original user requirements",
		"sources/scoped/pagination.md":  "Audit A1, see audit section 1",
		"sources/scoped/labels.md":      "Audit U1, see audit section 2",
		"sources/reference/contract.md": "API reference",
		"sources/reference/audit.md":    strings.Repeat("Complete audit report\n", 2000),
	}
	for name, body := range changes {
		files[name] = body
	}
	for name, body := range files {
		if body == "" {
			continue
		}
		path := filepath.Join(draft["directory"].(string), name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			r.t.Fatal(err)
		}
	}
	return draft["draft_id"]
}

func requiredSources(m obj) obj {
	sources := obj{}
	for _, item := range m["required"].([]any) {
		d := item.(obj)
		if d["kind"] == "source" {
			sources[d["key"].(string)] = d["ref"]
		}
	}
	return sources
}

func TestCoverageSourceScopes(t *testing.T) {
	r, h, _ := setup(t)
	ref := r.call("plan.create", obj{"draft_id": r.sourceDraft(nil)})["plan_ref"]
	r.call("plan.approve", obj{"plan_ref": ref})
	files := r.call("read", obj{"ref": ref})["files"].(obj)
	r.call("delegate", obj{"agent": "pi", "plan_ref": ref, "task_key": "api", "mode": "write"})
	r.tick()
	names := obj{}
	for _, doc := range dashboardSnapshot(t, r.b, h.launches[0].Team).Documents {
		names[doc.Name] = doc.Ref
	}
	if asJSON(names) != asJSON(files) {
		t.Fatalf("dashboard names %v, want %v", names, files)
	}
	w := r.worker(h.launches[0])
	a := w.take()
	audit := files["sources/reference/audit.md"]
	want := obj{"audit": audit, "labels": files["sources/scoped/labels.md"]}
	if asJSON(a["references"]) != asJSON(want) || strings.Contains(asJSON(a), "Complete audit report") || !strings.Contains(h.launches[0].Prompt, "references") {
		t.Fatalf("expected compact index and lookup instructions: %v", a)
	}
	if got := w.call("read", obj{"ref": a["task"]})["references"]; asJSON(got) != asJSON(want) {
		t.Fatalf("recovered index %v, want %v", got, want)
	}
	task := dashboardSnapshot(t, r.b, h.launches[0].Team).Tasks[0]
	for _, item := range a["required"].([]any) {
		if !slices.Contains(task.DocumentRefs, item.(obj)["ref"].(string)) {
			t.Fatalf("missing required ref %v in dashboard task %v", item, task)
		}
	}
	if len(task.DocumentRefs) != len(a["required"].([]any)) {
		t.Fatalf("unrelated docs: %v", task.DocumentRefs)
	}
	apiSources := obj{"request": files["sources/request.md"], "pagination": files["sources/scoped/pagination.md"], "contract": files["sources/reference/contract.md"]}
	docs := a["required"].([]any)
	if len(docs) != 5 || asJSON(requiredSources(a)) != asJSON(apiSources) {
		t.Fatal(docs)
	}
	for _, item := range docs {
		d := item.(obj)
		if d["key"] != "pagination" {
			readFullPlan(w, d["ref"])
		}
	}
	if got := readFullPlan(w, want["labels"]); got != "Audit U1, see audit section 2" {
		t.Fatal(got)
	}
	check := obj{"delivery": a["id"], "assessment": "Checked ordering against the original and contract"}
	w.bad("plan.check", check)
	readFullPlan(w, files["sources/scoped/pagination.md"])
	w.call("plan.check", check)
	evidence := obj{"R1": "Ties passed", "A1": "Duplicates passed"}
	w.call("complete", obj{"summary": "Implemented cursor", "evidence": evidence})
	r.tick()
	rev := r.worker(h.launches[1])
	m := rev.take()
	if m["references"] != nil || len(m["required"].([]any)) != 8 {
		t.Fatal(m)
	}
	for _, item := range m["required"].([]any) {
		d := item.(obj)
		if d["ref"] != audit {
			readFullPlan(rev, d["ref"])
		}
	}
	report := obj{"summary": "Verified cursor", "verdict": "pass", "evidence": evidence}
	rev.call("read", obj{"ref": audit, "view": "full"})
	rev.bad("complete", report)
	readFullPlan(rev, audit)
	rev.call("complete", report)

	r.call("delegate", obj{"agent": "pi", "plan_ref": ref, "task_key": "ui"})
	r.tick()
	ui := r.worker(h.launches[2]).take()
	uiSources := obj{"request": files["sources/request.md"], "labels": files["sources/scoped/labels.md"]}
	if len(ui["required"].([]any)) != 4 || asJSON(requiredSources(ui)) != asJSON(uiSources) {
		t.Fatal(ui)
	}
}

func TestCoverageSourceValidation(t *testing.T) {
	r, _, _ := setup(t)
	for _, change := range []map[string]string{
		{"sources/request.md": "", "sources/reference/request.md": "misplaced global request"},
		{"sources/reference/request.md": "duplicate key"},
		{"sources/scoped/extra.md": "unmapped excerpt"},
		{"sources/scoped/nested/bad.md": "unexpected depth"},
		{"tasks/api.md": strings.Replace(scopedAPI, "[contract]", "[missing]", 1)},
		{"tasks/api.md": strings.Replace(scopedAPI, "[contract]", "[contract, contract]", 1)},
	} {
		r.bad("plan.create", obj{"draft_id": r.sourceDraft(change)})
	}
}
