package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tenfyzhong/agenta/internal/workspace"
)

// A non-nil gate means the batch requires verification. Its policy is frozen
// with the commits so reconfiguration cannot unlock an in-flight batch.
type verificationGate struct {
	workspace.Verification
	Verdict  string `json:"verdict,omitempty"`
	Evidence string `json:"evidence,omitempty"`
}

type verificationHost interface {
	IntegrateVerified(ctx context.Context, dir, branch, base string, commits []string, approved string) (workspace.Integration, error)
}

func init() {
	helpTopics["integration.policy"] = helpTopic{summary: "Root only. Configure combined verification for future integration batches.", fields: map[string]string{
		"require_verification": "When true, stop before fast-forward and return the detached verification_gate checkout for tests. Default false.",
	}}
	helpTopics["integration.verify"] = helpTopic{summary: "Report the root's combined test results for a frozen integration batch.", fields: map[string]string{
		"batch":    "Use integration_batch from task.integration_blocked.",
		"head":     "Exact verification_gate.head tested in verification_gate.dir.",
		"verdict":  "pass to publish this exact head, fail to keep it blocked.",
		"evidence": "Test commands and results, including any failures. Required, up to 4096 bytes.",
	}}
}

func (tx *transaction) verificationCall(method string, raw json.RawMessage) (object, error) {
	if tx.me.Parent != "" {
		return nil, errors.New("only the team root can manage integration verification")
	}
	if method == "integration.policy" {
		var p struct {
			Require *bool `json:"require_verification"`
		}
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		if p.Require != nil {
			if _, ok := tx.host.(verificationHost); *p.Require && !ok {
				return nil, errors.New("host cannot stage combined verification")
			}
			tx.VerifyIntegration = *p.Require
			tx.dirty = true
		}
		return object{"require_verification": tx.VerifyIntegration}, nil
	}
	var p struct{ Batch, Head, Verdict, Evidence string }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.Batch == "" || p.Head == "" || (p.Verdict != "pass" && p.Verdict != "fail") || strings.TrimSpace(p.Evidence) == "" || len(p.Evidence) > 4096 || strings.ContainsRune(p.Evidence, 0) {
		return nil, errors.New("provide batch, head, pass or fail verdict and 1 to 4096 bytes of test evidence")
	}
	var count int
	for _, j := range tx.Tasks {
		if j.IntegrationBatch != p.Batch {
			continue
		}
		g := j.Gate
		if j.State != "integration_blocked" || j.Hold || j.Conflict != nil || g == nil || g.Head != p.Head || g.Dir == "" {
			return nil, errors.New("stale or unavailable verification candidate")
		}
		g.Verdict, g.Evidence = p.Verdict, p.Evidence
		if p.Verdict == "fail" {
			j.Reason = "Combined verification failed: " + short(p.Evidence, 480)
		}
		count++
	}
	if count == 0 {
		return nil, errors.New("unknown integration batch")
	}
	if p.Verdict == "pass" {
		if err := tx.resumeBatch(p.Batch, false); err != nil {
			return nil, err
		}
	}
	tx.dirty = true
	if err := tx.dashboardEvent(time.Now().Unix(), "", tx.me.ID, "integration."+p.Verdict, fmt.Sprintf("%s %s %s", p.Batch, p.Head, short(p.Evidence, 320))); err != nil {
		return nil, err
	}
	return object{"batch": p.Batch, "head": p.Head, "verdict": p.Verdict, "tasks": count}, nil
}

func (g integration) integrate(ctx context.Context, h Host) (workspace.Integration, error) {
	if g.gate == nil {
		return h.Integrate(ctx, g.root, g.branch, g.base, g.commits)
	}
	host, ok := h.(verificationHost)
	if !ok {
		return workspace.Integration{}, errors.New("host cannot stage combined verification")
	}
	var approved string
	if g.gate.Verdict == "pass" {
		approved = g.gate.Head
	}
	result, err := host.IntegrateVerified(ctx, g.root, g.branch, g.base, g.commits, approved)
	if err == nil && (approved == "" || result.Head != approved) {
		return workspace.Integration{}, errors.New("integration did not match the verified candidate")
	}
	return result, err
}
