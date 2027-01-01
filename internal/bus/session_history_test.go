package bus

import (
	"slices"
	"testing"

	"github.com/tenfyzhong/agenta/internal/board"
)

func TestDashboardSessionInboxTracksActionableInvitations(t *testing.T) {
	root, _, _ := setup(t)
	sender := sessionClient(root, "Codex", "sender", t.TempDir())
	recipient := sessionClient(root, "Antigravity", "recipient", t.TempDir())
	peer := sessionClient(root, "Claude Code", "peer", t.TempDir())
	sender.call("session.register", nil)
	peer.call("session.register", nil)
	endpoint := recipient.call("session.register", nil)
	teamID := endpoint["team"].(string)

	assertInbox := func(want int) {
		t.Helper()
		list, err := root.b.ListDashboard(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(list, func(team board.Summary) bool { return team.ID == teamID })
		if i < 0 {
			t.Fatal("team with session history missing from Dashboard")
		}
		snapshot := dashboardSnapshot(t, root.b, teamID).Team
		for _, got := range []board.Summary{list[i], snapshot} {
			if got.SessionInbox != want || got.Active() != (want > 0) {
				t.Errorf("session inbox count = %d, active = %v, want count %d", got.SessionInbox, got.Active(), want)
			}
		}
	}

	to := obj{"to": endpoint["session"]}
	link := sender.call("session.connect", to)["link"]
	transfer := sender.call("team.transfer", to)["transfer"]
	live := peer.call("session.connect", to)["link"]
	assertInbox(3)

	if _, err := root.b.db.Exec("UPDATE session_links SET expires=0 WHERE id=?", link); err != nil {
		t.Fatal(err)
	}
	if _, err := root.b.db.Exec("UPDATE team_transfers SET expires=0 WHERE id=?", transfer); err != nil {
		t.Fatal(err)
	}
	assertInbox(1)

	// The caller can accept a known invitation before reading the notice.
	recipient.call("session.accept", obj{"link": live})
	assertInbox(0)
	if got := events(recipient.call("receive", nil)); len(got) != 0 {
		t.Fatalf("non-actionable invitations reached receive: %v", got)
	}
	peer.call("session.send", obj{"link": live, "text": "A new message"})
	assertInbox(1)
	recipient.take()
	assertInbox(0)
}

func TestSessionReregistrationPreservesEarlierTeamHistory(t *testing.T) {
	root, host, path := setup(t)
	sender := sessionClient(root, "Codex", "sender", t.TempDir())
	successor := sessionClient(root, "Antigravity", "successor", t.TempDir())
	peer := sessionClient(root, "Claude Code", "peer", t.TempDir())
	previous := sender.call("session.register", nil)
	target := successor.call("session.register", nil)
	receiver := peer.call("session.register", nil)
	peerTeam := receiver["team"].(string)
	link := sender.call("session.connect", obj{"to": receiver["session"]})["link"]
	peer.take()
	peer.call("session.accept", obj{"link": link})
	sender.take()
	sent := sender.call("session.send", obj{"link": link, "text": "From the earlier team"})
	messageID := sent["id"].(string)
	peer.take()
	transfer := sender.call("team.transfer", obj{"to": target["session"]})
	successor.call("team.claim", obj{"transfer": transfer["transfer"]})

	// Reopen with the revoked registration still stored under its original key.
	if err := root.b.Close(); err != nil {
		t.Fatal(err)
	}
	broker, err := Open(path, host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	sender.b, peer.b = broker, broker
	sender.r.SessionTitle = "Later team"
	current := sender.call("session.register", nil)
	if current["team"] == previous["team"] || current["session"] == previous["session"] {
		t.Errorf("the new team reused the earlier registration: previous %v, current %v", previous, current)
	}
	gotPeer := peer.call("read", obj{"ref": messageID})["peer_session"].(map[string]any)
	for _, field := range []string{"session", "team", "agent", "title", "directory"} {
		if gotPeer[field] != previous[field] {
			t.Errorf("historical peer %s = %v, want %v", field, gotPeer[field], previous[field])
		}
	}
	chat := dashboardSnapshot(t, broker, peerTeam).Chat
	i := slices.IndexFunc(chat, func(msg board.ChatMessage) bool { return msg.ID == messageID })
	if i < 0 || chat[i].SenderName != "sender" {
		t.Errorf("Dashboard lost original sender attribution: %+v", chat)
	}
	peer.bad("session.connect", obj{"to": previous["session"]})
	peer.bad("session.send", obj{"link": link, "text": "Retired connection"})
	peer.call("session.connect", obj{"to": current["session"]})
	sender.take()
}

func TestSessionReregistrationWithinSameTeamReusesEndpoint(t *testing.T) {
	root, _, _ := setup(t)
	a := sessionClient(root, "Codex", "sender", t.TempDir())
	b := sessionClient(root, "Antigravity", "recipient", t.TempDir())
	previous := a.call("session.register", nil)
	other := b.call("session.register", nil)
	link := a.call("session.connect", obj{"to": other["session"]})["link"]
	transfer := a.call("team.transfer", obj{"to": other["session"]})["transfer"]
	a.call("session.register", obj{"offline": true})
	if current := a.call("session.register", nil); current["session"] != previous["session"] || current["team"] != previous["team"] {
		t.Fatalf("same team did not reuse its previous endpoint: %+v", current)
	}
	b.bad("session.accept", obj{"link": link})
	b.bad("team.claim", obj{"transfer": transfer})
	newLink := a.call("session.connect", obj{"to": other["session"]})["link"]
	b.take()
	b.call("session.accept", obj{"link": newLink})
}
