package bus

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tenfyzhong/agenta/internal/origin"
	"github.com/tenfyzhong/agenta/internal/workspace"
)

type message struct {
	Gate             *verificationGate   `json:"verification_gate,omitempty"`
	BranchReview     string              `json:"branch_review,omitempty"`
	ReviewerKey      string              `json:"reviewer_key,omitempty"`
	ReviewFindings   map[string]string   `json:"review_findings,omitempty"`
	ReplyRef         string              `json:"reply_ref,omitempty"`
	ReplyText        string              `json:"reply_preview,omitempty"`
	ReviewRound      int                 `json:"review_round,omitempty"`
	ReviewBase       string              `json:"review_base,omitempty"`
	ReviewCommit     string              `json:"review_commit,omitempty"`
	PreviousCommit   string              `json:"previous_commit,omitempty"`
	Discussion       *discussionDelivery `json:"discussion,omitempty"`
	CandidateDir     string              `json:"candidate_dir,omitempty"`
	Feedback         string              `json:"feedback_ref,omitempty"`
	ReviewOf         string              `json:"review_of,omitempty"`
	Verdict          string              `json:"verdict,omitempty"`
	Batch            string              `json:"batch,omitempty"`
	Assignment       *document           `json:"assignment,omitempty"`
	References       map[string]string   `json:"references,omitempty"`
	Required         []document          `json:"required,omitempty"`
	ResultPath       string              `json:"result_path,omitempty"`
	Role             string              `json:"role,omitempty"`
	RoleInstructions string              `json:"role_instructions,omitempty"`
	AppliedCommit    string              `json:"applied_commit,omitempty"`
	IntegrationBatch string              `json:"integration_batch,omitempty"`
	Conflict         *workspace.Conflict `json:"conflict,omitempty"`

	TaskState        string    `json:"task_state,omitempty"`
	IntegrationHead  string    `json:"integration_head,omitempty"`
	Title            string    `json:"title,omitempty"`
	Cursor           int64     `json:"cursor,omitempty"`
	Mode             string    `json:"mode,omitempty"`
	Seq              int64     `json:"seq"`
	ID               string    `json:"id"`
	From             string    `json:"from"`
	To               string    `json:"to"`
	Thread           string    `json:"thread"`
	Reply            string    `json:"reply_to,omitempty"`
	Link             string    `json:"link,omitempty"`
	LinkState        string    `json:"link_state,omitempty"`
	Transfer         string    `json:"transfer,omitempty"`
	TransferTeam     string    `json:"transfer_team,omitempty"`
	TransferState    string    `json:"transfer_state,omitempty"`
	PeerSession      object    `json:"peer_session,omitempty"`
	Task             string    `json:"task,omitempty"`
	Execution        string    `json:"execution,omitempty"`
	Kind             string    `json:"type"`
	Text             string    `json:"text"`
	Depth            int       `json:"-"`
	Created          int64     `json:"created"`
	State            string    `json:"state"`
	Context          []version `json:"context,omitempty"`
	InputRevision    *int      `json:"input_revision,omitempty"`
	Ref              string    `json:"ref,omitempty"`
	PlanRef          string    `json:"plan_ref,omitempty"`
	PlanVersion      int       `json:"plan_version,omitempty"`
	PlanReadRequired bool      `json:"plan_read_required,omitempty"`
}

const selectMsg = `SELECT m.seq,m.id,m.sender,m.recipient,m.thread,m.reply,m.task,m.execution,m.kind,m.body,m.depth,m.created,d.state FROM messages m JOIN deliveries d USING(seq) WHERE m.team=? `

func scan(row interface{ Scan(...any) error }) (message, error) {
	var m message
	err := row.Scan(&m.Seq, &m.ID, &m.From, &m.To, &m.Thread, &m.Reply, &m.Task, &m.Execution, &m.Kind, &m.Text, &m.Depth, &m.Created, &m.State)
	return m, err
}
func (tx *transaction) message(mid string) (message, error) {
	return scan(tx.db.QueryRow(selectMsg+"AND m.id=?", tx.ID, mid))
}
func (tx *transaction) queuedAssignment(a *member, j *task) (bool, error) {
	m, err := tx.message(j.Message)
	return m.State == "queued" && m.Kind == "task.assign" && m.To == a.ID &&
		m.Task == j.ID && m.Execution == j.Execution, err
}

func (tx *transaction) emit(m message) (message, error) {
	recipient := tx.member(m.To)
	if recipient == nil {
		return m, errors.New("unknown recipient")
	}
	recipient.ExitAfter = 0
	if m.Thread == "" {
		m.Thread = id("th")
	}
	if m.ID == "" {
		m.ID = id("m")
	}
	m.State = "queued"
	tx.dirty = true
	res, err := tx.db.Exec(`INSERT INTO messages(id,team,sender,recipient,thread,reply,task,execution,kind,body,depth,created) VALUES(?,?,?,?,?,?,?,?,?,?,?,unixepoch())`, m.ID, tx.ID, m.From, m.To, m.Thread, m.Reply, m.Task, m.Execution, m.Kind, m.Text, m.Depth)
	if err != nil {
		return m, err
	}
	m.Seq, err = res.LastInsertId()
	if err != nil {
		return m, err
	}
	if _, err = tx.db.Exec("INSERT INTO deliveries VALUES(?,?,?,unixepoch())", m.Seq, m.To, m.State); err != nil {
		return m, err
	}
	return m, tx.dashboardMessageEvent(m)
}
func (tx *transaction) setState(mid, state string) error {
	tx.dirty = true
	_, err := tx.db.Exec("UPDATE deliveries SET state=?,changed=unixepoch() WHERE seq=(SELECT seq FROM messages WHERE team=? AND id=?)", state, tx.ID, mid)
	return err
}

// cancelUnread withdraws a delivery only if it has not already been received
// and acknowledged by its recipient. Preserving acknowledged deliveries keeps
// real conversation history intact across block/fail, plan.apply, and cancel.
func (tx *transaction) cancelUnread(mid string) error {
	if mid == "" {
		return nil
	}
	res, err := tx.db.Exec("UPDATE deliveries SET state='cancelled',changed=unixepoch() WHERE state IN ("+unreadStates+") AND seq=(SELECT seq FROM messages WHERE team=? AND id=?)", tx.ID, mid)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		tx.dirty = true
	}
	return nil
}

// Only withdraw notices still in the recipient's queue. Keep the thread and
// any delivery already offered to an interactive turn intact.
func (tx *transaction) updateQueuedNotice(j *task, actor, kind, body, state string) error {
	q := `UPDATE deliveries SET state=?,changed=unixepoch()
		WHERE actor=? AND state='queued' AND seq IN (SELECT seq FROM messages
		WHERE team=? AND task=? AND execution=? AND kind=?`
	args := []any{state, actor, tx.ID, j.ID, j.Execution, kind}
	if body != "" {
		q += " AND body=?"
		args = append(args, body)
	}
	res, err := tx.db.Exec(q+")", args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	tx.dirty = tx.dirty || n > 0
	return err
}

func (tx *transaction) setResultNotice(j *task, kind, state string) error {
	if j.Result.Ref == "" {
		return nil
	}
	return tx.updateQueuedNotice(j, j.Owner, kind, j.Result.Ref, state)
}

func (tx *transaction) retireResultNotices(j *task) error {
	if err := tx.setResultNotice(j, "task.review", "cancelled"); err != nil {
		return err
	}
	return tx.setResultNotice(j, "task.result", "cancelled")
}

func (tx *transaction) retireFailureNotices(j *task) error {
	if err := tx.updateQueuedNotice(j, j.Owner, "task.blocked", "", "cancelled"); err != nil {
		return err
	}
	if err := tx.updateQueuedNotice(j, j.Owner, "task.failed", "", "cancelled"); err != nil {
		return err
	}
	if j.Discussion != "" {
		return tx.updateQueuedNotice(j, j.Owner, "discussion.blocked", "", "cancelled")
	}
	return nil
}

func (m message) replyKind() string {
	if m.Kind == "decision.request" {
		return "decision.response"
	}
	return "message.reply"
}

type outgoing struct {
	To, Text, Task, Kind string
	Reply                string `json:"reply_to"`
	Pause                *questionPause
}

func (tx *transaction) send(raw json.RawMessage, activeWaits ...map[string]string) (any, error) {
	var p outgoing
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.Text) == "" || len(p.Text) > 65536 {
		return nil, errors.New("text must contain 1 to 65536 bytes")
	}
	m := message{From: tx.me.ID, To: p.To, Task: p.Task, Text: p.Text}
	if p.Reply != "" {
		src, e := tx.message(p.Reply)
		if e != nil || src.To != tx.me.ID || (!strings.HasPrefix(src.Kind, "message.") && src.Kind != "decision.request") {
			return nil, errors.New("invalid reply target")
		}
		if p.To != "" && p.To != src.From {
			return nil, errors.New("recipient does not match the original sender")
		}
		if src.Depth >= 8 {
			return nil, errors.New("reply limit reached. Request a parent decision")
		}
		m.Kind = src.replyKind()
		m.Thread = src.Thread
		m.To = src.From
		m.Task = src.Task
		m.Execution = src.Execution
		m.Reply = src.ID
		m.Depth = src.Depth + 1
		if tx.me.Current == p.Reply {
			tx.me.releaseDelivery()
		}
		if src.State != "cancelled" {
			if err := tx.setState(src.ID, "acknowledged"); err != nil {
				return nil, err
			}
		}
	} else {
		switch p.Kind {
		case "", "question":
			m.Kind = "message.question"
		case "note":
			m.Kind = "message.send"
		case "decision":
			m.Kind = "decision.request"
			m.To = tx.me.Parent
		default:
			return nil, errors.New("kind must be question, note or decision")
		}
	}
	peer := tx.member(m.To)
	if m.To == m.From || peer == nil {
		return nil, errors.New("choose another member of your team")
	}
	if m.Task != "" && tx.task(m.Task) == nil {
		return nil, errors.New("unknown task")
	}
	var paused *task
	var deadline int64
	if p.Pause != nil {
		var ephemeral map[string]string
		if len(activeWaits) != 0 {
			ephemeral = activeWaits[0]
		}
		var err error
		paused, deadline, err = tx.pauseForQuestion(&m, p.Pause, ephemeral)
		if errors.Is(err, errReplyWaitCycle) {
			return tx.escalateQuestionCycle(paused)
		}
		if err != nil {
			return nil, err
		}
	}
	msg, err := tx.emit(m)
	if err != nil {
		return nil, err
	}
	if paused != nil {
		if err := tx.startQuestionWait(paused, msg, deadline); err != nil {
			return nil, err
		}
	}
	if m.Reply != "" {
		if err := tx.answerQuestion(msg, false); err != nil {
			return nil, err
		}
	}
	out := object{"id": msg.ID, "thread": msg.Thread, "status": "queued", "delivery_mode": tx.questionDeliveryMode(peer)}
	if paused != nil {
		out["task"], out["deadline"] = paused.ID, deadline
		out["next"] = "End the current turn without reporting completion. Agenta will continue this task when its reply is ready."
	}
	return out, nil
}

type receiveParams struct {
	Reply            string `json:"reply_to"`
	Wait             int    `json:"wait_ms"`
	Task, From, Type string
	Limit            int
	After            int64
}

const unreadStates = `'queued','delivering','uncertain','delivered'`

func (tx *transaction) receive(p receiveParams, nativeSession string) (any, bool, error) {
	if p.Limit == 0 {
		p.Limit = 10
	}
	if p.Limit < 1 || p.Limit > 50 || p.After < 0 {
		return nil, false, errors.New("invalid limit or cursor")
	}
	filter, err := tx.budgetOfferFilter(tx.me)
	if err != nil {
		return nil, false, err
	}
	q := selectMsg + "AND d.actor=? AND d.state IN (" + unreadStates + ") AND m.seq>?" + availableInvitations + filter
	args := []any{tx.ID, tx.me.ID, p.After}
	for _, f := range []struct{ k, v string }{{"reply", p.Reply}, {"task", p.Task}, {"sender", p.From}, {"kind", p.Type}} {
		if f.v != "" {
			q += " AND m." + f.k + "=?"
			args = append(args, f.v)
		}
	}
	if tx.me.Active != "" {
		q += " AND (m.kind!='task.assign' OR m.task=?)"
		args = append(args, tx.me.Active)
	}
	if tx.me.Held {
		q += " AND m.kind!='task.assign'"
	} else if tx.me.Busy || tx.me.Current != "" {
		// An offered turn reserves the worker even before the start hook.
		q += " AND (m.kind!='task.assign' OR m.id=?)"
		args = append(args, tx.me.Current)
	}
	rows, err := tx.db.Query(q+" ORDER BY m.seq LIMIT ?", append(args, p.Limit)...)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()
	ms := []message{}
	var cur int64
	for rows.Next() {
		m, e := scan(rows)
		if e != nil {
			return nil, false, e
		}
		ms = append(ms, m)
		cur = m.Seq
		if m.ID == tx.me.Current || m.Kind == "task.assign" {
			break
		}
	}
	if err = rows.Err(); err != nil {
		return nil, false, err
	}
	if e := rows.Close(); e != nil {
		return nil, false, e
	}
	for i := range ms {
		m := &ms[i]
		if j := tx.task(m.Task); j != nil {
			m.Batch = j.Batch
		}
		// A receipt for an assignment or the offered inbox message can
		// recover a missed prompt hook without starting a turn for other mail.
		if a := tx.me; a.nativeHooks() && (m.Kind == "task.assign" || m.ID == a.Current) {
			if origin.IsNativeID(nativeSession) {
				if a.Session != "" && a.Session != nativeSession {
					return nil, false, errors.New("delivery belongs to a different native session")
				}
				if !a.Busy {
					if a.Session == "" && a.ResumeSession != "" && nativeSession != a.ResumeSession {
						a.PlanReads = nil
					}
					a.Session = nativeSession
					a.ResumeSession = ""
				}
			}
			if !a.Busy && a.Session != "" {
				a.Busy = true
				a.Turn, a.TurnDelivery = "", m.ID
			}
		}
		if m.Kind == "task.assign" {
			j := tx.task(m.Task)
			if j == nil || j.Worker != tx.me.ID || j.Execution != m.Execution {
				return nil, false, errors.New("assignment expired")
			}
			if err := tx.confirmDelivery(j); err != nil {
				return nil, false, err
			}
			tx.me.UnclaimedLaunch = false
			tx.me.cancelExit()
			tx.me.Current = m.ID
			wasAwaiting := j.State == "awaiting_result" || j.State == "awaiting_plan"
			j.State = "running"
			if wasAwaiting {
				j.Reason = ""
				if err := tx.retireFailureNotices(j); err != nil {
					return nil, false, err
				}
			}
			if j.Discussion != "" {
				tx.syncDiscussionState(tx.discussion(j.Discussion))
			}
			if err := tx.attachQuestionAnswer(j, m); err != nil {
				return nil, false, err
			}
			tx.dirty = true
			m.Context = slices.Clone(j.Snapshot)
			inputRevision := j.InputRevision
			m.InputRevision = &inputRevision
			for i, v := range m.Context {
				m.Context[i].ResultPath = tx.describe(v.Ref).Path
			}
			assignment := tx.describe(j.Assignment)
			m.Assignment = &assignment
			for _, ref := range tx.required(j) {
				m.Required = append(m.Required, tx.describe(ref))
			}
			m.Title = j.Title
			m.ReviewOf = j.ReviewOf
			m.Feedback = j.Feedback
			m.ReviewRound = j.reviewRound()
			tx.branchReviewAssignment(j, m)
			if target := tx.task(j.ReviewOf); target != nil {
				m.CandidateDir = tx.member(target.Worker).Dir
				if j.Round > 0 {
					round := target.Loop.History[j.Round-1]
					m.ReviewBase, m.ReviewCommit = round.Base, round.Commit
					if j.Round > 1 {
						m.PreviousCommit = target.Loop.History[j.Round-2].Commit
					}
				} else if target.requiresReviewCommit() {
					m.ReviewBase, m.ReviewCommit = target.Base, target.Result.Commit
				}
			}
			m.Mode = j.Mode
			m.Role, m.RoleInstructions = tx.me.Role, tx.me.RoleInstructions
			m.PlanRef = j.PlanRef
			m.Discussion = tx.discussionDeliveryMeta(j)
			if version := tx.PlanVersions[j.PlanRef]; version != nil {
				m.PlanVersion = version.Version
			}
			if refs := tx.references(j); len(refs) > 0 {
				m.References = refs
			}
			if len(m.Required) > 0 {
				m.PlanReadRequired = !tx.hasReadAssignment(tx.me, j)
			}
		}
		if strings.HasPrefix(m.Kind, "discussion.") {
			if dev, ok := decodeDiscussionEvent(tx.team, m.Text); ok {
				if dev.Batch != "" {
					m.Batch = dev.Batch
				}
				m.Title = dev.Title
				m.TaskState = dev.State
				m.Ref = dev.Ref
				m.ResultPath = tx.describe(dev.Ref).Path
				summary := fmt.Sprintf("Discussion %s (%s): %s after round %d/%d.", dev.Discussion, dev.Title, dev.State, dev.Round, dev.MaxRounds)
				if dev.Reason != "" {
					summary += " " + dev.Reason
				}
				m.Text = summary
			}
		}
		if m.Kind == "task.result" || m.Kind == "task.review" || m.Kind == "task.integration_blocked" || m.Kind == "task.rebase_conflict" {
			if j := tx.task(m.Task); j != nil && j.Execution == m.Execution {
				m.TaskState, m.IntegrationHead = j.State, j.IntegrationHead
				m.ReviewOf, m.Verdict = j.ReviewOf, j.Verdict
				tx.branchReviewAssignment(j, m)
				m.IntegrationBatch, m.Conflict = j.IntegrationBatch, j.Conflict
				m.Gate = j.Gate
				if m.Text == j.Result.Ref {
					m.AppliedCommit = j.AppliedCommit
				}
			}
		}
		if referencesResult(m.Kind) {
			body, e := tx.resultNoticeBody(m.Text)
			if e != nil {
				return nil, false, e
			}
			m.Ref = m.Text
			m.ResultPath = tx.describe(m.Ref).Path
			m.Text = short(body, 480)
		}
		if err := tx.describeSessionMail(m); err != nil {
			return nil, false, err
		}
		if len([]rune(m.Text)) > 1000 {
			m.Ref = m.ID
			m.Text = short(m.Text, 1000)
		}
		if err = tx.setState(m.ID, "acknowledged"); err != nil {
			return nil, false, err
		}
		m.State = "acknowledged"
	}
	// Only a successful push advances RootWakeSeq. A filtered receive can
	// acknowledge a later event while earlier events still need a wake.
	if cur == 0 {
		cur = p.After
	}
	return object{"events": ms, "cursor": cur}, len(ms) == 0, nil
}

func short(text string, n int) string {
	r := []rune(text)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return text
}
func (tx *transaction) read(raw json.RawMessage) (any, error) {
	var p struct {
		Ref, View string
		After     int64
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.After < 0 {
		return nil, errors.New("invalid cursor")
	}
	if p.Ref == "team" || p.Ref == "self" {
		out := object{
			"team": tx.ID, "team_title": tx.publicTitle(), "session_title": tx.SessionTitle, "rex_session": tx.RexSession,
			"self": tx.me.ID, "active": tx.me.Active, "current": tx.me.Current, "taken_over": tx.me.TakenOver,
			"directory": tx.Root, "main_agent": tx.MainAgent, "main_session": tx.MainSession,
		}
		if p.Ref == "team" {
			var members, tasks []object
			for _, a := range tx.Members {
				members = append(members, memberInfo(a))
			}
			for _, t := range tx.Tasks {
				info := object{"batch": t.Batch, "id": t.ID, "key": t.Key, "title": t.Title, "state": t.State, "worker": t.Worker, "hold": t.Hold}
				t.addIntegrationInfo(info)
				tasks = append(tasks, info)
			}
			out["members"] = members
			if len(tx.Discussions) > 0 {
				discussions := make([]object, 0, len(tx.Discussions))
				for _, d := range tx.Discussions {
					discussions = append(discussions, tx.discussionSummaryItem(d))
				}
				out["discussions"] = discussions
			}
			start := min(p.After, int64(len(tasks)))
			end := min(start+25, int64(len(tasks)))
			out["tasks"] = tasks[start:end]
			if end < int64(len(tasks)) {
				out["cursor"] = end
			}
		}
		return out, nil
	}
	if a := tx.member(p.Ref); a != nil {
		return memberInfo(a), nil
	}
	if d := tx.discussion(p.Ref); d != nil {
		return tx.readDiscussion(d, p.View, p.After)
	}
	if t := tx.task(p.Ref); t != nil && p.View != "threads" {
		if !tx.canReadDiscussionTask(t) {
			return nil, errors.New("unknown reference")
		}
		var delivery string
		if t.Message != "" {
			m, e := tx.message(t.Message)
			if e != nil {
				return nil, e
			}
			delivery = m.State
		}
		out := object{"batch": t.Batch, "assignment": tx.describe(t.Assignment), "id": t.ID, "key": t.Key, "title": t.Title, "message": t.Message, "delivery": delivery, "task": short(t.Description, 480), "owner": t.Owner, "worker": t.Worker, "queue": t.Queue, "state": t.State, "hold": t.Hold, "reason": t.Reason, "execution": t.Execution, "dependencies": t.Dependencies, "context": t.Snapshot, "result": t.Result, "base": t.Base}
		out["scheduling_revision"], out["input_revision"], out["priority"] = t.SchedulingRevision, t.InputRevision, t.Priority
		if len(t.ArtifactInputs) > 0 {
			out["artifact_inputs"] = t.ArtifactInputs
		}
		if len(t.Artifacts) > 0 {
			out["artifacts"] = t.Artifacts
		}
		if len(t.WritePaths) > 0 {
			out["write_paths"] = t.WritePaths
		}
		if t.State == awaitingPeerReply {
			out["awaiting_reply"] = t.ReplyWait
		}
		if t.CheckpointRef != "" {
			out["checkpoint_ref"] = t.CheckpointRef
		}
		if t.HandoffRef != "" {
			out["handoff_ref"] = t.HandoffRef
			out["handoff_active"] = t.activeHandoff()
		}
		t.addIntegrationInfo(out)
		tx.coverageInfo(t, out, true)
		if t.Discussion != "" {
			out["discussion"] = t.Discussion
			out["discussion_round"] = t.DiscussionRound
			out["participant"] = t.ParticipantKey
			if t.Stance != "" {
				out["stance"] = t.Stance
			}
		}
		if len(t.ReadEvidence) > 0 {
			out["reads"] = t.ReadEvidence
		}
		if t.PlanRef != "" {
			out["plan_ref"] = t.PlanRef
			if v := tx.PlanVersions[t.PlanRef]; v != nil {
				out["plan_id"], out["plan_version"] = v.ID, v.Version
				if index := tx.references(t); len(index) > 0 {
					out["references"] = index
				}
			}
			if a := tx.member(t.Worker); a != nil {
				out["plan_read_required"] = !tx.hasReadAssignment(a, t)
			}
		}
		return out, nil
	}
	if d, ok := tx.Documents[p.Ref]; ok && d.Kind != "result" {
		out := object{"ref": p.Ref, "document": tx.describe(p.Ref)}
		if v := tx.PlanVersions[d.PlanRef]; v != nil {
			out["plan_id"], out["plan_ref"], out["version"], out["state"] = v.ID, v.Ref, v.Version, v.State
			if d.Kind == "plan" && p.View != "full" {
				out["files"] = v.Files
				if len(v.Sources) > 0 {
					out["coverage"] = tx.planCoverage(v)
				}
			}
		}
		cursor, err := tx.readPage(p.Ref, p.View, p.After, out)
		if err != nil {
			return nil, err
		}
		if d.PlanRef != "" || d.Discussion != "" || d.Kind == "task_checkpoint" {
			tx.recordPlanRead(p.Ref, p.View, p.After, cursor)
		}
		return out, nil
	}
	if strings.HasPrefix(p.Ref, "th") || p.View == "threads" {
		column := "thread"
		restrictedTask := false
		if p.View == "threads" {
			column = "task"
			if t := tx.task(p.Ref); t != nil && !tx.canReadDiscussionTask(t) {
				restrictedTask = true
			}
		}
		query := selectMsg + "AND m." + column + "=? AND m.seq>? AND (m.sender=? OR m.recipient=? OR (m.task!='' AND m.kind LIKE 'message.%')) ORDER BY m.seq LIMIT 20"
		if restrictedTask {
			// For a hidden discussion task, restrict to messages where the
			// caller is an actual sender or recipient before pagination.
			query = selectMsg + "AND m." + column + "=? AND m.seq>? AND (m.sender=? OR m.recipient=?) ORDER BY m.seq LIMIT 20"
		}
		rows, err := tx.db.Query(query, tx.ID, p.Ref, p.After, tx.me.ID, tx.me.ID)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var records []message
		var last int64
		for rows.Next() {
			m, e := scan(rows)
			if e != nil {
				return nil, e
			}
			last = m.Seq
			if !tx.canReadMessage(m) {
				continue
			}
			m.Text = short(m.Text, 240)
			records = append(records, m)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if restrictedTask && len(records) == 0 && p.After == 0 {
			return nil, errors.New("unknown reference")
		}
		return object{"messages": records, "cursor": last}, nil
	}
	if strings.HasPrefix(p.Ref, "r") {
		var text, sha, author, task string
		if err := tx.db.QueryRow("SELECT body,git_sha,author,task FROM results WHERE team=? AND ref=?", tx.ID, p.Ref).Scan(&text, &sha, &author, &task); err != nil {
			return nil, errors.New("unknown result")
		}
		if targetTask := tx.task(task); targetTask != nil && !tx.canReadDiscussionTask(targetTask) {
			return nil, errors.New("unknown result")
		}
		out := object{"commit": sha, "from": author, "task": task}
		if j := tx.task(task); j != nil && j.Result.Ref == p.Ref && j.AppliedCommit != "" {
			out["applied_commit"] = j.AppliedCommit
		}
		out["document"] = tx.describe(p.Ref)
		if j := tx.task(task); j != nil && j.Result.Ref == p.Ref && j.BranchReview != "" {
			out["findings"], out["resolved_findings"] = j.BranchFindings, j.BranchResolved
		}
		if evidence := tx.Documents[p.Ref].Evidence; len(evidence) > 0 {
			out["evidence"] = evidence
		}
		cursor, err := tx.readPage(p.Ref, p.View, p.After, out)
		if j := tx.task(tx.me.Active); err == nil && j != nil && slices.Contains(tx.required(j), p.Ref) {
			tx.recordPlanRead(p.Ref, p.View, p.After, cursor)
		}
		return out, err
	}
	m, err := tx.message(p.Ref)
	if err != nil || !tx.canReadMessage(m) {
		return nil, errors.New("unknown reference")
	}
	if err := tx.describeSessionMail(&m); err != nil {
		return nil, err
	}
	m.Text, m.Cursor = page(m.Text, p.View, p.After)
	return m, nil
}

func (tx *transaction) canReadMessage(m message) bool {
	if m.From == tx.me.ID || m.To == tx.me.ID {
		return true
	}
	if m.Task == "" {
		return false
	}
	j := tx.task(m.Task)
	if !tx.canReadDiscussionTask(j) {
		return false
	}
	if strings.HasPrefix(m.Kind, "message.") {
		return true
	}
	return j != nil && j.Owner == tx.me.ID && (m.Kind == "decision.request" || m.Kind == "decision.response")
}

func page(text, view string, after int64) (string, int64) {
	return runePage([]rune(text), view, after)
}
func runePage(runes []rune, view string, after int64) (string, int64) {
	limit := int64(480)
	if view == "full" {
		limit = 4096
	}

	start := min(after, int64(len(runes)))
	end := min(start+limit, int64(len(runes)))
	if end < int64(len(runes)) {
		return string(runes[start:end]), end
	}
	return string(runes[start:]), 0
}

func (t *task) addIntegrationInfo(out object) {
	if t.Mode != "write" {
		return
	}
	out["target_branch"], out["integration_head"], out["reason"] = t.TargetBranch, t.IntegrationHead, t.Reason
	if t.AppliedCommit != "" {
		out["applied_commit"] = t.AppliedCommit
	}
	if t.IntegrationBatch != "" {
		out["integration_batch"] = t.IntegrationBatch
	}
	if t.Gate != nil {
		out["verification_gate"] = t.Gate
	}
	if t.Conflict != nil {
		out["conflict"] = t.Conflict
	}
	if t.ParentTask != "" {
		out["parent_task"] = t.ParentTask
	}
}

func memberInfo(a *member) object {
	info := object{"id": a.ID, "parent": a.Parent, "title": a.Title, "directory": a.Dir, "queue": a.Queue, "online": a.Online, "held": a.Held, "active": a.Active}
	a.describeWorker(info)
	return info
}

func (tx *transaction) pending(a *member) (message, error) {
	if a.Busy || a.Held || a.Current != "" || !a.Online {
		return message{}, sql.ErrNoRows
	}
	filter, err := tx.budgetOfferFilter(a)
	if err != nil {
		return message{}, err
	}
	return scan(tx.db.QueryRow(selectMsg+filter+` AND d.actor=? AND d.state='queued' AND m.kind IN ('message.question','message.send','message.reply','task.assign','decision.request','decision.response','task.result','task.review','task.blocked','task.failed','task.reply_required','worker.needs_input') ORDER BY m.seq LIMIT 1`, tx.ID, a.ID))
}
