package main

import (
	"os"
	"path/filepath"
	"slices"
)

func testE2ESessions(a *e2eClient) {
	a.env = append(slices.Clone(a.env), "AGENTA_MAIN_AGENT=codex", "AGENTA_MAIN_SESSION=18eefbf4-715c-471b-b642-ef18d372aa4a")
	b := *a
	b.dir = filepath.Join(a.root, "peer-project")
	if err := os.Mkdir(b.dir, 0700); err != nil {
		a.t.Fatal(err)
	}
	b.env = append(slices.Clone(b.env), "AGENTA_SESSION=peer", "AGENTA_MAIN_AGENT=agy", "AGENTA_MAIN_SESSION=19eefbf4-715c-471b-b642-ef18d372aa4b")
	a.git("init", "--template=", "-b", "main")
	b.git("init", "--template=", "-b", "main")
	from := a.call("session.register", fields{})
	to := b.call("session.register", fields{})
	peers := a.call("session.list", fields{})["sessions"].([]any)
	if len(peers) != 1 {
		a.t.Fatalf("discover opted-in peer: %v", peers)
	}
	a.check(peers[0].(fields), fields{"session": to["session"], "agent": "Antigravity", "directory": b.dir})
	link := a.call("session.connect", fields{"to": to["session"]})["link"]
	if output, err := a.command("wait", "--team", to["team"].(string), "--timeout", "0s"); err == nil {
		a.t.Fatalf("another registered session could preview the invitation: %s", output)
	}
	b.check(b.take("session.invited", nil), fields{"link": link, "from": from["session"]})
	b.call("session.accept", fields{"link": link})
	a.check(a.take("session.connected", nil), fields{"link": link})
	out := a.call("session.send", fields{"link": link, "text": "What is the interface in your checkout?"})
	delivery := b.take("session.message", nil)
	b.check(delivery, fields{"text": "What is the interface in your checkout?", "link": link, "id": out["id"]})
	b.call("session.send", fields{"link": link, "text": "Use CheckoutV2.", "reply_to": delivery["id"]})
	a.check(a.take("session.reply", nil), fields{"text": "Use CheckoutV2.", "thread": out["thread"]})
	a.check(a.read(out["local_ref"]), fields{"text": "What is the interface in your checkout?"})
	b.call("session.disconnect", fields{"link": link})

	offer := a.call("team.transfer", fields{"to": to["session"]})
	b.check(b.take("team.transfer_requested", nil), fields{"transfer": offer["transfer"], "transfer_team": offer["team"]})
	b.check(b.call("team.claim", fields{"transfer": offer["transfer"]}), fields{"team": offer["team"], "directory": a.dir})
	selector := "AGENTA_TEAM=" + offer["team"].(string)
	a.env = append(a.env, selector)
	b.env = append(b.env, selector)
	a.reject("read", fields{"ref": "team"}, "does not control")
	b.check(b.read("team"), fields{"team": offer["team"], "directory": a.dir, "main_agent": "Antigravity"})
	if output, err := a.command("wait", "--team", offer["team"].(string), "--timeout", "0s"); err == nil {
		a.t.Fatalf("former controller received team wait output: %s", output)
	}
	job := b.delegate("pi")
	w := a.launch("pi")
	if w.dir != a.dir {
		a.t.Fatalf("transferred read task ran in %q instead of original repository %q", w.dir, a.dir)
	}
	w.take("task.assign", job["task"])
	w.complete("verified the original repository")
	b.check(b.take("task.result", job["task"]), fields{"text": "verified the original repository"})
}
