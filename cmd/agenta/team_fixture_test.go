package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type fields = map[string]any

var fixtureAgents = []string{"codex", "claude", "agy", "pi", "omp", "opencode"}

type fixtureTerminal struct {
	Command []string
	CWD     string
}

type fixtureIdentity struct {
	Agent, Token, Directory string
}

// Rex records the requested terminal. The test owns each process so it can
// synchronize multiple live workers and reap the entire team on failure.
func recordE2ETerminal(root string) error {
	if len(os.Args) != 6 || os.Args[5] != "-" {
		return fmt.Errorf("invalid Rex command")
	}
	var request struct {
		Queries []string
		Layout  struct {
			Block struct{ Options fixtureTerminal }
		}
	}
	if err := json.NewDecoder(os.Stdin).Decode(&request); err != nil {
		return err
	}
	reply := json.NewEncoder(os.Stdout)
	switch os.Args[4] {
	case "target.resolve":
		if len(request.Queries) != 1 {
			return fmt.Errorf("expected one Rex query")
		}
		return reply.Encode(fields{"results": []fields{{"status": "resolved", "target": fields{
			"block_id": request.Queries[0], "session_id": rexFixtureSession, "window_id": rexFixtureWindow,
		}}}})
	case "session.view":
		return rexFixtureView()
	case "session.new_split", "session.new_window":
		terminal := request.Layout.Block.Options
		if slices.Contains(terminal.Command, "dashboard") {
			return reply.Encode(fields{"window_id": "window:fixture-dashboard", "block_ids": []string{rexFixtureBoard}})
		}
		f, err := os.CreateTemp(root, "pending-")
		if err != nil {
			return err
		}
		err = json.NewEncoder(f).Encode(terminal)
		if closeErr := f.Close(); closeErr != nil {
			return closeErr
		}
		if err != nil {
			return err
		}
		id := filepath.Base(f.Name())
		if err := os.Rename(f.Name(), filepath.Join(root, "launch-"+id)); err != nil {
			return err
		}
		return reply.Encode(fields{"block_ids": []string{"block:" + id}})
	case "session.list_blocks":
		return reply.Encode(fields{"blocks": []any{}})
	case "session.set_block_label", "session.set_window_label", "session.move_window":
		return reply.Encode(fields{})
	case "com.superlogical.terminal.process":
		return reply.Encode(fields{"last_exit": nil})
	default:
		return fmt.Errorf("unexpected terminal operation %s", os.Args[4])
	}
}

// A provider uses a private pipe to hand its identity to the test driver.
// No credentials go to disk, command arguments or test logs.
func fixtureProvider(agent string) error {
	token := os.Getenv("AGENTA_TOKEN")
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	args := strings.Join(os.Args[1:], " ")
	if token == "" || strings.Contains(args, token) || !strings.Contains(args, "Agenta delivery ") {
		return fmt.Errorf("invalid %s launch", agent)
	}
	if err := json.NewEncoder(os.Stdout).Encode(fixtureIdentity{agent, token, dir}); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}

type e2eClient struct {
	t                 *testing.T
	ctx               context.Context
	root, binary, dir string
	env               []string
	closeWorker       func()
	called            map[string]bool
}

func newE2ETeam(t *testing.T, ctx context.Context, binary string) *e2eClient {
	t.Helper()
	temp, err := os.MkdirTemp("/tmp", "agenta-team-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	root, err := filepath.EvalSymlinks(temp)
	if err != nil {
		t.Fatal(err)
	}
	dir, bin := filepath.Join(root, "project"), filepath.Join(root, "bin")
	for _, path := range []string{dir, bin} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Git uses true as the non-interactive editor when continuing a rebase.
	for _, name := range []string{"git", "true"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(slices.Clone(fixtureAgents), "rex") {
		if err := os.Symlink(self, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".bash_profile"), []byte("export PATH=\"$HOME/bin\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r := &e2eClient{t: t, ctx: ctx, binary: binary, root: root, dir: dir, env: []string{
		"HOME=" + root, "PATH=" + bin, "AGENTA_HOME=" + filepath.Join(root, "data"),
		"XDG_CONFIG_HOME=" + filepath.Join(root, "config"), "XDG_DATA_HOME=" + filepath.Join(root, "xdg"),
		"AGENTA_LOGIN_SHELL=/bin/bash", "AGENTA_SESSION=e2e", "AGENTA_MCP_PORT=0", "REX_BLOCK=" + rexFixtureAnchor,
		"FIXTURE_TEAM=" + root, "GORACE=atexit_sleep_ms=0", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.org",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.org",
	}}
	t.Cleanup(r.stop)
	return r
}

func (c *e2eClient) stop() {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.binary, "stop")
	cmd.Env, cmd.Dir = c.env, c.dir
	if out, err := cmd.CombinedOutput(); err != nil {
		c.t.Fatalf("stop: %v %s", err, out)
	}
	paths, err := resolveLocalPaths(filepath.Join(c.root, "data"))
	if err != nil {
		c.t.Fatal(err)
	}
	awaitDaemonStop(c.t, ctx, paths)
}

func (c *e2eClient) launch(agent string) *e2eClient {
	c.t.Helper()
	var launch string
	waitRexDashboard(c.t, c.ctx, "worker launch", func(context.Context) (bool, error) {
		files, err := filepath.Glob(filepath.Join(c.root, "launch-*"))
		if len(files) == 0 {
			return false, err
		}
		launch = files[0]
		return true, nil
	})
	data, err := os.ReadFile(launch)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := os.Remove(launch); err != nil {
		c.t.Fatal(err)
	}
	var term fixtureTerminal
	if err := json.Unmarshal(data, &term); err != nil {
		c.t.Fatal(err)
	}
	args := term.Command
	if len(args) != 5 || args[0] != "/usr/bin/env" || args[2] != c.binary || args[3] != "worker" ||
		(term.CWD != c.dir && !strings.HasPrefix(term.CWD, c.dir+"/.git/")) {
		c.t.Fatalf("invalid %s terminal", agent)
	}
	cmd := exec.CommandContext(c.ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Env = term.CWD, c.env
	in, err := cmd.StdinPipe()
	if err != nil {
		c.t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		c.t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	closed := false
	closeWorker := func() {
		if closed {
			return
		}
		closed = true
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			c.t.Errorf("%s exit: %v %s", agent, err, stderr.String())
		}
	}
	c.t.Cleanup(closeWorker)
	var identity fixtureIdentity
	if err := json.NewDecoder(out).Decode(&identity); err != nil {
		c.t.Fatalf("launch %s: %v", agent, err)
	}
	if identity.Agent != agent || identity.Token == "" || identity.Directory != term.CWD {
		c.t.Fatalf("wrong worker or directory for %s", agent)
	}
	worker := *c
	worker.env = append(slices.Clone(c.env), "AGENTA_TOKEN="+identity.Token)
	worker.dir, worker.closeWorker = term.CWD, closeWorker
	return &worker
}

func (c *e2eClient) invoke(method string, params fields) ([]byte, error) {
	c.t.Helper()
	data, err := json.Marshal(params)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.command("call", method, string(data))
}

func (c *e2eClient) command(args ...string) ([]byte, error) {
	cmd := exec.CommandContext(c.ctx, c.binary, args...)
	cmd.Env, cmd.Dir = c.env, c.dir
	return cmd.CombinedOutput()
}

func (c *e2eClient) call(method string, params fields) fields {
	c.t.Helper()
	raw, err := c.invoke(method, params)
	if err != nil {
		c.t.Fatalf("%s: %v %s", method, err, raw)
	}
	var result fields
	if err := json.Unmarshal(raw, &result); err != nil {
		c.t.Fatalf("%s: %v %s", method, err, raw)
	}
	c.called[method] = true
	return result
}

func (c *e2eClient) reject(method string, params fields, want string) {
	c.t.Helper()
	raw, err := c.invoke(method, params)
	if err == nil || !strings.Contains(string(raw), want) {
		c.t.Fatalf("%s should fail with %q: %v %s", method, want, err, raw)
	}
}

func (c *e2eClient) check(got, want fields) {
	c.t.Helper()
	for key, value := range want {
		if actual, ok := got[key]; !ok || !reflect.DeepEqual(actual, value) {
			c.t.Fatalf("%s: got %v, want %v in %v", key, actual, value, got)
		}
	}
}

func (c *e2eClient) read(ref any) fields {
	c.t.Helper()
	return c.call("read", fields{"ref": ref})
}

func (c *e2eClient) full(ref any, want string) {
	c.t.Helper()
	params := fields{"ref": ref, "view": "full"}
	var body strings.Builder
	for {
		page := c.call("read", params)
		body.WriteString(page["text"].(string))
		if page["cursor"] == nil {
			break
		}
		if page["cursor"] == params["after"] {
			c.t.Fatal("pagination stopped advancing")
		}
		params["after"] = page["cursor"]
	}
	if body.String() != want {
		c.t.Fatalf("incorrect full text for %s", ref)
	}
}

func (c *e2eClient) delegate(agent string) fields {
	c.t.Helper()
	return c.call("delegate", fields{"agent": agent, "title": "Inspect Files", "task": "Inspect files"})
}

func (c *e2eClient) complete(text string) fields {
	c.t.Helper()
	return c.call("complete", fields{"summary": text})
}

func (c *e2eClient) one(page fields) fields {
	c.t.Helper()
	events, ok := page["events"].([]any)
	if !ok || len(events) != 1 {
		c.t.Fatalf("expected one event in %v", page)
	}
	return events[0].(fields)
}

func (c *e2eClient) take(kind string, task any) fields {
	c.t.Helper()
	params := fields{"wait_ms": 10000, "type": kind}
	if task != nil {
		params["task"] = task
	}
	page := c.call("receive", params)
	if events, _ := page["events"].([]any); len(events) == 0 {
		ref := task
		if ref == nil {
			ref = "team"
		}
		c.t.Fatalf("missing %s for %v: %v", kind, task, c.read(ref))
	}
	event := c.one(page)
	c.check(event, fields{"type": kind})
	if task != nil {
		c.check(event, fields{"task": task})
	}
	return event
}

func (c *e2eClient) empty() {
	c.t.Helper()
	page := c.call("receive", fields{})
	if events, ok := page["events"].([]any); !ok || len(events) != 0 {
		c.t.Fatalf("expected empty inbox: %v", page)
	}
}

func (c *e2eClient) draft(body string) any {
	d := c.call("plan.prepare", fields{})
	if err := os.WriteFile(d["plan_file"].(string), []byte(body), 0600); err != nil {
		c.t.Fatal(err)
	}
	return d["draft_id"]
}
func (c *e2eClient) approved(body string) any {
	ref := c.call("plan.create", fields{"draft_id": c.draft(body)})["plan_ref"]
	c.call("plan.approve", fields{"plan_ref": ref})
	return ref
}
