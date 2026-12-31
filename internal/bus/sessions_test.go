package bus

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func sessionClient(r client, agent, name, dir string) client {
	r.r = Request{Root: "thread:" + name, Directory: dir, MainAgent: agent, MainSession: name, SessionTitle: name}
	return r
}

func TestSessionsConnectAcrossWorkspaces(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "codex-thread", t.TempDir())
	b := sessionClient(r, "Antigravity", "agy-thread", t.TempDir())
	c := sessionClient(r, "Claude Code", "claude-thread", t.TempDir())
	if got := a.call("session.list", nil)["sessions"].([]any); len(got) != 0 {
		t.Fatalf("unregistered sessions were listed: %v", got)
	}
	own := a.call("session.register", nil)["session"]
	other := b.call("session.register", nil)["session"]
	c.call("session.register", nil)
	list := a.call("session.list", nil)["sessions"].([]any)
	if len(list) != 2 {
		t.Fatalf("expected both opted-in peers: %v", list)
	}
	invited := a.call("session.connect", obj{"to": other})
	link := invited["link"]
	if m := b.take(); m["type"] != "session.invited" || m["link"] != link || m["from"] != own {
		t.Fatalf("invalid invitation: %v", m)
	}
	for _, caller := range []client{a, c} {
		caller.bad("session.accept", obj{"link": link})
		caller.bad("session.send", obj{"link": link, "text": "before consent"})
	}
	b.call("session.accept", obj{"link": link})
	if m := a.take(); m["type"] != "session.connected" || m["link"] != link {
		t.Fatalf("connection notice: %v", m)
	}
	sent := a.call("session.send", obj{"link": link, "text": "Which API contract is ready?"})
	c.bad("session.send", obj{"link": link, "text": "third party"})
	c.bad("read", obj{"ref": sent["id"]})
	if m := b.take(); m["id"] != sent["id"] || m["type"] != "session.message" || m["link"] != link {
		t.Fatalf("external delivery: %v", m)
	}
	b.call("session.send", obj{"link": link, "reply_to": sent["id"], "text": "Use the v2 endpoint."})
	if m := a.take(); m["reply_to"] != sent["id"] || m["thread"] != sent["thread"] || m["type"] != "session.reply" {
		t.Fatalf("reply did not preserve thread: %v", m)
	}
	a.call("session.disconnect", obj{"link": link})
	for _, caller := range []client{a, b, c} {
		caller.bad("session.send", obj{"link": link, "text": "after revocation"})
	}
}

func TestTeamTransferPreservesAssignmentAndFencesFormerController(t *testing.T) {
	r, h, _ := setup(t)
	a := sessionClient(r, "Codex", "original", t.TempDir())
	b := sessionClient(r, "Antigravity", "successor", t.TempDir())
	c := sessionClient(r, "Claude Code", "outsider", t.TempDir())
	peer := b.call("session.register", nil)["session"]
	c.call("session.register", nil)
	job := a.call("delegate", obj{"agent": "pi", "task": "Finish a read task"})
	a.tick()
	w := a.worker(h.launches[0])
	delivery := w.take()["id"]
	invite := a.call("team.transfer", obj{"to": peer})
	transfer := invite["transfer"]
	team := invite["team"].(string)
	if team != job["team"] {
		t.Fatalf("wrong team in transfer: %v", invite)
	}
	for _, caller := range []client{a, c, w} {
		caller.bad("team.claim", obj{"transfer": transfer})
	}
	w.call("complete", obj{"delivery": delivery, "summary": "done during handoff"})
	grant := b.call("team.claim", obj{"transfer": transfer})
	if grant["team"] != team {
		t.Fatalf("wrong team claimed: %v", grant)
	}
	b.bad("team.claim", obj{"transfer": transfer})
	b.r.Team = team
	if m := b.take(); m["type"] != "task.result" || m["task"] != job["task"] {
		t.Fatalf("new controller did not receive existing result: %v", m)
	}
	if got := b.call("read", obj{"ref": job["task"]}); got["state"] != "done" {
		t.Fatalf("task state was lost during transfer: %v", got)
	}
	if v := b.call("read", obj{"ref": "team"}); v["main_agent"] != "Antigravity" || v["directory"] != a.r.Directory {
		t.Fatalf("team did not keep original workspace with new controller: %v", v)
	}
	a.r.Team = team
	c.r.Team = team
	for _, caller := range []client{a, c} {
		caller.bad("read", obj{"ref": job["task"]})
		caller.bad("receive", nil)
		caller.bad("cancel", obj{"task": job["task"]})
	}
	b.r.Team = ""
	b.bad("read", obj{"ref": job["task"]})
}

func TestSessionGrantsRejectStaleRequests(t *testing.T) {
	for _, subject := range []string{"sender-offline", "recipient-offline", "invite-expired", "replacement-invite", "cancelled"} {
		t.Run(subject, func(t *testing.T) {
			r, _, _ := setup(t)
			a := sessionClient(r, "Codex", "sender", t.TempDir())
			b := sessionClient(r, "Antigravity", "recipient", t.TempDir())
			from := a.call("session.register", nil)["session"]
			to := b.call("session.register", nil)["session"]
			offer := a.call("team.transfer", obj{"to": to})["transfer"]
			switch subject {
			case "sender-offline":
				a.call("session.register", obj{"offline": true})
			case "recipient-offline":
				b.call("session.register", obj{"offline": true})
			case "invite-expired":
				if _, err := r.b.db.Exec("UPDATE team_transfers SET expires=0 WHERE id=?", offer); err != nil {
					t.Fatal(err)
				}
			case "replacement-invite":
				a.call("team.transfer", obj{"to": to})
			case "cancelled":
				c := sessionClient(r, "Claude Code", "outsider", t.TempDir())
				c.bad("team.transfer", obj{"cancel": offer})
				a.call("team.transfer", obj{"cancel": offer})
			}
			if _, err := b.run("team.claim", obj{"transfer": offer}); err == nil || !strings.Contains(err.Error(), "transfer") {
				t.Fatalf("invalid invitation result: %v", err)
			}
			if from == to {
				t.Fatal("sessions share identity")
			}
		})
	}
}

func TestTransferredWaitRequiresCurrentController(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "sender", t.TempDir())
	b := sessionClient(r, "Antigravity", "recipient", t.TempDir())
	to := b.call("session.register", nil)["session"]
	invite := a.call("team.transfer", obj{"to": to})
	b.call("team.claim", obj{"transfer": invite["transfer"]})
	request := WaitRequest{Team: invite["team"].(string), Root: a.r.Root, Directory: a.r.Directory}
	if _, err := r.b.WaitEvents(context.Background(), request); err == nil {
		t.Fatal("prior owner can consume transferred team wait")
	}
	request.Root, request.Directory = b.r.Root, b.r.Directory
	if _, err := r.b.WaitEvents(context.Background(), request); err != nil {
		t.Fatal(err)
	}
}

func TestTeamClaimIsAtomicAndRetainsNoPreviousReceiptAuthority(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "original", t.TempDir())
	b := sessionClient(r, "Antigravity", "successor", t.TempDir())
	target := b.call("session.register", nil)["session"]
	sharedID := "root-request-id"
	a.r.RequestID = sharedID
	offer := a.call("team.transfer", obj{"to": target})
	a.r.RequestID = ""
	var wg sync.WaitGroup
	claims := make(chan error, 4)
	for range cap(claims) {
		wg.Go(func() {
			_, err := b.run("team.claim", obj{"transfer": offer["transfer"]})
			claims <- err
		})
	}
	wg.Wait()
	close(claims)
	count := 0
	for err := range claims {
		if err == nil {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected one successful claim, got %d", count)
	}
	b.r.Team = offer["team"].(string)
	b.r.RequestID = sharedID
	// Another root originally used the same request ID on this exact actor.
	// The new generation must neither replay that receipt nor conflict.
	b.call("delegate", obj{"agent": "pi", "task": "Fresh work after transfer"})
}

func TestSessionReconnectRejectsPreviousLinkReplies(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "sender", t.TempDir())
	b := sessionClient(r, "Antigravity", "recipient", t.TempDir())
	a.call("session.register", nil)
	target := b.call("session.register", nil)["session"]
	connect := func() any {
		link := a.call("session.connect", obj{"to": target})["link"]
		b.take()
		b.call("session.accept", obj{"link": link})
		a.take()
		return link
	}
	first := connect()
	dialog := a.call("session.send", obj{"link": first, "text": "Which version?"})
	b.take()
	a.call("session.disconnect", obj{"link": first})
	second := connect()
	b.bad("session.send", obj{"link": second, "reply_to": dialog["id"], "text": "Late on new link"})
	b.bad("session.send", obj{"link": first, "reply_to": dialog["id"], "text": "Late on old link"})
	b.call("session.send", obj{"link": second, "text": "New thread"})
	a.take()
}

func TestTransferInterruptsFormerControllersWaitingForEvents(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "original", t.TempDir())
	b := sessionClient(r, "Antigravity", "successor", t.TempDir())
	target := b.call("session.register", nil)["session"]
	offer := a.call("team.transfer", obj{"to": target})
	team := offer["team"].(string)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	blocked := make(chan error, 1)
	go func() {
		_, err := r.b.WaitEvents(ctx, WaitRequest{Team: team, Root: a.r.Root, Directory: a.r.Directory, Wait: 2 * time.Second})
		blocked <- err
	}()
	for {
		if active, _ := r.b.watcherRemaining(rootWatch{teamID: team}); active {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("old controller never entered wait")
		case <-time.After(time.Millisecond):
		}
	}
	b.call("team.claim", obj{"transfer": offer["transfer"]})
	select {
	case err := <-blocked:
		if err == nil || !strings.Contains(err.Error(), "does not control") {
			t.Fatalf("former controller kept waiting: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("transfer did not interrupt the former controller")
	}
}

func TestTransferInterruptsFormerControllersImplicitReceive(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "original", t.TempDir())
	b := sessionClient(r, "Antigravity", "successor", t.TempDir())
	offer := a.call("team.transfer", obj{"to": b.call("session.register", nil)["session"]})
	team := offer["team"].(string)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	blocked := make(chan error, 1)
	go func() {
		request := a.r
		request.Method, request.Params = "receive", json.RawMessage(`{"wait_ms":30000}`)
		_, err := r.b.Handle(ctx, request)
		blocked <- err
	}()
	for {
		if active, _ := r.b.watcherRemaining(rootWatch{teamID: team}); active {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("former controller never registered a blocking receive")
		case <-time.After(time.Millisecond):
		}
	}
	b.call("team.claim", obj{"transfer": offer["transfer"]})
	select {
	case err := <-blocked:
		if err == nil || !strings.Contains(err.Error(), "does not control") {
			t.Fatalf("former controller kept its implicit receive: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the transfer left the old implicit receive registered")
	}
	if got := r.b.lookupRootTeam(t.Context(), a.r.Root, a.r.Directory); got != "" {
		t.Fatalf("old request allocated a new team: %s", got)
	}
	if active, _ := r.b.watcherRemaining(rootWatch{teamID: team}); active {
		t.Fatal("old request still suppresses wake delivery")
	}
}

func TestTransferWaitRejectsMismatchedNamedNativeSession(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "original", t.TempDir())
	b := sessionClient(r, "Antigravity", "successor", t.TempDir())
	b.r.Root = "session:shared"
	offer := a.call("team.transfer", obj{"to": b.call("session.register", nil)["session"]})
	b.call("team.claim", obj{"transfer": offer["transfer"]})
	for _, origin := range []struct{ agent, session string }{
		{"Codex", b.r.MainSession},
		{b.r.MainAgent, "another-native-id"},
	} {
		request := WaitRequest{Team: offer["team"].(string), Root: b.r.Root, Directory: b.r.Directory,
			MainAgent: origin.agent, MainSession: origin.session}
		if _, err := r.b.WaitEvents(t.Context(), request); err == nil || !strings.Contains(err.Error(), "another native session") {
			t.Fatalf("mismatched native identity could preview the inbox: %v", err)
		}
	}
}

func TestExpiredInvitationsDoNotReachInbox(t *testing.T) {
	r, _, _ := setup(t)
	a := sessionClient(r, "Codex", "sender", t.TempDir())
	b := sessionClient(r, "Antigravity", "recipient", t.TempDir())
	a.call("session.register", nil)
	endpoint := b.call("session.register", nil)
	link := a.call("session.connect", obj{"to": endpoint["session"]})["link"]
	transfer := a.call("team.transfer", obj{"to": endpoint["session"]})["transfer"]
	var linkMessage, transferMessage string
	if err := r.b.db.QueryRow("SELECT message FROM session_mail WHERE link=?", link).Scan(&linkMessage); err != nil {
		t.Fatal(err)
	}
	if err := r.b.db.QueryRow("SELECT message FROM session_mail WHERE link=?", transfer).Scan(&transferMessage); err != nil {
		t.Fatal(err)
	}
	for table, id := range map[string]any{"session_links": link, "team_transfers": transfer} {
		if _, err := r.b.db.Exec("UPDATE "+table+" SET expires=0 WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
	}
	wait, err := r.b.WaitEvents(t.Context(), b.waitFor(endpoint["team"].(string)))
	if err != nil || len(wait.Events) != 0 {
		t.Fatalf("expired invitations appeared in wait: events=%v, err=%v", wait.Events, err)
	}
	if got := events(b.call("receive", nil)); len(got) != 0 {
		t.Fatalf("expired invitations appeared in receive: %v", got)
	}
	b.bad("session.accept", obj{"link": link})
	b.bad("team.claim", obj{"transfer": transfer})
	if got := b.call("read", obj{"ref": linkMessage})["link_state"]; got != "expired" {
		t.Fatalf("expected expired session link state in history, got %v", got)
	}
	if got := b.call("read", obj{"ref": transferMessage})["transfer_state"]; got != "expired" {
		t.Fatalf("expected expired transfer state in history, got %v", got)
	}
	a.call("session.connect", obj{"to": endpoint["session"]})
	if got := b.call("read", obj{"ref": linkMessage})["state"]; got != "cancelled" {
		t.Fatalf("replacing an expired link left its old delivery %v", got)
	}
}

func TestRootWakeAfterTransferIgnoresSupersededWatchers(t *testing.T) {
	for _, stage := range []string{"active", "grace"} {
		t.Run(stage, func(t *testing.T) {
			a, host := setupRootWake(t, "Codex", "019a4444-4444-7444-8444-444444444444")
			b := sessionClient(a, "Codex", "019a6666-6666-7666-8666-666666666666", t.TempDir())
			endpoint := b.call("session.register", nil)
			job := a.call("delegate", obj{"agent": "agy", "title": "Verify checkout", "task": "Read files"})
			a.tick()
			w := a.worker(host.launches[0])
			w.take()
			oldWatch := a.b.watchRoot(rootWatch{teamID: job["team"].(string)})
			if stage == "grace" {
				oldWatch(true)
			} else {
				defer oldWatch(false)
			}
			offer := a.call("team.transfer", obj{"to": endpoint["session"]})
			b.call("team.claim", obj{"transfer": offer["transfer"]})
			w.call("complete", obj{"summary": "Reviewed"})
			a.tick()
			wakes := host.wakes()
			if len(wakes) != 1 || wakes[0].session != b.r.MainSession ||
				!strings.Contains(wakes[0].prompt, "AGENTA_TEAM="+job["team"].(string)) {
				t.Fatalf("new controller was not woken while the old watch was %s: %+v", stage, wakes)
			}
		})
	}
}
