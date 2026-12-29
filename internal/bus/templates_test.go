package bus

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const workerConfig = `
[workers.dev]
agent = "codex"
description = "Implement APIs"
model = "dev-model"
effort = "high"
profile = "work"
[workers.deep]
agent = "codex"
model = "deep-model"
effort = "xhigh"
[workers.ui]
agent = "agy"
[roles.backend]
description = "Service development"
workers = ["dev", "deep"]
instructions = "backend.md"
[roles.reviewer]
workers = ["ui"]
mode = "read"
`

func templateFile(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func templates(t *testing.T) string {
	t.Helper()
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	configDir := filepath.Join(xdg, "agenta")
	templateFile(t, configDir, "config.toml", workerConfig)
	templateFile(t, configDir, "backend.md", "Private role checklist")
	return configDir
}

func TestTemplateDiscovery(t *testing.T) {
	templates(t)
	r, h, _ := setup(t)
	roles := r.call("roles.list", nil)
	workers := r.call("workers.list", nil)
	if strings.Contains(asJSON(roles)+asJSON(workers), "Private role checklist") {
		t.Fatal("discovery exposed instruction body")
	}
	rs := roles["roles"].([]any)
	if len(rs) != 2 || rs[0].(obj)["name"] != "backend" || rs[0].(obj)["description"] != "Service development" ||
		asJSON(rs[0].(obj)["workers"]) != `["dev","deep"]` || rs[1].(obj)["mode"] != "read" {
		t.Fatal(roles)
	}
	ws := workers["workers"].([]any)
	if len(ws) != 3 || ws[0].(obj)["name"] != "deep" {
		t.Fatal(workers)
	}
	dev := ws[1].(obj)
	if dev["name"] != "dev" || dev["agent"] != "codex" || dev["description"] != "Implement APIs" || dev["model"] != "dev-model" ||
		dev["effort"] != "high" || dev["profile"] != "work" || !strings.Contains(asJSON(dev["efforts"]), "xhigh") {
		t.Fatal(workers)
	}
	for _, method := range []string{"workers.list", "roles.list"} {
		r.bad(method, obj{"workspace": "elsewhere"})
	}
	r.tick()
	if len(h.launches) != 0 || len(r.call("read", obj{"ref": "team"})["members"].([]any)) != 1 {
		t.Fatal("discovery allocated workers")
	}
}

func TestTemplateDiscoveryPages(t *testing.T) {
	dir := templates(t)
	var data strings.Builder
	for i := 0; i < 21; i++ {
		fmt.Fprintf(&data, "[workers.w%02d]\nagent='codex'\n[roles.r%02d]\nworkers=['w%02d']\n", i, i, i)
	}
	templateFile(t, dir, "config.toml", data.String())
	r, _, _ := setup(t)
	for _, key := range []string{"roles", "workers"} {
		method := key + ".list"
		first := r.call(method, nil)
		if len(first[key].([]any)) != 20 || first["cursor"] != float64(20) {
			t.Fatalf("%s did not return a page of 20 entries", method)
		}
		second := r.call(method, obj{"after": first["cursor"]})
		if entries := second[key].([]any); len(entries) != 1 || entries[0].(obj)["name"] != key[:1]+"20" || second["cursor"] != nil {
			t.Fatal(second)
		}
		r.bad(method, obj{"after": -1})
	}
}

func TestWorkerWithoutLaunchOverridesIsDiscoverable(t *testing.T) {
	dir := templates(t)
	templateFile(t, dir, "config.toml", "[workers.local]\nagent='opencode'\n")
	r, _, _ := setup(t)
	worker := r.call("workers.list", nil)["workers"].([]any)[0].(obj)
	if worker["supports_model"] != false || worker["supports_profile"] != false || asJSON(worker["efforts"]) != "[]" {
		t.Fatal(worker)
	}
	r.bad("delegate", obj{"worker": "local", "model": "example", "task": "inspect"})
	r.call("delegate", obj{"worker": "local", "task": "inspect"})
}

func TestInstructionsOnlyReadForSelectedRole(t *testing.T) {
	dir := templates(t)
	if err := os.Remove(filepath.Join(dir, "backend.md")); err != nil {
		t.Fatal(err)
	}
	r, _, _ := setup(t)
	r.call("roles.list", nil)
	r.call("workers.list", nil)
	r.call("delegate", obj{"role": "reviewer", "task": "inspect"})
	r.call("delegate", obj{"worker": "dev", "task": "inspect"})
	r.call("delegate", obj{"agent": "codex", "role": "plain label", "task": "inspect"})
	r.bad("delegate", obj{"role": "backend", "task": "inspect"})
}

func TestRoleAccessLimit(t *testing.T) {
	dir := templates(t)
	templateFile(t, dir, "config.toml", workerConfig+"\n[roles.writer]\nworkers=['dev']\nmode='write'\n")
	r, h, _ := setup(t)
	r.call("delegate", obj{"role": "writer", "task": "inspect"})
	r.bad("delegate", obj{"role": "writer", "mode": "write", "task": "edit"})
	r.call("delegate", obj{"role": "writer", "mode": "write", "plan_ref": r.approved("Approved"), "task": "edit"})
	r.tick()
	if len(h.launches) != 2 || h.launches[0].Mode != "read" || h.launches[1].Mode != "write" {
		t.Fatal(h.launches)
	}
	if event := r.worker(h.launches[1]).take(); event["plan_read_required"] != true || event["plan_ref"] == nil {
		t.Fatal(event)
	}
}

func TestRoleSelectionAndOverrides(t *testing.T) {
	templates(t)
	for _, tc := range []struct {
		name                                  string
		request                               obj
		agent, worker, model, effort, profile string
	}{
		{"first candidate", obj{"role": "backend"}, "codex", "dev", "dev-model", "high", "work"},
		{"named candidate", obj{"role": "backend", "worker": "deep"}, "codex", "deep", "deep-model", "xhigh", ""},
		{"single override", obj{"worker": "dev", "effort": "xhigh"}, "codex", "dev", "dev-model", "xhigh", "work"},
		{"both overrides", obj{"worker": "dev", "model": "one-off", "effort": "medium"}, "codex", "dev", "one-off", "medium", "work"},
		{"direct", obj{"agent": "codex", "role": "temporary label", "model": "one-off"}, "codex", "", "one-off", "", ""},
		{"native defaults", obj{"worker": "ui"}, "agy", "ui", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h, _ := setup(t)
			tc.request["task"] = "inspect code"
			d := r.call("delegate", tc.request)
			member := r.call("read", obj{"ref": d["agent"]})
			if member["provider"] != tc.agent || member["mode"] != "read" || member["worker"] != tc.worker ||
				member["model"] != tc.model || member["effort"] != tc.effort || member["profile"] != tc.profile {
				t.Fatal(member)
			}
			if d["worker"] != tc.worker || d["provider"] != tc.agent || d["model"] != tc.model || d["effort"] != tc.effort {
				t.Fatal(d)
			}
			r.tick()
			if len(h.launches) != 1 {
				t.Fatal(h.launches)
			}
			l := h.launches[0]
			if l.Provider != tc.agent || l.Model != tc.model || l.Effort != tc.effort || l.Profile != tc.profile || strings.Contains(l.Prompt, "Private role checklist") || strings.Contains(l.Prompt, "inspect code") {
				t.Fatal(l)
			}
			received := r.worker(l).take()
			if received["text"] != "inspect code" || received["mode"] != "read" {
				t.Fatal(received)
			}
			if tc.request["role"] == "backend" {
				if received["role"] != "backend" || received["role_instructions"] != "Private role checklist" || !strings.Contains(l.Prompt, "role_instructions") {
					t.Fatal(received, l.Prompt)
				}
			} else if received["role_instructions"] != nil {
				t.Fatal(received)
			}
		})
	}
}

func TestRoleValidationBeforeReservation(t *testing.T) {
	templates(t)
	r, h, _ := setup(t)
	for _, p := range []obj{
		{"role": "missing"}, {"worker": "unknown"}, {"role": "missing", "worker": "dev"},
		{"role": "backend", "worker": "ui"}, {"agent": "agy", "worker": "dev"},
		{"worker": "dev", "effort": "bogus"}, {"agent": "codex", "model": "--help"},
		{"role": "reviewer", "mode": "write", "plan_ref": r.approved("approved")},
		{"role": "backend", "mode": "write"}, {"role": "backend", "mode": "other"},
	} {
		p["task"] = "review"
		r.bad("delegate", p)
	}
	if len(r.call("read", obj{"ref": "team"})["members"].([]any)) != 1 {
		t.Fatal("failed delegate reserved a worker")
	}
	r.call("delegate", obj{"role": "backend", "task": "inspect"})
	r.tick()
	a := r.worker(h.launches[0])
	a.take()
	if _, err := a.run("delegate", obj{"role": "backend", "task": "write", "mode": "write"}); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("nested access check: %v", err)
	}
}

func TestWorkerSelectionProblemsReachNativeTools(t *testing.T) {
	dir := templates(t)
	r, _, _ := setup(t)
	expectCallProblem(t, r, "delegate", obj{"worker": "dev", "effort": "unsupported", "task": "inspect"}, "worker_selection")
	expectCallProblem(t, r, "delegate", obj{"agent": "opencode", "model": "requested", "task": "inspect"}, "worker_selection")
	expectCallProblem(t, r, "delegate", obj{"role": "unknown", "task": "inspect"}, "worker_selection")
	d := r.call("delegate", obj{"role": "backend", "task": "inspect"})
	expectCallProblem(t, r, "delegate", obj{"queue": d["queue"], "model": "changed", "task": "inspect"}, "worker_selection")
	templateFile(t, dir, "config.toml", "[workers.dev]\nagent='invalid'")
	expectCallProblem(t, r, "workers.list", nil, "worker_selection")
}

func TestQueuePinsRoleAcrossConfigChangesAndRestart(t *testing.T) {
	dir := templates(t)
	r, h, path := setup(t)
	d := r.call("delegate", obj{"role": "backend", "effort": "medium", "task": "first"})
	q := d["queue"]
	templateFile(t, dir, "backend.md", "Changed role")
	templateFile(t, dir, "config.toml", strings.ReplaceAll(workerConfig, "dev-model", "changed"))
	if err := r.b.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := Open(path, h)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	r.b = b
	for _, p := range []obj{
		{"role": "reviewer"}, {"worker": "deep"}, {"model": "changed"}, {"effort": "high"}, {"agent": "agy"}, {"mode": "write"},
	} {
		p["queue"], p["task"] = q, "second"
		r.bad("delegate", p)
	}
	pinned := r.call("delegate", obj{"queue": q, "role": "backend", "worker": "dev", "model": "dev-model", "effort": "medium", "task": "second"})
	if pinned["worker"] != "dev" || pinned["model"] != "dev-model" || pinned["effort"] != "medium" {
		t.Fatal(pinned)
	}
	r.tick()
	a := r.worker(h.launches[0])
	for _, task := range []string{"first", "second"} {
		m := a.take()
		if m["text"] != task || m["role_instructions"] != "Private role checklist" {
			t.Fatal(m)
		}
		a.call("complete", obj{"delivery": m["id"], "summary": "ok"})
		r.tick()
	}
	if len(h.launches) != 1 {
		t.Fatal(h.launches)
	}
	newQueue := r.call("delegate", obj{"role": "backend", "task": "third"})
	if newQueue["model"] != "changed" || newQueue["effort"] != "high" {
		t.Fatal(newQueue)
	}
	r.tick()
	if got := r.worker(h.launches[1]).take(); got["role_instructions"] != "Changed role" {
		t.Fatal(got)
	}
}

func TestCatalogFollowsTeamWorkspace(t *testing.T) {
	templates(t)
	r, h, _ := setup(t)
	templateFile(t, filepath.Join(r.r.Directory, ".agenta"), "config.toml", `
[workers.local]
agent="claude"
[roles.backend]
workers=["local"]
`)
	r.call("delegate", obj{"role": "backend", "task": "first"})
	r.tick()
	a := r.worker(h.launches[0])
	a.take()
	if h.launches[0].Provider != "claude" || !strings.Contains(asJSON(a.call("workers.list", nil)), `"local"`) {
		t.Fatal("workspace worker missing")
	}
	other := r
	other.r.Directory = t.TempDir()
	if strings.Contains(asJSON(other.call("workers.list", nil)), `"local"`) {
		t.Fatal("leaked another workspace")
	}
}

func TestEmptyTemplateCatalogKeepsDirectCalls(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	r, _, _ := setup(t)
	for _, key := range []string{"roles", "workers"} {
		if asJSON(r.call(key+".list", nil)[key]) != "[]" {
			t.Fatalf("expected empty %s", key)
		}
	}
	r.call("delegate", obj{"agent": "pi", "role": "User-defined label", "task": "first"})
}

func TestWorkerBlocksOnlyExpectedDelivery(t *testing.T) {
	r, h, _ := setup(t)
	d := r.call("delegate", obj{"agent": "pi", "task": "review", "model": "provider/model"})
	r.tick()
	a := r.worker(h.launches[0])
	task := r.call("read", obj{"ref": d["task"]})
	a.bad("block", obj{"delivery": "stale", "text": "wrong model"})
	a.call("block", obj{"delivery": task["message"], "text": "wrong model"})
	if got := r.take(); got["type"] != "task.blocked" || got["text"] != "wrong model" || got["task"] != d["task"] {
		t.Fatal(got)
	}
}
