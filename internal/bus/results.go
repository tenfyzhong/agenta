package bus

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/markdown"
)

type report struct {
	Usage            *usageReport      `json:"usage,omitempty"`
	ReviewedCommit   string            `json:"reviewed_commit,omitempty"`
	Findings         map[string]string `json:"findings,omitempty"`
	ResolvedFindings map[string]string `json:"resolved_findings,omitempty"`
	Evidence         map[string]string
	Verdict          string
	Stance           string
	Delivery         string
	Summary          string
	ResultRef        string `json:"result_ref"`
	Verification     string
}

func (tx *transaction) stageReport(j *task, text string, p report) (string, error) {
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return "", errors.New("summary must be valid UTF-8 without NUL bytes")
	}
	body := text
	ref := p.ResultRef
	if ref != "" {
		draft, ok := tx.Drafts[ref]
		if !ok || draft.Author != tx.me.ID || draft.Task != j.ID || draft.Execution != j.Execution || draft.Delivery != j.Message || draft.InputRevision != j.InputRevision {
			return "", errors.New("result draft does not match this execution, assignment or dependency version")
		}
		root, err := os.OpenRoot(tx.home)
		if err != nil {
			return "", err
		}
		defer func() { _ = root.Close() }()
		dir := tx.draftDir(ref)
		body, err = markdown.Read(root, filepath.Join(dir, "result.md"), "")
		if err != nil {
			return "", err
		}
		tx.usedDraft = dir
		delete(tx.Drafts, ref)
	} else {
		ref = id("r")
	}
	if len(body) > markdown.MaxBytes || strings.ContainsRune(body, 0) {
		return "", errors.New("invalid or oversized result")
	}
	dir := filepath.Join("results", tx.ID, j.ID, j.Execution)
	if j.Feedback != "" || tx.Documents[j.Result.Ref].Execution == j.Execution {
		dir = filepath.Join(dir, ref)
	} else {
		tx.resultFile = filepath.Join(dir, "result.md")
	}
	tx.stage(document{Ref: ref, Kind: "result", Evidence: p.Evidence, Execution: j.Execution, Task: j.ID, Title: j.Title, Path: filepath.Join(dir, "result.md"), Verification: p.Verification}, body)
	return ref, nil
}

func (tx *transaction) collect(method string, raw json.RawMessage) (object, error) {
	var p struct {
		Batch, View, Ref string
		After, Offset    int64
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Batch == "" || p.After < 0 || p.Offset < 0 {
		return nil, errors.New("provide a batch and valid cursor")
	}
	if method == "ack" {
		for _, j := range tx.Tasks {
			if j.Batch == p.Batch && j.Owner == tx.me.ID && j.Result.Ref == p.Ref && p.Ref != "" {
				// Integration may have queued a final notice for a ref the
				// owner already acknowledged during review.
				if err := tx.setResultNotice(j, "task.result", "acknowledged"); err != nil {
					return nil, err
				}
				if j.AckedRef != p.Ref {
					j.AckedRef = p.Ref
					tx.dirty = true
				}
				return object{"ref": p.Ref, "acknowledged": true}, nil
			}
		}
		return nil, errors.New("ack requires a current result in your batch")
	}
	if p.View != "" && p.View != "summary" && p.View != "full" && p.View != "changes" {
		return nil, errors.New("choose summary, changes or full")
	}
	if p.View == "full" && p.Ref == "" {
		return nil, errors.New("full needs result ref")
	}
	total, completed := 0, 0
	var mapped bool
	tasks := []object{}
	for _, j := range tx.Tasks {
		if j.Batch != p.Batch || j.Owner != tx.me.ID {
			continue
		}
		total++
		mapped = mapped || j.ReviewerQueue != ""
		if j.State == "done" && !j.Hold {
			completed++
		}
		if p.View == "full" {
			if j.Result.Ref != p.Ref {
				continue
			}
			out := object{"task": j.ID, "ref": p.Ref, "result": j.Result}
			tx.coverageInfo(j, out, true)
			cursor, err := tx.readPage(p.Ref, "full", p.After, out)
			if cursor != 0 {
				out["next"] = "Continue agenta call collect with view full and after set to cursor."
			} else if j.AckedRef != p.Ref {
				out["next"] = "After processing this report, run agenta call ack with batch and ref."
			}
			return out, err
		}
		if p.View == "changes" && j.Changed <= p.After {
			continue
		}
		item := object{"task": j.ID, "title": j.Title, "key": j.Key, "state": j.State, "hold": j.Hold, "reason": j.Reason, "execution": j.Execution, "plan_ref": j.PlanRef, "changed": j.Changed}
		j.addIntegrationInfo(item)
		tx.coverageInfo(j, item, false)
		if len(j.ReadEvidence) > 0 {
			item["reads"] = j.ReadEvidence
		}
		if ref := j.Result.Ref; ref != "" {
			acknowledged := j.AckedRef == ref
			item["acknowledged"] = acknowledged
			if acknowledged {
				item["result"] = object{"ref": ref}
			} else {
				result := j.Result
				result.ResultPath = tx.describe(ref).Path
				item["result"] = result
			}
		}
		tasks = append(tasks, item)
	}
	if total == 0 || p.View == "full" {
		return nil, errors.New("unknown batch or result for this parent")
	}
	start := min(int64(len(tasks)), p.Offset)
	end := min(start+20, int64(len(tasks)))
	out := object{"batch": p.Batch, "total": total, "completed": completed, "tasks": tasks[start:end], "revision": tx.DashboardVersion}
	var acknowledged, unacknowledged bool
	for _, item := range tasks[start:end] {
		if ack, present := item["acknowledged"].(bool); present {
			if ack {
				acknowledged = true
			} else {
				unacknowledged = true
			}
		}
	}
	next := "Check task states. Run agenta call receive for new events."
	if unacknowledged {
		next = "Verify unacknowledged results. Run agenta call ack with batch and each processed ref."
	} else if acknowledged && completed == total {
		next = "Results on this page are acknowledged."
	}
	if mapped && total == completed {
		next += " Read each plan_ref and check coverage for pending or unassigned IDs before declaring the plan complete."
	}
	if end < int64(len(tasks)) {
		out["offset"] = end
		next += " Continue collect with the returned offset."
	}
	out["next"] = next
	return out, nil
}
