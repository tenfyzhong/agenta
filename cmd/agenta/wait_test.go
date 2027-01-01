package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/transport"
	"github.com/tenfyzhong/agenta/internal/workspace"
)

func TestWaitCommandOneShotAndStream(t *testing.T) {
	t.Setenv("AGENTA_TOKEN", "")
	home := filepath.Join(t.TempDir(), "home")
	workspace := t.TempDir()
	local, err := resolveLocalPaths(home)
	if err != nil {
		t.Fatal(err)
	}
	h := &waitTestHost{}
	engine, err := bus.Open(filepath.Join(home, "bus.sqlite"), h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	served := make(chan error, 1)
	go func() {
		served <- transport.Serve(ctx, local.socket, func(ctx context.Context, q transport.Request) (any, error) {
			if q.Method == daemonStatusMethod {
				return daemonStatus{Running: true, Version: version}, nil
			}
			if waitMethod(q.Method) {
				return waitRequest(ctx, engine, q)
			}
			return engine.Handle(ctx, busRequest(ctx, q))
		})
	}()
	// Wait for socket.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := transport.Call(ctx, local.socket, transport.Request{Method: "help"}); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	t.Setenv("AGENTA_HOME", home)
	t.Setenv("AGENTA_WORKSPACE", workspace)
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("AGENTA_SESSION", "stream-owner")
	t.Setenv("AGENTA_TEAM", "")
	o, err := readOrigin()
	if err != nil {
		t.Fatal(err)
	}

	// Delegate two tasks.
	params, _ := json.Marshal(map[string]any{
		"agent": "agy",
		"count": 2,
		"tasks": []map[string]any{
			{"key": "a", "title": "Task A", "task": "Do A"},
			{"key": "b", "title": "Task B", "task": "Do B"},
		},
	})
	raw, err := engine.Handle(ctx, busRequest(ctx, o.request("", "delegate", params)))
	if err != nil {
		t.Fatal(err)
	}
	teamID := raw.(map[string]any)["team"].(string)
	if err := engine.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.launches) != 2 {
		t.Fatalf("expected 2 launches, got %d", len(h.launches))
	}

	// Start `agenta wait --team <id> --stream --timeout 5s`.
	var out bytes.Buffer
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- run(ctx, []string{"wait", "--team", teamID, "--stream", "--timeout", "5s"}, nil, &out)
	}()

	time.Sleep(50 * time.Millisecond)
	// Complete first task -> stream emits first batch.
	for _, l := range h.launches {
		_, err := engine.Handle(ctx, bus.Request{Token: l.Token, Method: "receive"})
		if err != nil {
			t.Fatal(err)
		}
		comp, _ := json.Marshal(map[string]any{"summary": "Done " + l.Task})
		if _, err := engine.Handle(ctx, bus.Request{Token: l.Token, Method: "complete", Params: comp}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond)
	}

	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("agenta wait --stream failed: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for agenta wait --stream to exit after all tasks completed")
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 1 {
		t.Fatalf("expected NDJSON output lines, got %q", out.String())
	}
	var last bus.WaitResult
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatalf("invalid JSON line %q: %v", lines[len(lines)-1], err)
	}
	if !last.AllDone || last.Team != teamID {
		t.Fatalf("expected final stream line to have all_done=true, got %+v", last)
	}

	// One-shot wait returns immediately when queued events exist after cursor 0.
	var oneShot bytes.Buffer
	if err := run(ctx, []string{"wait", "--team", teamID, "--after", "0", "--timeout", "2s"}, nil, &oneShot); err != nil {
		t.Fatalf("agenta wait one-shot failed: %v", err)
	}
	var got bus.WaitResult
	if err := json.Unmarshal(oneShot.Bytes(), &got); err != nil {
		t.Fatalf("invalid one-shot JSON %q: %v", oneShot.String(), err)
	}
	if got.Team != teamID || len(got.Events) != 2 || !got.AllDone {
		t.Fatalf("unexpected one-shot wait result: %+v", got)
	}

	// The owner may attach after a burst of events and completion.
	sender := h.launches[0]
	owner, err := engine.Handle(ctx, busRequest(ctx, o.request("", "read", json.RawMessage(`{"ref":"self"}`))))
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := json.Marshal(map[string]any{"to": owner.(map[string]any)["self"], "text": "update"})
	for range 50 {
		if _, err := engine.Handle(ctx, bus.Request{Token: sender.Token, Method: "send", Params: msg}); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if err := run(ctx, []string{"wait", "--team", teamID, "--stream", "--timeout", "2s"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	lines = strings.Split(strings.TrimSpace(out.String()), "\n")
	var first, final bus.WaitResult
	if len(lines) != 2 || json.Unmarshal([]byte(lines[0]), &first) != nil || json.Unmarshal([]byte(lines[1]), &final) != nil ||
		first.AllDone || !final.AllDone || len(first.Events) != 50 || len(final.Events) != 2 || first.Cursor >= final.Events[0].Seq {
		t.Fatalf("stream truncated or repeated the last page: %d pages, sizes %d, %d", len(lines), len(first.Events), len(final.Events))
	}
}

type waitTestHost struct {
	launches []bus.Launch
}

func (f *waitTestHost) Target(context.Context, string) (string, string, error) {
	return "refs/heads/test", "base", nil
}
func (f *waitTestHost) Integrate(context.Context, string, string, string, []string) (workspace.Integration, error) {
	return workspace.Integration{}, nil
}
func (f *waitTestHost) Contains(context.Context, string, string, string, string) error { return nil }
func (f *waitTestHost) Prepare(_ context.Context, l bus.Launch, _ []string) (string, string, error) {
	return l.Root, "base", nil
}
func (f *waitTestHost) Start(_ context.Context, l bus.Launch) (string, string, error) {
	f.launches = append(f.launches, l)
	return "block:" + l.Member, "session:" + l.Team, nil
}
func (*waitTestHost) CloseWorker(context.Context, string, string) error { return nil }
func (*waitTestHost) CleanupSession(context.Context, string, string, []string) (bool, error) {
	return false, nil
}
func (*waitTestHost) DestroyEmptySession(context.Context, string) (bool, error) {
	return false, nil
}
func (f *waitTestHost) Rename(context.Context, string, string) error { return nil }
func (f *waitTestHost) Verify(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (f *waitTestHost) Wake(context.Context, string, string, string) error { return nil }
