package bus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const sessionSchema = `
 CREATE TABLE IF NOT EXISTS session_endpoints(
 id TEXT PRIMARY KEY,key TEXT NOT NULL UNIQUE,team TEXT NOT NULL,actor TEXT NOT NULL,
 agent TEXT NOT NULL,native_id TEXT NOT NULL,title TEXT NOT NULL,directory TEXT NOT NULL,
 listed_until INTEGER NOT NULL,enabled INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS session_links(
 id TEXT PRIMARY KEY,sender TEXT NOT NULL,recipient TEXT NOT NULL,
 state TEXT NOT NULL,expires INTEGER NOT NULL);
 CREATE UNIQUE INDEX IF NOT EXISTS active_session_links
 ON session_links(min(sender,recipient),max(sender,recipient))
 WHERE state IN ('pending','connected');
 CREATE TABLE IF NOT EXISTS session_mail(
 message TEXT PRIMARY KEY,link TEXT NOT NULL,sender TEXT NOT NULL,recipient TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS session_mail_link ON session_mail(link);
 CREATE TABLE IF NOT EXISTS team_transfers(
 id TEXT PRIMARY KEY,team TEXT NOT NULL,owner_key TEXT NOT NULL,recipient TEXT NOT NULL,
 state TEXT NOT NULL,expires INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS team_transfers_pending ON team_transfers(team,state);
`

// A pending invitation expires at the same boundary in inbox previews,
// history and acceptance checks, even if no daemon tick ran at the deadline.
const invitationExpired = "state='pending' AND expires<=unixepoch()"
const invitationState = "CASE WHEN " + invitationExpired + " THEN 'expired' ELSE state END"
const availableInvitations = ` AND CASE m.kind
 WHEN 'session.invited' THEN EXISTS (
  SELECT 1 FROM session_mail sm JOIN session_links sl ON sl.id=sm.link
  WHERE sm.message=m.id AND (` + invitationState + `)='pending')
 WHEN 'team.transfer_requested' THEN EXISTS (
  SELECT 1 FROM team_transfers tt WHERE tt.id=m.body AND (` + invitationState + `)='pending')
 ELSE true END`

const (
	sessionListingDefault = 3600
	sessionListingMax     = 86400
	sessionInviteDuration = 1800
)

type sessionEndpoint struct {
	ID, Key, Team, Actor   string
	Agent, NativeID, Title string
	Directory              string
	ListedUntil            int64
	Enabled                bool
}

func (e sessionEndpoint) info() object {
	return object{"session": e.ID, "team": e.Team, "agent": e.Agent, "title": e.Title,
		"directory": e.Directory, "listed_until": e.ListedUntil}
}

const readSession = `SELECT id,key,team,actor,agent,native_id,title,directory,listed_until,enabled
	FROM session_endpoints`

func scanSession(row interface{ Scan(...any) error }) (sessionEndpoint, error) {
	var e sessionEndpoint
	err := row.Scan(&e.ID, &e.Key, &e.Team, &e.Actor, &e.Agent, &e.NativeID, &e.Title, &e.Directory, &e.ListedUntil, &e.Enabled)
	return e, err
}

func (tx *transaction) session(id string) (sessionEndpoint, error) {
	return scanSession(tx.db.QueryRow(readSession+" WHERE id=?", id))
}

func (tx *transaction) sessionForCaller(r Request) (sessionEndpoint, error) {
	return tx.ownedSession(rootKey(r.Root, r.Directory))
}

func (tx *transaction) ownedSession(key string) (sessionEndpoint, error) {
	e, err := scanSession(tx.db.QueryRow(readSession+" WHERE key=? AND team=? AND enabled=1", key, tx.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return sessionEndpoint{}, errors.New("register this session before connecting")
	}
	return e, err
}

func (tx *transaction) sessions(r Request) (any, error) {
	if r.Token != "" || tx.me.Parent != "" || tx.mainConflict {
		return nil, errors.New("only the current primary session can manage collaboration sessions")
	}
	if r.Method != "team.transfer" && r.Team != "" && tx.ControlKey != "" {
		return nil, errors.New("use the session's own workspace and remove AGENTA_TEAM for this operation")
	}
	switch r.Method {
	case "session.register":
		return tx.registerSession(r)
	case "session.list":
		return tx.listSessions(r)
	case "session.connect":
		return tx.connectSession(r)
	case "session.accept", "session.disconnect", "session.send":
		return tx.useSessionLink(r)
	case "team.transfer":
		return tx.offerTeam(r)
	case "team.claim":
		return tx.claimTeam(r)
	default:
		return nil, errors.New("unknown session operation")
	}
}

func (tx *transaction) registerSession(r Request) (any, error) {
	var p struct {
		Offline   bool
		ListedFor int64 `json:"listed_for_seconds"`
	}
	if err := decode(r.Params, &p); err != nil {
		return nil, err
	}
	if p.ListedFor < 0 || p.ListedFor > sessionListingMax || p.Offline && p.ListedFor != 0 {
		return nil, errors.New("invalid session listing duration")
	}
	if p.ListedFor == 0 {
		p.ListedFor = sessionListingDefault
	}
	if strings.HasPrefix(r.Root, "rex:") || r.Root == "workspace" {
		return nil, errors.New("register from a named Agenta or native CLI session")
	}
	key := rootKey(r.Root, r.Directory)
	if p.Offline {
		if err := tx.revokeEndpoint(key, tx.ID); err != nil {
			return nil, err
		}
		tx.dirty = true
		return object{"status": "offline"}, nil
	}
	title := tx.SessionTitle
	if title == "" {
		title = tx.MainSession
	}
	// A transfer revokes the previous endpoint. Move its lookup key aside
	// when the former controller registers in a new team. Historical mail
	// still resolves by the original endpoint ID.
	if _, err := tx.db.Exec(`UPDATE session_endpoints SET key='retired:' || id
		WHERE key=? AND team<>? AND enabled=0`, key, tx.ID); err != nil {
		return nil, err
	}
	// Registration reuses the conversation and never starts a native process.
	e, err := scanSession(tx.db.QueryRow(`INSERT INTO session_endpoints VALUES(?,?,?,?,?,?,?,?,?,1)
		ON CONFLICT(key) DO UPDATE SET agent=excluded.agent,native_id=excluded.native_id,
		title=excluded.title,listed_until=excluded.listed_until,enabled=1
		WHERE session_endpoints.team=excluded.team AND session_endpoints.actor=excluded.actor
		RETURNING id,key,team,actor,agent,native_id,title,directory,listed_until,enabled`,
		id("ss"), key, tx.ID, tx.me.ID, tx.MainAgent, tx.MainSession, title, r.Directory, time.Now().Unix()+p.ListedFor))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("existing session registration belongs to another team")
	}
	if err != nil {
		return nil, err
	}
	tx.dirty = true
	info := e.info()
	info["cursor"] = 0
	info["watch_command"] = fmt.Sprintf("agenta wait --team %s --after 0", tx.ID)
	return info, nil
}

func (tx *transaction) listSessions(r Request) (any, error) {
	var p struct {
		After string
	}
	if err := decode(r.Params, &p); err != nil {
		return nil, err
	}
	rows, err := tx.db.Query(readSession+`
		WHERE id>? AND team!=? AND enabled=1 AND listed_until>unixepoch() ORDER BY id LIMIT 21`, p.After, tx.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []object{}
	var next string
	for rows.Next() {
		e, eErr := scanSession(rows)
		if eErr != nil {
			return nil, eErr
		}
		if len(out) == 20 {
			next = out[len(out)-1]["session"].(string)
			break
		}
		out = append(out, e.info())
	}
	return object{"sessions": out, "after": next}, rows.Err()
}

type sessionLink struct {
	ID, Sender, Recipient, State string
}

func (tx *transaction) availableSession(to string) (sessionEndpoint, error) {
	e, err := tx.session(to)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return sessionEndpoint{}, err
	}
	if !e.Enabled || e.ListedUntil <= time.Now().Unix() || e.Team == tx.ID {
		return sessionEndpoint{}, errors.New("choose a listed session in another team")
	}
	return e, nil
}

func (tx *transaction) connectSession(r Request) (any, error) {
	var p struct{ To string }
	if err := decode(r.Params, &p); err != nil {
		return nil, err
	}
	from, err := tx.sessionForCaller(r)
	if err != nil {
		return nil, err
	}
	target, err := tx.availableSession(p.To)
	if err != nil {
		return nil, err
	}
	if err := tx.setSessionLinksState("expired", "sl."+invitationExpired+" AND (sl.sender=? OR sl.recipient=?)", from.ID, from.ID); err != nil {
		return nil, err
	}
	link := id("sl")
	result, err := tx.db.Exec(`INSERT INTO session_links VALUES(?,?,?,'pending',unixepoch()+?) ON CONFLICT DO NOTHING`,
		link, from.ID, target.ID, sessionInviteDuration)
	if err != nil {
		return nil, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("a connection already exists between these sessions")
	}
	if _, err := tx.sendSessionMail(from.ID, target, link, message{Kind: "session.invited", Text: "Session connection requested."}); err != nil {
		return nil, err
	}
	return object{"link": link, "status": "pending"}, nil
}

type sessionLinkAction struct {
	Link, Text string
	Reply      string `json:"reply_to"`
}

func (tx *transaction) useSessionLink(r Request) (any, error) {
	var p sessionLinkAction
	if err := decode(r.Params, &p); err != nil {
		return nil, err
	}
	if r.Method != "session.send" && (p.Text != "" || p.Reply != "") {
		return nil, errors.New("only session.send accepts text or reply_to")
	}
	from, err := tx.sessionForCaller(r)
	if err != nil {
		return nil, err
	}
	return tx.actOnSessionLink(r.Method, from, p)
}

func (tx *transaction) dashboardSessionReply(ref, text string) (any, error) {
	if tx.me == nil || tx.me.Parent != "" {
		return nil, errors.New("only the team root may reply to a session")
	}
	owner, err := tx.teamOwnerKey()
	if err != nil {
		return nil, err
	}
	from, err := tx.ownedSession(owner)
	if err != nil {
		return nil, err
	}
	var link string
	if err := tx.db.QueryRow("SELECT link FROM session_mail WHERE message=? AND recipient=?", ref, from.ID).Scan(&link); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("unknown inbound session message")
		}
		return nil, err
	}
	return tx.actOnSessionLink("session.send", from, sessionLinkAction{Link: link, Reply: ref, Text: text})
}

func (tx *transaction) actOnSessionLink(method string, from sessionEndpoint, p sessionLinkAction) (any, error) {
	var l sessionLink
	err := tx.db.QueryRow("SELECT id,sender,recipient,"+invitationState+" FROM session_links WHERE id=?", p.Link).
		Scan(&l.ID, &l.Sender, &l.Recipient, &l.State)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if from.ID != l.Sender && from.ID != l.Recipient {
		return nil, errors.New("unknown session connection")
	}
	if l.State != "connected" && l.State != "pending" {
		return nil, errors.New("session connection expired or closed")
	}
	if method == "session.disconnect" {
		if err := tx.closeSessionLinks("sl.id=?", l.ID); err != nil {
			return nil, err
		}
		tx.dirty = true
		return object{"link": l.ID, "status": "closed"}, nil
	}
	to := l.Sender
	if from.ID == l.Sender {
		to = l.Recipient
	}
	target, err := tx.session(to)
	if err != nil {
		return nil, err
	}
	if !target.Enabled || target.Team == from.Team {
		return nil, errors.New("session connection is no longer available")
	}
	if method == "session.accept" {
		if from.ID != l.Recipient || l.State != "pending" {
			return nil, errors.New("only the invited session can accept a pending connection")
		}
		if _, err := tx.db.Exec("UPDATE session_links SET state='connected' WHERE id=?", l.ID); err != nil {
			return nil, err
		}
		if _, err := tx.sendSessionMail(from.ID, target, l.ID, message{Kind: "session.connected", Text: "Session connection accepted."}); err != nil {
			return nil, err
		}
		return object{"link": l.ID, "status": "connected"}, nil
	}
	if l.State != "connected" {
		return nil, errors.New("the session connection must be accepted before sending")
	}
	if strings.TrimSpace(p.Text) == "" || len(p.Text) > 65536 {
		return nil, errors.New("text must contain 1 to 65536 bytes")
	}
	m := message{Kind: "session.message", Text: p.Text}
	if p.Reply != "" {
		src, err := tx.message(p.Reply)
		if err != nil || src.To != tx.me.ID || src.From != to ||
			(src.Kind != "session.message" && src.Kind != "session.reply") {
			return nil, errors.New("invalid session reply target")
		}
		var originLink string
		if err := tx.db.QueryRow("SELECT link FROM session_mail WHERE message=?", src.ID).Scan(&originLink); err != nil {
			return nil, err
		}
		if originLink != l.ID || src.Depth >= 8 {
			return nil, errors.New("session reply is outside this connection or exceeded the reply limit")
		}
		m.Kind, m.Thread, m.Reply, m.Depth = "session.reply", src.Thread, src.ID, src.Depth+1
		if err := tx.setState(src.ID, "acknowledged"); err != nil {
			return nil, err
		}
	}
	msg, err := tx.sendSessionMail(from.ID, target, l.ID, m)
	if err != nil {
		return nil, err
	}
	localCopy, err := tx.emit(message{From: tx.me.ID, To: tx.me.ID, Kind: "session.sent",
		Text: p.Text, Thread: msg.Thread, Reply: p.Reply})
	if err != nil {
		return nil, err
	}
	if _, err := tx.db.Exec("INSERT INTO session_mail VALUES(?,?,?,?)", localCopy.ID, l.ID, from.ID, target.ID); err != nil {
		return nil, err
	}
	if err := tx.setState(localCopy.ID, "acknowledged"); err != nil {
		return nil, err
	}
	return object{"id": msg.ID, "local_ref": localCopy.ID, "thread": msg.Thread, "link": l.ID, "status": "queued"}, nil
}

func (tx *transaction) closeSessionLinks(where string, values ...any) error {
	return tx.setSessionLinksState("closed", where, values...)
}

func (tx *transaction) setSessionLinksState(state, where string, values ...any) error {
	if _, err := tx.db.Exec("UPDATE deliveries SET state='cancelled',changed=unixepoch() WHERE state IN ("+
		unreadStates+") AND seq IN (SELECT m.seq FROM messages m JOIN session_mail sm ON sm.message=m.id JOIN session_links sl ON sl.id=sm.link WHERE sl.state IN ('pending','connected') AND ("+where+"))", values...); err != nil {
		return err
	}
	_, err := tx.db.Exec("UPDATE session_links AS sl SET state=? WHERE state IN ('pending','connected') AND ("+where+")", append([]any{state}, values...)...)
	return err
}

func (tx *transaction) revokeEndpoint(key, team string) error {
	if err := tx.closeSessionLinks("sl.sender IN (SELECT id FROM session_endpoints WHERE key=? AND team=?) OR sl.recipient IN (SELECT id FROM session_endpoints WHERE key=? AND team=?)", key, team, key, team); err != nil {
		return err
	}
	if err := tx.revokeTransfers("(tt.owner_key=? AND tt.team=?) OR tt.recipient IN (SELECT id FROM session_endpoints WHERE key=? AND team=?)",
		key, team, key, team); err != nil {
		return err
	}
	_, err := tx.db.Exec("UPDATE session_endpoints SET enabled=0,listed_until=0 WHERE key=? AND team=?", key, team)
	return err
}

func (tx *transaction) sendSessionMail(from string, to sessionEndpoint, link string, m message) (message, error) {
	other := &transaction{db: tx.db}
	if err := other.loadTeam(to.Team); err != nil {
		return message{}, err
	}
	root := other.rootMember()
	if root == nil || root.ID != to.Actor {
		return message{}, errors.New("destination no longer owns its inbox")
	}
	m.From, m.To = from, to.Actor
	sent, err := other.emit(m)
	if err != nil {
		return message{}, err
	}
	if _, err := tx.db.Exec("INSERT INTO session_mail VALUES(?,?,?,?)", sent.ID, link, from, to.ID); err != nil {
		return message{}, err
	}
	if err := other.saveTeamState(); err != nil {
		return message{}, err
	}
	tx.dirty = true
	return sent, nil
}

func (tx *transaction) describeSessionMail(m *message) error {
	switch m.Kind {
	case "session.invited", "session.connected", "session.message", "session.reply", "session.sent":
		var peer string
		if err := tx.db.QueryRow(`SELECT sm.link, CASE WHEN ?='session.sent' THEN sm.recipient ELSE sm.sender END, `+
			invitationState+` FROM session_mail sm JOIN session_links sl ON sl.id=sm.link WHERE sm.message=?`, m.Kind, m.ID).
			Scan(&m.Link, &peer, &m.LinkState); err != nil {
			return err
		}
		endpoint, err := tx.session(peer)
		if err != nil {
			return err
		}
		m.PeerSession = endpoint.info()
	case "team.transfer_requested":
		m.Transfer = m.Text
		m.Text = "Team control transfer requested."
		if err := tx.db.QueryRow("SELECT team, "+invitationState+" FROM team_transfers WHERE id=?", m.Transfer).
			Scan(&m.TransferTeam, &m.TransferState); err != nil {
			return err
		}
	}
	return nil
}

func (b *Broker) resolveRootWatch(ctx context.Context, r Request) (rootWatch, error) {
	if r.Root == "" || r.Directory == "" || r.Token != "" {
		return rootWatch{}, errors.New("missing root session identity")
	}
	db, err := b.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return rootWatch{}, err
	}
	defer func() { _ = db.Rollback() }()
	key := rootKey(r.Root, r.Directory)
	teamID := r.Team
	if teamID == "" {
		err := db.QueryRow("SELECT team FROM identities WHERE key=?", key).Scan(&teamID)
		if errors.Is(err, sql.ErrNoRows) {
			return rootWatch{}, nil
		}
		if err != nil {
			return rootWatch{}, err
		}
	}
	tx := &transaction{db: db}
	if err := tx.loadTeam(teamID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return rootWatch{}, errors.New("unknown team")
		}
		return rootWatch{}, err
	}
	if err := tx.checkSelectedController(r); err != nil {
		return rootWatch{}, err
	}
	return tx.rootWatch(), nil
}

func (tx *transaction) checkSelectedController(r Request) error {
	if r.Root == "" || r.Directory == "" {
		return errors.New("this session does not control the selected team")
	}
	owner, err := tx.teamOwnerKey()
	if err != nil {
		return err
	}
	if owner != rootKey(r.Root, r.Directory) || r.receiveBinding != nil &&
		r.receiveBinding.teamID != "" && tx.rootWatch() != *r.receiveBinding {
		return errors.New("this session does not control the selected team")
	}
	if !tx.team.matchesMainIdentity(r) {
		return errors.New("selected team belongs to another native session")
	}
	return nil
}

func (tx *transaction) checkWaitController(req WaitRequest) error {
	return tx.checkSelectedController(Request{
		Root: req.Root, Directory: req.Directory, MainAgent: req.MainAgent, MainSession: req.MainSession,
	})
}

func (tx *transaction) teamOwnerKey() (string, error) {
	if tx.ControlKey != "" {
		return tx.ControlKey, nil
	}
	root := tx.rootMember()
	if root == nil {
		return "", errors.New("team has no root member")
	}
	var key string
	err := tx.db.QueryRow("SELECT key FROM identities WHERE team=? AND actor=?", tx.ID, root.ID).Scan(&key)
	return key, err
}

func (tx *transaction) revokeTransfers(where string, args ...any) error {
	if _, err := tx.db.Exec("UPDATE deliveries SET state='cancelled',changed=unixepoch() WHERE state IN ("+
		unreadStates+") AND seq IN (SELECT m.seq FROM messages m JOIN team_transfers tt ON tt.id=m.body WHERE m.kind='team.transfer_requested' AND tt.state='pending' AND ("+
		where+"))", args...); err != nil {
		return err
	}
	_, err := tx.db.Exec("UPDATE team_transfers AS tt SET state='revoked' WHERE state='pending' AND ("+where+")", args...)
	return err
}

func (tx *transaction) offerTeam(r Request) (any, error) {
	var p struct {
		To, Cancel string
	}
	if err := decode(r.Params, &p); err != nil {
		return nil, err
	}
	owner, err := tx.teamOwnerKey()
	if err != nil {
		return nil, err
	}
	if p.Cancel != "" {
		if p.To != "" {
			return nil, errors.New("choose a recipient or cancel a transfer")
		}
		var available int
		if err := tx.db.QueryRow("SELECT count(*) FROM team_transfers WHERE id=? AND team=? AND owner_key=? AND state='pending'",
			p.Cancel, tx.ID, owner).Scan(&available); err != nil {
			return nil, err
		}
		if available == 0 {
			return nil, errors.New("unknown pending team transfer")
		}
		if err := tx.revokeTransfers("tt.id=? AND tt.team=? AND tt.owner_key=?", p.Cancel, tx.ID, owner); err != nil {
			return nil, err
		}
		tx.dirty = true
		return object{"transfer": p.Cancel, "team": tx.ID, "status": "revoked"}, nil
	}
	to, err := tx.availableSession(p.To)
	if err != nil {
		return nil, err
	}
	if owner == to.Key {
		return nil, errors.New("this session already controls the team")
	}
	if err := tx.revokeTransfers("tt.team=?", tx.ID); err != nil {
		return nil, err
	}
	transfer := id("st")
	if _, err := tx.db.Exec("INSERT INTO team_transfers VALUES(?,?,?,?,'pending',unixepoch()+?)",
		transfer, tx.ID, owner, to.ID, sessionInviteDuration); err != nil {
		return nil, err
	}
	if _, err := tx.sendSessionMail(tx.me.ID, to, transfer, message{Kind: "team.transfer_requested", Text: transfer}); err != nil {
		return nil, err
	}
	return object{"team": tx.ID, "transfer": transfer, "status": "pending"}, nil
}

func (tx *transaction) clearTransferNotice(transfer string) error {
	_, err := tx.db.Exec("UPDATE deliveries SET state='acknowledged',changed=unixepoch() WHERE state IN ("+
		unreadStates+") AND seq IN (SELECT seq FROM messages WHERE kind='team.transfer_requested' AND team=? AND body=?)", tx.ID, transfer)
	return err
}

func (tx *transaction) claimTeam(r Request) (any, error) {
	var p struct{ Transfer string }
	if err := decode(r.Params, &p); err != nil {
		return nil, err
	}
	recipient, err := tx.sessionForCaller(r)
	if err != nil {
		return nil, fmt.Errorf("cannot claim a team transfer: %w", err)
	}
	var teamID, owner, target, state string
	err = tx.db.QueryRow("SELECT team,owner_key,recipient,"+invitationState+" FROM team_transfers WHERE id=?", p.Transfer).
		Scan(&teamID, &owner, &target, &state)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if recipient.ID != target || state != "pending" {
		return nil, errors.New("unknown or expired team transfer")
	}
	moved := &transaction{db: tx.db}
	if err := moved.loadTeam(teamID); err != nil {
		return nil, err
	}
	previous, err := moved.teamOwnerKey()
	if err != nil {
		return nil, err
	}
	if previous != owner {
		return nil, errors.New("team transfer authority changed")
	}
	if err := tx.clearTransferNotice(p.Transfer); err != nil {
		return nil, err
	}
	if _, err := tx.db.Exec("UPDATE team_transfers SET state='claimed' WHERE id=?", p.Transfer); err != nil {
		return nil, err
	}
	if err := moved.revokeEndpoint(previous, teamID); err != nil {
		return nil, err
	}
	if _, err := tx.db.Exec("DELETE FROM identities WHERE team=? AND key=?", teamID, previous); err != nil {
		return nil, err
	}
	oldAgent := moved.MainAgent
	moved.ControlKey = recipient.Key
	moved.ControlGeneration++
	moved.MainAgent, moved.MainSession, moved.SessionTitle = recipient.Agent, recipient.NativeID, recipient.Title
	moved.RootWakeSeq, moved.RootWakeAt, moved.RootWakeFailedSeq, moved.RootWakeFailures = 0, 0, 0, 0
	// Protect the old pane for launches already in flight. A future team
	// session can use the successor's pane after the original workers exit.
	if moved.RexSession == "" {
		moved.Anchor, moved.OriginBlock = r.Anchor, r.Anchor
	}
	now := time.Now().Unix()
	if err := moved.dashboardEvent(now, "", moved.rootMember().ID, "team.transferred", fmt.Sprintf("%s → %s", oldAgent, recipient.Agent)); err != nil {
		return nil, err
	}
	if err := moved.saveTeamState(); err != nil {
		return nil, err
	}
	tx.dirty = true
	return object{"team": teamID, "status": "claimed", "directory": moved.Root, "cursor": 0,
		"watch_command": fmt.Sprintf("agenta wait --team %s --after 0", teamID),
		"next":          fmt.Sprintf("Use AGENTA_TEAM=%s for commands that control the transferred team.", teamID)}, nil
}

func init() {
	for key, description := range map[string]string{
		"session.register":   "List this existing native or named session for local collaboration. Use offline to withdraw invitations and close connections.",
		"session.list":       "Discover opted-in sessions in other workspaces or teams.",
		"session.connect":    "Ask an existing listed session to exchange messages.",
		"session.accept":     "Accept a connection invitation in the invited session.",
		"session.disconnect": "Close a session connection and withdraw unread messages.",
		"session.send":       "Send or reply to a message on an accepted session connection. Read it in the recipient's inbox.",
		"team.transfer":      "Invite a listed session to assume control of this team.",
		"team.claim":         "Claim the team transfer addressed to this session. Set AGENTA_TEAM to select the team's workspace and inbox.",
	} {
		helpTopics[key] = helpTopic{summary: description}
	}
	for key, example := range map[string]string{
		"session.register":   `{"listed_for_seconds":3600}`,
		"session.list":       `{}`,
		"session.connect":    `{"to":"ss..."}`,
		"session.accept":     `{"link":"sl..."}`,
		"session.disconnect": `{"link":"sl..."}`,
		"session.send":       `{"link":"sl...","text":"The interface is ready."}`,
		"team.transfer":      `{"to":"ss..."}`,
		"team.claim":         `{"transfer":"st..."}`,
	} {
		topic := helpTopics[key]
		topic.example = json.RawMessage(example)
		helpTopics[key] = topic
	}
	for key, fields := range map[string]map[string]string{
		"session.register":   {"listed_for_seconds": "Time in discovery. Defaults to 3600 seconds and is capped at 86400.", "offline": "Stop listing this session, withdraw invitations and close its connections."},
		"session.list":       {"after": "Cursor from the previous page."},
		"session.connect":    {"to": "Identifier of the listed peer session."},
		"session.accept":     {"link": "Pending link from the invitation in receive."},
		"session.disconnect": {"link": "Open or pending connection to close."},
		"session.send":       {"link": "Accepted connection ID.", "text": "Message text up to 65536 bytes.", "reply_to": "Received session message ID. Omit to start a thread."},
		"team.transfer":      {"to": "Identifier of the listed successor session.", "cancel": "Pending transfer ID to revoke. Use instead of to."},
		"team.claim":         {"transfer": "Pending transfer ID from your inbox."},
	} {
		topic := helpTopics[key]
		topic.fields = fields
		helpTopics[key] = topic
	}
}
