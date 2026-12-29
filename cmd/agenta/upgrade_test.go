package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/transport"
)

func TestDaemonUpgradeVersions(t *testing.T) {
	for _, tc := range []struct {
		running, client string
		upgrade         bool
	}{
		{"1.9.0", "1.10.0", true},
		{"v1.0.0-rc.1", "1.0.0", true},
		{"1.0.0", "v1.0.0+build", false},
		{"1.0.0", "0.9.0", false},
		{"", "1.0.0", false},
		{"unknown", "1.0.0", false},
		{"dev", "1.0.0", false},
		{"1.0.0", "dev", false},
		{"1.0.0", "1.1.0+dev.0123456789ab", false},
		{"1.0.0+dev.0123456789ab", "1.1.0", false},
	} {
		if got := needsUpgrade(daemonStatus{Running: true, Version: tc.running}, tc.client); got != tc.upgrade {
			t.Errorf("upgrade %q to %q = %t", tc.running, tc.client, got)
		}
	}
}

func TestDaemonStartupLockMustBePrivate(t *testing.T) {
	p, err := resolveLocalPaths(filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(p.home, "startup.lock")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	_, err = p.callWithAutostart(t.Context(), transport.Request{Method: "read"}, func(context.Context, bool) error {
		t.Fatal("launched daemon with an insecure startup lock")
		return nil
	})
	if err == nil {
		t.Fatal("accepted an insecure startup lock")
	}
}

func buildDaemonCLI(t *testing.T, version string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "agenta")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-ldflags", "-X main.version="+version, "-o", binary, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v %s", version, err, out)
	}
	return binary
}

func (c *e2eClient) daemonStatus() daemonStatus {
	c.t.Helper()
	var state daemonStatus
	out, err := c.command("status", "--json")
	if err != nil || json.Unmarshal(out, &state) != nil || !state.Running || state.PID <= 0 {
		c.t.Fatalf("daemon status: %v %s", err, out)
	}
	return state
}

func TestDaemonAutoUpgrade(t *testing.T) {
	old, current := buildDaemonCLI(t, "0.9.0"), buildDaemonCLI(t, "v0.10.0")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	root := newE2ETeam(t, ctx, old)
	root.called = map[string]bool{}
	job := root.delegate("pi")
	worker := root.launch("pi")
	worker.take("task.assign", job["task"])
	before := root.daemonStatus()
	root.binary = current
	if state := root.daemonStatus(); state.PID != before.PID {
		t.Fatal("status replaced the daemon")
	}
	newWorker := *worker
	newWorker.binary = current
	newWorker.read("self")
	if state := root.daemonStatus(); state.PID != before.PID {
		t.Fatal("worker triggered an owner-only upgrade")
	}
	token := filepath.Join(root.root, "data", stopTokenName)
	if err := os.Chmod(token, 0644); err != nil {
		t.Fatal(err)
	}
	_, callErr := root.command("call", "read", `{"ref":"self"}`)
	if err := os.Chmod(token, 0600); err != nil {
		t.Fatal(err)
	}
	if callErr == nil || root.daemonStatus().PID != before.PID {
		t.Error("upgrade did not reject an insecure stop credential")
	}
	config := filepath.Join(root.root, "config", "agenta", "config.toml")
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte("invalid ="), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := root.command("call", "read", `{"ref":"self"}`); err == nil || root.daemonStatus().PID != before.PID {
		t.Error("invalid configuration should abort upgrade before stopping the daemon")
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}

	// Every racing caller must see the original team on the new daemon.
	const clients = 6
	results := make(chan error, clients)
	for range clients {
		go func() {
			out, err := root.command("call", "read", `{"ref":"self"}`)
			var self struct{ Team string }
			if err == nil && (json.Unmarshal(out, &self) != nil || self.Team != job["team"]) {
				err = fmt.Errorf("unexpected team: %s", out)
			}
			if err != nil {
				err = fmt.Errorf("concurrent read: %w %s", err, out)
			}
			results <- err
		}()
	}
	for range clients {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	after := root.daemonStatus()
	if after.PID == before.PID || after.Version != "v0.10.0" {
		t.Fatalf("daemon was not upgraded: %+v -> %+v", before, after)
	}
	worker.complete("delivered across the upgrade")
	root.check(root.take("task.result", job["task"]), fields{"text": "delivered across the upgrade"})
	root.binary = old
	root.read("self")
	if state := root.daemonStatus(); state.PID != after.PID {
		t.Fatalf("current or older client restarted the daemon: %+v", state)
	}
	// A separate installation can win the race between the initial probe
	// and the stop. The new daemon's credential must not be used to stop it.
	local, err := resolveLocalPaths(filepath.Join(root.root, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if launch, err := local.stopForUpgrade(ctx); err != nil || launch {
		t.Fatalf("stale upgrade: launch = %v, err = %v", launch, err)
	}
	if state := root.daemonStatus(); state.PID != after.PID {
		t.Fatal("stale upgrade decision stopped the replacement daemon")
	}
}

func TestDaemonLocalVersions(t *testing.T) {
	const local = "1.0.0+dev.0123456789ab"
	for _, running := range []string{"dev", local, "1.0.0+dev.abcdef123456"} {
		state := daemonStatus{Version: running, Started: time.Unix(1, 0).UTC().Format(time.RFC3339Nano)}
		if !needsUpgrade(state, local) {
			t.Errorf("rebuilt %s did not replace %s", local, running)
		}
		state.Started = time.Now().Add(time.Hour).Format(time.RFC3339Nano)
		if needsUpgrade(state, local) {
			t.Errorf("older executable replaced %s", running)
		}
	}
}

func TestDaemonDevRebuild(t *testing.T) {
	binary := buildDaemonCLI(t, "dev")
	root := newE2ETeam(t, t.Context(), binary)
	root.called = map[string]bool{}
	root.read("self")
	before := root.daemonStatus()
	now := time.Now()
	if err := os.Chtimes(binary, now, now); err != nil {
		t.Fatal(err)
	}
	root.read("self")
	after := root.daemonStatus()
	if before.PID == after.PID {
		t.Fatal("rebuilt dev CLI left the previous daemon running")
	}
	root.read("self")
	if root.daemonStatus().PID != after.PID {
		t.Fatal("unchanged dev CLI restarted the daemon")
	}
}
