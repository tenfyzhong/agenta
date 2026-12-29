package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlanLifecycleThroughCLI(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	temp, err := os.MkdirTemp("/tmp", "agenta-plan-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	root, err := filepath.EvalSymlinks(temp)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "data")
	paths, err := resolveLocalPaths(filepath.Join(data, "agenta"))
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "agenta")
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build agenta: %v\n%s", err, out)
	}
	run := func(ctx context.Context, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = root
		cmd.Env = []string{
			"PATH=" + filepath.Join(root, "empty-bin"),
			"XDG_DATA_HOME=" + data,
			"XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
			"AGENTA_SESSION=plan-test",
		}
		return cmd.CombinedOutput()
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if out, err := run(ctx, "stop"); err != nil {
			t.Errorf("stop test daemon: %v\n%s", err, out)
		}
		awaitDaemonStop(t, ctx, paths)
	})

	encode := func(params map[string]string) string {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	call := func(method string, params map[string]string, result any) {
		t.Helper()
		out, err := run(ctx, "call", method, encode(params))
		if err != nil {
			t.Fatalf("call %s: %v\n%s", method, err, out)
		}
		if err := json.Unmarshal(out, result); err != nil {
			t.Fatalf("decode %s: %v\n%s", method, err, out)
		}
	}
	rejectWrite := func(ref, code string) {
		t.Helper()
		params := map[string]string{"agent": "pi", "task": "Write the plan fixture", "mode": "write"}
		if ref != "" {
			params["plan_ref"] = ref
		}
		out, err := run(ctx, "call", "delegate", encode(params))
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("delegate should exit with %s: %v\n%s", code, err, out)
		}
		var failure struct {
			Error, Message string
			Instructions   []string
		}
		if err := json.Unmarshal(out, &failure); err != nil || failure.Error != code ||
			failure.Message == "" || len(failure.Instructions) == 0 {
			t.Fatalf("delegate did not return structured instructions for %s: %v\n%s", code, err, out)
		}
	}

	const original = "# Original Plan\nImplement one CLI with a shared output format."
	const revision = "# Revised Plan\nKeep the output format and add one regression test."
	type planVersion struct {
		ID      string `json:"plan_id"`
		Ref     string `json:"plan_ref"`
		Version int
		State   string
	}
	var first, approved, second planVersion
	draft := func(body string) string {
		var d map[string]any
		call("plan.prepare", map[string]string{}, &d)
		if err := os.WriteFile(d["plan_file"].(string), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		return d["draft_id"].(string)
	}
	dir := filepath.Join(root, "input")
	section := strings.Repeat("constraints\n", 10000)
	const auditPath = "sources/reference/audit.md"
	for name, body := range map[string]string{
		"plan.md": original, "sections/api.md": section, auditPath: "Full audit",
		"sources/request.md":       "Keep the output format",
		"sources/scoped/format.md": "Check shared output",
		"tasks/api.md":             "---\nkey: api\nchecks:\n  - {id: R1, source: request, requirement: Keep output, acceptance: Test CLI}\n  - {id: A1, source: format, requirement: Shared output, acceptance: Compare commands}\n---\nImplement",
	} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := run(ctx, "plan", "import", dir)
	if err != nil || json.Unmarshal(out, &first) != nil {
		t.Fatalf("import: %v %s", err, out)
	}
	if out, err := run(ctx, "plan", "show", first.Ref, "sections/api.md"); err != nil || string(out) != section {
		t.Fatalf("show: %v length=%d", err, len(out))
	}
	if out, err := run(ctx, "plan", "show", first.Ref, auditPath); err != nil || string(out) != "Full audit" {
		t.Fatalf("show audit: %v %s", err, out)
	}
	if first.ID == "" || first.Ref == "" || first.Version != 1 || first.State != "draft" {
		t.Fatalf("invalid first plan version: %+v", first)
	}
	rejectWrite("", "plan_required")
	rejectWrite(first.Ref, "plan_review_required")
	call("plan.approve", map[string]string{"plan_ref": first.Ref}, &approved)
	if approved.ID != first.ID || approved.Ref != first.Ref || approved.Version != 1 || approved.State != "approved" {
		t.Fatalf("approval changed or failed to approve the first version: %+v", approved)
	}
	call("plan.revise", map[string]string{"plan_ref": first.Ref, "draft_id": draft(revision)}, &second)
	if second.ID != first.ID || second.Ref == "" || second.Ref == first.Ref || second.Version != 2 || second.State != "draft" {
		t.Fatalf("revision did not create a new draft for the same plan: %+v", second)
	}
	rejectWrite(second.Ref, "plan_review_required")
	if out, err := run(ctx, "stop"); err != nil {
		t.Fatalf("stop before checking persistence: %v\n%s", err, out)
	}
	awaitDaemonStop(t, ctx, paths)
	var listed struct{ Plans []planVersion }
	call("plan.list", map[string]string{}, &listed)
	if len(listed.Plans) != 1 || listed.Plans[0] != second {
		t.Fatalf("plan list after restart: %+v, want %+v", listed.Plans, second)
	}
	var history struct{ Versions []planVersion }
	call("plan.history", map[string]string{"plan_ref": second.Ref}, &history)
	if len(history.Versions) != 2 || history.Versions[0] != approved || history.Versions[1] != second {
		t.Fatalf("plan history after restart: %+v, want %+v and %+v", history.Versions, approved, second)
	}
	for _, version := range []struct{ ref, text string }{{first.Ref, original}, {second.Ref, revision}} {
		var read struct{ Text string }
		call("read", map[string]string{"ref": version.ref, "view": "full"}, &read)
		if read.Text != version.text {
			t.Fatalf("plan %s did not retain its body after restart: %q", version.ref, read.Text)
		}
	}
	var team struct{ Members, Tasks []json.RawMessage }
	call("read", map[string]string{"ref": "team"}, &team)
	if len(team.Members) != 1 || len(team.Tasks) != 0 {
		t.Fatalf("rejected calls changed the team: %+v", team)
	}
}
