package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/native"
)

// Exercise the installed Codex client without credentials or a model turn.
func TestCodexAppServerWorker(t *testing.T) {
	if os.Getenv("AGENTA_CODEX_INTEGRATION") != "1" {
		t.Skip("set AGENTA_CODEX_INTEGRATION=1 to test with the installed Codex CLI")
	}
	binary := buildDaemonCLI(t, "dev")
	var previousHashes map[string]string
	for _, tc := range []struct{ mode, configured, want string }{
		{"read", "read-only", "readOnly"},
		{"read", "danger-full-access", "dangerFullAccess"},
		{"write", "read-only", "readOnly"},
		{"write", "danger-full-access", "dangerFullAccess"},
	} {
		t.Run(tc.mode+"/"+tc.configured, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			t.Cleanup(cancel)
			root := newE2ETeam(t, ctx, binary)
			root.called = map[string]bool{}
			task := fields{"agent": "codex", "mode": tc.mode, "title": "Test Sandbox", "task": "Inspect sandbox"}
			if tc.mode == "write" {
				root.repository()
				task["plan_ref"] = root.approved("Test sandbox")
			}
			job := root.call("delegate", task)
			worker := root.launch("codex")
			installed := filepath.Join(t.TempDir(), "agenta")
			if err := os.Symlink(binary, installed); err != nil {
				t.Fatal(err)
			}
			args, err := native.Command("codex", installed, "Agenta delivery m1.", tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			config := fmt.Sprintf("sandbox_mode = %q\napproval_policy = \"never\"\n", tc.configured)
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			// Codex workers inherit the active Codex sandbox configuration.
			thread := fields{"cwd": worker.dir, "ephemeral": true}
			flags := args[1 : len(args)-2]
			if i := slices.Index(flags, "--sandbox"); i >= 0 {
				t.Fatalf("unexpected --sandbox override in %q", flags)
			}
			cmd := exec.CommandContext(ctx, "codex", append([]string{"app-server"}, flags...)...)
			cmd.Dir, cmd.Env = worker.dir, append(worker.env, "CODEX_HOME="+home, "AGENTA_BIN="+installed)
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = in.Close()
				_ = cmd.Wait()
			}()
			enc, dec := json.NewEncoder(in), json.NewDecoder(out)
			rpc := func(id int, method string, params fields) fields {
				t.Helper()
				if err := enc.Encode(fields{"id": id, "method": method, "params": params}); err != nil {
					t.Fatal(err)
				}
				for {
					var res struct {
						ID     int
						Result fields
						Error  json.RawMessage
					}
					if err := dec.Decode(&res); err != nil {
						t.Fatalf("%s: %v", method, err)
					}
					if res.ID == id {
						if res.Error != nil {
							t.Fatalf("%s: %s", method, res.Error)
						}
						return res.Result
					}
				}
			}
			rpc(1, "initialize", fields{"clientInfo": fields{"name": "fixture", "version": "1"}, "capabilities": fields{"experimentalApi": true}})
			if err := enc.Encode(fields{"method": "initialized"}); err != nil {
				t.Fatal(err)
			}
			start := rpc(2, "thread/start", thread)
			list := rpc(3, "hooks/list", fields{"threadId": start["thread"].(fields)["id"]})
			hashes := map[string]string{}
			for _, entry := range list["data"].([]any) {
				for _, item := range entry.(fields)["hooks"].([]any) {
					hook := item.(fields)
					if hook["source"] == "sessionFlags" {
						worker.check(hook, fields{"trustStatus": "untrusted"})
						hashes[hook["key"].(string)] = hook["currentHash"].(string)
					}
				}
			}
			if len(hashes) != 4 || previousHashes != nil && !maps.Equal(previousHashes, hashes) {
				t.Fatalf("inconsistent session hook hashes: %v vs %v", previousHashes, hashes)
			}
			previousHashes = hashes
			policy := start["sandbox"].(fields)
			worker.check(policy, fields{"type": tc.want})
			if tc.want == "readOnly" {
				return
			}
			for i, args := range [][]string{{"receive", "{}"}, {"block", `{"text":"test blocker"}`}} {
				result := rpc(4+i, "command/exec", fields{
					"command": append([]string{binary, "call"}, args...), "cwd": worker.dir, "sandboxPolicy": policy,
				})
				if result["exitCode"] != float64(0) {
					t.Fatalf("%s: %v", args[0], result["stderr"])
				}
				if args[0] == "receive" {
					var page fields
					if err := json.Unmarshal([]byte(result["stdout"].(string)), &page); err != nil {
						t.Fatal(err)
					}
					worker.check(worker.one(page), fields{"task": job["task"], "type": "task.assign"})
				}
			}
			root.check(root.take("task.blocked", job["task"]), fields{"text": "test blocker"})
		})
	}
}
