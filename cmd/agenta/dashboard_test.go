package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
	"github.com/tenfyzhong/agenta/internal/board"
	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/transport"
)

func TestDashboardNoServiceDoesNotCreateState(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	t.Setenv("AGENTA_HOME", home)
	t.Setenv("AGENTA_TOKEN", "")
	for _, command := range []string{"dashboard", "status"} {
		if err := run(t.Context(), []string{command, "--help"}, nil, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if command == "status" {
			var out bytes.Buffer
			if err := run(t.Context(), []string{command}, nil, &out); err != nil || !strings.Contains(out.String(), "not running") {
				t.Fatal(out.String(), err)
			}
		}
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("viewer created data directory: %v", err)
	}
}

func TestAutomaticDashboardDoesNotStartOrReplaceDaemon(t *testing.T) {
	t.Setenv("AGENTA_TOKEN", "")
	home := filepath.Join(t.TempDir(), "absent")
	t.Setenv("AGENTA_HOME", home)
	err := run(t.Context(), []string{"__dashboard", "--team", "gtest"}, nil, &bytes.Buffer{})
	if !errors.Is(err, errDashboardUnavailable) {
		t.Fatalf("expected automatic dashboard to require its launching daemon, got %v", err)
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("automatic dashboard created state: %v", err)
	}
}

func TestDashboardOwnerOnly(t *testing.T) {
	for _, method := range []string{"dashboard.list", "dashboard.watch_list", "dashboard.snapshot", "dashboard.watch", "dashboard.message", "dashboard.chat", "dashboard.action"} {
		if !ownerMethod(method) {
			t.Errorf("%s exposed to generic calls", method)
		}
		if _, err := dashboardRequest(t.Context(), nil, transport.Request{Method: method, Token: "worker"}); err == nil || !strings.Contains(err.Error(), "worker") {
			t.Fatalf("%s: %v", method, err)
		}
	}
	t.Setenv("AGENTA_TOKEN", "worker")
	t.Setenv("AGENTA_HOME", t.TempDir())
	for _, cmd := range []string{"status", "dashboard", "__dashboard"} {
		if err := run(t.Context(), []string{cmd, "--all"}, nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "worker") {
			t.Errorf("managed worker %s: %v", cmd, err)
		}
	}
}

func TestDashboardActionRequiresConfirmation(t *testing.T) {
	_, err := dashboardRequest(t.Context(), nil, transport.Request{
		Method: "dashboard.action",
		Params: json.RawMessage(`{"team":"g1","target":"t1","kind":"pause","revision":"old","request_id":"one"}`),
	})
	if err == nil || !strings.Contains(err.Error(), "confirm") {
		t.Fatalf("dashboard accepted an unconfirmed action or returned the wrong error: %v", err)
	}
}

func TestDashboardCLI(t *testing.T) {
	// Keep origin lookup out of the user’s live session logs.
	t.Setenv("HOME", t.TempDir())
	for _, k := range []string{"XDG_DATA_HOME", "CODEX_HOME", "PI_CODING_AGENT_DIR", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("REX_BLOCK", "")
	t.Setenv("AGENTA_WORKSPACE", "")
	home, err := os.MkdirTemp("/tmp", "agenta-board-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("AGENTA_HOME", home)
	local, err := resolveLocalPaths(home)
	if err != nil {
		t.Fatal(err)
	}
	b, err := bus.Open(filepath.Join(home, "bus.sqlite"), host{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() {
		stopped <- transport.Serve(ctx, local.socket, func(c context.Context, q transport.Request) (any, error) {
			return dashboardRequest(c, b, q)
		})
	}()
	defer func() {
		cancel()
		if e := <-stopped; e != nil {
			t.Error(e)
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(local.socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("socket did not appear")
		}
		time.Sleep(time.Millisecond)
	}
	call := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(ctx, args, nil, &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	if got := strings.TrimSpace(call("status", "--all", "--json")); got != "[]" {
		t.Fatalf("empty list = %s", got)
	}
	// The automatic viewer should use dashboard.list directly. This server
	// handles only dashboard requests, so a daemon upgrade probe would fail.
	if err := run(ctx, []string{"__dashboard", "--team", "gmissing"}, nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "unknown team") {
		t.Fatalf("automatic dashboard did not query the existing service: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "startup.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("automatic dashboard tried to manage the daemon: %v", err)
	}
	dir, _ := os.Getwd()
	dir, _ = filepath.EvalSymlinks(dir)
	add := func(thread string) {
		t.Helper()
		_, err := b.Handle(ctx, bus.Request{Method: "delegate", Directory: dir, Root: thread, SessionTitle: thread, Params: json.RawMessage(`{"team_title":"CLI diagnostics","title":"Explore status","agent":"codex","task":"Check status"}`)})
		if err != nil {
			t.Fatal(err)
		}
	}
	c := dashboardClient{socket: local.socket}
	listVersion := checkDashboardListWatch(t, c, add)
	first, err := c.List(ctx)
	if err != nil || len(first) != 1 {
		t.Fatal(first, err)
	}
	var snap board.Snapshot
	if err := json.Unmarshal([]byte(call("status", "--team", first[0].ID, "--json")), &snap); err != nil || snap.Team.ID == "" || len(snap.Tasks) != 1 || snap.Tasks[0].Title != "Explore status" {
		t.Fatalf("status = %+v %v", snap, err)
	}
	if got := call("status", "--team", snap.Team.ID); !strings.Contains(got, "Explore status") || !strings.Contains(got, "waiting") || !strings.Contains(got, "codex") {
		t.Fatal(got)
	}
	pause := board.Action{
		Team: snap.Team.ID, Target: snap.Tasks[0].ID, Revision: snap.Tasks[0].ActionRevision,
		Kind: "pause", RequestID: "pause-in-dashboard", Confirmed: true,
	}
	applied, err := c.Act(ctx, pause)
	if err != nil || applied.Event == "" {
		t.Fatalf("dashboard action: %+v, %v", applied, err)
	}
	paused, err := c.Watch(ctx, snap.Team.ID, "", -1)
	if err != nil || paused.Tasks[0].State != "paused" {
		t.Fatalf("paused snapshot: %+v, %v", paused, err)
	}
	resume := pause
	resume.Kind, resume.RequestID, resume.Revision = "resume", "resume-in-dashboard", paused.Tasks[0].ActionRevision
	if _, err := c.Act(ctx, resume); err != nil {
		t.Fatal(err)
	}
	snap, err = c.Watch(ctx, snap.Team.ID, "", -1)
	if err != nil || snap.Tasks[0].State != "waiting" {
		t.Fatalf("resumed snapshot: %+v, %v", snap, err)
	}
	add("two")
	// A change between requests must not wait for another notification.
	catchUp, cancelCatchUp := context.WithTimeout(ctx, time.Second)
	defer cancelCatchUp()
	if list, next, err := c.WatchList(catchUp, listVersion); err != nil || next <= listVersion || len(list) != 2 {
		t.Fatalf("watch missed the second team: %+v, version %d, %v", list, next, err)
	}
	if got := call("status", "--all"); strings.Count(got, "CLI diagnostics") != 2 ||
		!strings.Contains(got, "Main session title  one") || !strings.Contains(got, "Main session title  two") {
		t.Fatal(got)
	}
	for _, args := range [][]string{{"status", "--team", "bad"}, {"status", "--team", snap.Team.ID, "--all"}, {"dashboard", "--json"}, {"dashboard", "--team", "bad"}, {"status", "extra"}} {
		if err := run(ctx, args, nil, &bytes.Buffer{}); err == nil {
			t.Errorf("expected error for %v", args)
		}
	}
	done := make(chan board.Snapshot, 1)
	wait, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	go func() { s, _ := c.Watch(wait, snap.Team.ID, "", snap.Team.Version); done <- s }()
	add("one")
	if got := <-done; len(got.Tasks) != 2 || got.Team.Version <= snap.Team.Version {
		t.Errorf("watch failed: %+v", got)
	}
	var teams []board.Summary
	if err := json.Unmarshal([]byte(call("status", "--all", "--json")), &teams); err != nil || len(teams) != 2 {
		t.Fatalf("status --all --json = %+v, %v", teams, err)
	}
	for _, team := range teams {
		if team.Title != "two" {
			continue
		}
		var other board.Snapshot
		if err := json.Unmarshal([]byte(call("status", "--team", team.ID, "--json")), &other); err != nil || len(other.Tasks) != 1 {
			t.Fatalf("status for team two = %+v, %v", other, err)
		}
		params, err := json.Marshal(map[string]string{"task": other.Tasks[0].ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Handle(ctx, bus.Request{Method: "cancel", Directory: dir, Root: "two", Params: params}); err != nil {
			t.Fatal(err)
		}
	}
	if err := json.Unmarshal([]byte(call("status", "--all", "--json")), &teams); err != nil || len(teams) != 2 {
		t.Fatalf("status --all --json after cancellation = %+v, %v", teams, err)
	}
	if !slices.ContainsFunc(teams, func(s board.Summary) bool { return s.Title == "two" && s.Cancelled == 1 }) {
		t.Fatalf("status --all --json excluded the cancelled team: %+v", teams)
	}
}

func checkDashboardListWatch(t *testing.T, c dashboardClient, add func(string)) int64 {
	t.Helper()
	initial, version, err := c.WatchList(t.Context(), -1)
	if err != nil || len(initial) != 0 || version < 0 {
		t.Fatalf("initial team list = %+v, version %d, %v", initial, version, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var teams []board.Summary
	var next int64
	done := make(chan error, 1)
	go func() {
		var err error
		teams, next, err = c.WatchList(ctx, version)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("quiet list returned immediately: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	add("one")
	if err := <-done; err != nil || next <= version || len(teams) != 1 {
		t.Fatalf("team creation did not wake the list: %+v, version %d, %v", teams, next, err)
	}
	return next
}

func TestDashboardSelection(t *testing.T) {
	teams := []board.Summary{
		{ID: "a", Session: "session:s", Directory: "/a", Origin: "block:parent"},
		{ID: "b", Session: "session:s", Directory: "/b"},
		{ID: "c", Session: "session:t", Directory: "/a"},
	}
	for _, tt := range []struct{ block, session, dir, want string }{
		{"block:parent", "session:s", "/b", "a"},
		{"block:other", "session:s", "/b", ""},
		{"block:other", "session:t", "/b", "c"},
		{"", "", "/a", ""},
		{"", "", "/b", "b"},
		{"block:parent", "", "/b", "b"},
		{"block:parent", "", "/other", ""},
		{"", "", "/other", ""},
	} {
		if got := currentDashboard(teams, tt.block, tt.session, tt.dir, false); got != tt.want {
			t.Errorf("%+v got %s", tt, got)
		}
	}
}

func TestHostPassesDashboardWithWorkerLaunch(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		home := t.TempDir()
		h := host{home: home, binary: "/agenta", dashboard: enabled, launch: func(_ context.Context, l rex.Launch) (string, string, error) {
			if enabled {
				want := rex.Dashboard{Team: "g", Dir: "/project", Executable: "/agenta", Home: home}
				if l.Dashboard == nil || *l.Dashboard != want {
					t.Fatalf("dashboard = %+v, want %+v", l.Dashboard, want)
				}
			} else if l.Dashboard != nil {
				t.Fatal("dashboard disabled")
			}
			return "block:w", "session:s", nil
		}}
		if _, _, err := h.Start(t.Context(), bus.Launch{Root: "/project", Team: "g"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDefaultDashboardSelectionSkipsFinishedTeams(t *testing.T) {
	teams := []board.Summary{
		{ID: "done", Total: 1, Done: 1, Session: "session:s", Origin: "block:parent"},
		{ID: "cancelled", Total: 1, Cancelled: 1, Session: "session:s"},
		{ID: "active", Total: 1, Waiting: 1, Session: "session:s"},
	}
	if got := currentDashboard(teams, "block:parent", "session:s", "", true); got != "active" {
		t.Fatalf("matched %q, want active team", got)
	}
	if got := currentDashboard(teams[:2], "block:parent", "session:s", "", true); got != "" {
		t.Fatalf("matched %q when there are only finished teams", got)
	}
	if got := currentDashboard(teams, "block:parent", "session:s", "", false); got != "done" {
		t.Fatalf("status no longer matches the finished team: %q", got)
	}
}

func TestHostReleasesMovedWorkerWithoutClosingIt(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "rex")
	const script = `#!/bin/sh
case "$4" in
    target.resolve) echo '{"results":[{"status":"resolved","target":{"session_id":"session:other","block_id":"block:w"}}]}' ;;
    *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTA_REX_BIN", bin)
	if err := rex.CloseWorker(t.Context(), "session:team", "block:w"); err == nil {
		t.Fatal("accepted wrong session")
	}
	if err := (host{}).CloseWorker(t.Context(), "session:team", "block:w"); !errors.Is(err, rex.ErrWorkerMoved) {
		t.Fatalf("expected rex.ErrWorkerMoved so broker releases moved pane without resuming, got %v", err)
	}
}

func TestStatusDoesNotReportAnAssignedWorkerAsIdle(t *testing.T) {
	var out bytes.Buffer
	if err := printSnapshot(&out, board.Snapshot{Team: board.Summary{Total: 1}, Workers: []board.Worker{{ID: "agent", Online: true, Active: "task"}}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(out.String()), "waiting") {
		t.Fatal(out.String())
	}
}

func TestStatusDetailsLabelBothTitles(t *testing.T) {
	for _, title := range []string{"Parent", "Shared", ""} {
		var out bytes.Buffer
		s := board.Summary{TeamTitle: "Shared", Title: title, Total: 1}
		if err := printSnapshot(&out, board.Snapshot{Team: s}); err != nil {
			t.Fatal(err)
		}
		if title == "" {
			title = "—"
		}
		for _, field := range []string{"Team title  Shared", "Main session title  " + title} {
			if strings.Count(out.String(), field) != 1 {
				t.Fatalf("expected one %q in %s", field, out.String())
			}
		}
	}
}

func TestStatusEscapesTerminalControls(t *testing.T) {
	var buf bytes.Buffer
	printSnapshot(&buf, board.Snapshot{Team: board.Summary{Title: "\x1b[2Jbad\nname", Total: 1, Cancelled: 1}, Tasks: []board.Task{{Title: "a\rb", Reason: "\x1b[2J"}}})
	if strings.ContainsAny(buf.String(), "\x1b\r") || !strings.Contains(buf.String(), "Cancelled") {
		t.Fatal(buf.String())
	}
}

func TestStatusIdentifiesMainSession(t *testing.T) {
	var out bytes.Buffer
	summary := board.Summary{ID: "team-1", Title: "Build", MainAgent: "Codex", MainSession: "thread-42", Session: "session:workers", Directory: "/path/private"}
	if err := printSummary(&out, summary); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "Codex") || !strings.Contains(got, "thread-42") || strings.Contains(got, "session:workers") || strings.Contains(got, "private") {
		t.Fatal(got)
	}
	out.Reset()
	summary.Title = ""
	if err := printSummary(&out, summary); err != nil || strings.Count(out.String(), summary.ID) != 1 || strings.Contains(out.String(), "private") {
		t.Fatalf("untitled team: %s, %v", out.String(), err)
	}
}

func TestDashboardMessage64KiBUTF8AndChatPaginationOverSocket(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, k := range []string{"XDG_DATA_HOME", "CODEX_HOME", "PI_CODING_AGENT_DIR", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(k, "")
	}
	t.Setenv("AGENTA_TOKEN", "")
	t.Setenv("REX_BLOCK", "")
	t.Setenv("AGENTA_WORKSPACE", "")
	home, err := os.MkdirTemp("/tmp", "agenta-msg-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("AGENTA_HOME", home)
	local, err := resolveLocalPaths(home)
	if err != nil {
		t.Fatal(err)
	}
	b, err := bus.Open(filepath.Join(home, "bus.sqlite"), host{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() {
		stopped <- transport.Serve(ctx, local.socket, func(c context.Context, q transport.Request) (any, error) {
			return dashboardRequest(c, b, q)
		})
	}()
	defer func() {
		cancel()
		if e := <-stopped; e != nil {
			t.Error(e)
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(local.socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("socket did not appear")
		}
		time.Sleep(time.Millisecond)
	}
	dir, _ := os.Getwd()
	dir, _ = filepath.EvalSymlinks(dir)
	// Build a 65536-byte payload with 4-byte UTF-8 emojis straddling the 8192-byte summary boundary.
	prefix := strings.Repeat("a", 8190) + "🚀é🚀"
	fullText := prefix + strings.Repeat("b", 65536-len(prefix))
	if len(fullText) != 65536 || !utf8.ValidString(fullText) {
		t.Fatalf("bad test fixture len=%d valid=%v", len(fullText), utf8.ValidString(fullText))
	}
	delegateParams, err := json.Marshal(map[string]any{
		"team_title": "Socket 64KiB Test",
		"title":      "Long UTF8 Task",
		"agent":      "codex",
		"task":       "Short initial task",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.Handle(ctx, bus.Request{Method: "delegate", Directory: dir, Root: "sock-utf8", Params: delegateParams})
	if err != nil {
		t.Fatal(err)
	}
	teamID := res.(map[string]any)["team"].(string)
	c := dashboardClient{socket: local.socket, home: home}
	initialSnap, err := c.Watch(ctx, teamID, "", -1)
	if err != nil || len(initialSnap.Workers) == 0 {
		t.Fatalf("initial snap=%+v err=%v", initialSnap, err)
	}
	workerID := initialSnap.Workers[0].ID
	tagged, _ := json.Marshal(map[string]any{"to": workerID, "kind": "note", "text": "Scoped", "task": initialSnap.Tasks[0].ID})
	if _, err = b.Handle(ctx, bus.Request{Method: "send", Directory: dir, Root: "sock-utf8", Params: tagged}); err != nil {
		t.Fatal(err)
	}
	sendParams, err := json.Marshal(map[string]any{"to": workerID, "kind": "note", "text": fullText})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := b.Handle(ctx, bus.Request{Method: "send", Directory: dir, Root: "sock-utf8", Params: sendParams})
	if err != nil {
		t.Fatal(err)
	}
	msgID := sent.(map[string]any)["id"].(string)

	snap, err := c.Watch(ctx, teamID, "", -1)
	if err != nil {
		t.Fatal(err)
	}
	var found *board.ChatMessage
	for i := range snap.Chat {
		if snap.Chat[i].ID == msgID {
			found = &snap.Chat[i]
		}
	}
	if found == nil || !found.Truncated || !utf8.ValidString(found.Summary) || len(found.Summary) > 8192 || len(found.Summary) < 8190 {
		t.Fatalf("snapshot summary invalid across UTF-8 boundary (len=%d): %+v", len(found.Summary), found)
	}
	body, err := c.Preview(board.Document{Ref: msgID, Kind: "chat_message", Batch: teamID})
	if err != nil {
		t.Fatalf("Preview over socket failed: %v", err)
	}
	if body != fullText {
		t.Fatalf("Preview body len=%d, want 65536 exact match", len(body))
	}
	page, err := c.ChatPage(ctx, teamID, "", "", "", 1)
	if err != nil {
		t.Fatalf("ChatPage over socket failed: %v", err)
	}
	if len(page.Messages) != 1 || page.Messages[0].ID != msgID {
		t.Fatalf("unexpected ChatPage: %+v", page)
	}
	taskID := snap.Tasks[0].ID
	for _, method := range []string{dashboardSnapshot, dashboardWatch, dashboardChat} {
		params, _ := json.Marshal(map[string]any{"team": teamID, "task_id": taskID, "limit": 1, "version": 0})
		raw, err := transport.CallSnapshot(ctx, local.socket, transport.Request{Method: method, Params: params})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			TaskID   string `json:"task_id"`
			Chat     []board.ChatMessage
			Messages []board.ChatMessage
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		msgs := append(got.Chat, got.Messages...)
		if got.TaskID != taskID || len(msgs) == 0 {
			t.Fatalf("%s missing scope %s, got %q", method, taskID, got.TaskID)
		}
		for _, msg := range msgs {
			if msg.TaskID != taskID {
				t.Fatalf("%s leaked %s", method, msg.ID)
			}
		}
	}
}
