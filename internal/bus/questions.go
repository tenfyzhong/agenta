package bus

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const awaitingPeerReply = "waiting_reply"

var errReplyWaitCycle = errors.New("reply wait cycle")

type questionPause struct {
	Delivery       string
	TimeoutSeconds int `json:"timeout_seconds"`
}

type questionWait struct {
	Task, Execution, State, Answer string
	Deadline                       int64
}

func init() {
	helpTopics["send"].fields["pause"] = "Optionally pause the active assignment until this question or decision is answered. Set delivery to the current message ID and timeout_seconds (1 to 86400, default 300). Give up the current turn after sending."
	helpTopics["question.status"] = helpTopic{
		summary: "Read a question's delivery, reply and task-wait status.",
		fields:  map[string]string{"ref": "Question or decision request message ID."},
	}
	helpTopics["question.resolve"] = helpTopic{
		summary: "Supply an answer for your delegated task's unanswered question. The recorded answer resumes the exact waiting execution.",
		fields:  map[string]string{"ref": "Question or decision request message ID.", "text": "The delegating parent's answer."},
	}
	helpTopics["handback"] = helpTopic{
		summary: "Return a confirmed idle managed session to Agenta after taking over its terminal.",
		fields:  map[string]string{"agent": "Member ID of your worker. Omit when calling from the worker."},
	}
}

func (tx *transaction) questionWait(ref string) (questionWait, error) {
	var w questionWait
	err := tx.db.QueryRow("SELECT task,execution,state,answer,deadline FROM question_waits WHERE team=? AND ref=?", tx.ID, ref).
		Scan(&w.Task, &w.Execution, &w.State, &w.Answer, &w.Deadline)
	return w, err
}

func (tx *transaction) setQuestionWait(ref, state, answer string) error {
	_, err := tx.db.Exec("UPDATE question_waits SET state=?,answer=? WHERE team=? AND ref=?", state, answer, tx.ID, ref)
	if err == nil {
		tx.dirty = true
	}
	return err
}

func (tx *transaction) activeQuestionEdges(now int64) (map[string]string, error) {
	edges := make(map[string]string)
	for _, j := range tx.Tasks {
		if j.State != awaitingPeerReply || j.ReplyWait == "" {
			continue
		}
		wait, err := tx.questionWait(j.ReplyWait)
		if err != nil {
			return nil, err
		}
		if wait.State == "waiting" && now < wait.Deadline {
			ask, err := tx.message(j.ReplyWait)
			if err != nil {
				return nil, err
			}
			edges[ask.From] = ask.To
		}
	}
	return edges, nil
}

func replyWouldCycle(from, to string, edge func(string) string) bool {
	seen := map[string]bool{}
	for at := to; at != ""; at = edge(at) {
		if at == from || seen[at] {
			return true
		}
		seen[at] = true
	}
	return false
}

func (tx *transaction) pauseForQuestion(m *message, p *questionPause, ephemeral map[string]string) (*task, int64, error) {
	if m.Kind != "message.question" && m.Kind != "decision.request" || m.Reply != "" {
		return nil, 0, errors.New("pause requires a new question or decision request")
	}
	a := tx.me
	j := tx.task(a.Active)
	if a.Parent == "" || j == nil || j.State != "running" || j.Hold || j.Worker != a.ID ||
		p.Delivery == "" || j.Message != p.Delivery || a.Current != p.Delivery {
		return nil, 0, errors.New("pause requires the current received task delivery")
	}
	assignment, err := tx.message(p.Delivery)
	if err != nil || assignment.State != "acknowledged" {
		return nil, 0, errors.New("pause requires receiving the assignment first")
	}
	if m.Task != "" && m.Task != j.ID {
		return nil, 0, errors.New("pause question must target the current task")
	}
	if p.TimeoutSeconds == 0 {
		p.TimeoutSeconds = 300
	}
	if p.TimeoutSeconds < 1 || p.TimeoutSeconds > 86400 {
		return nil, 0, errors.New("timeout_seconds must be between 1 and 86400")
	}
	now := time.Now().Unix()
	if ephemeral[a.ID] != "" {
		return nil, 0, errors.New("finish the current reply wait before suspending this task")
	}
	edges, err := tx.activeQuestionEdges(now)
	if err != nil {
		return nil, 0, err
	}
	if replyWouldCycle(a.ID, m.To, func(id string) string {
		if peer := edges[id]; peer != "" {
			return peer
		}
		return ephemeral[id]
	}) {
		return j, 0, errReplyWaitCycle
	}
	m.Task, m.Execution = j.ID, j.Execution
	return j, now + int64(p.TimeoutSeconds), nil
}

func (tx *transaction) escalateQuestionCycle(j *task) (object, error) {
	const reason = "A peer question would create a reply wait cycle. Clarify the dependency with the worker before pausing either task."
	var sent bool
	if err := tx.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM messages
		WHERE team=? AND task=? AND execution=? AND kind='task.reply_required' AND body=?)`,
		tx.ID, j.ID, j.Execution, reason).Scan(&sent); err != nil {
		return nil, err
	}
	if !sent {
		if _, err := tx.emit(message{From: j.Worker, To: j.Owner, Task: j.ID, Execution: j.Execution,
			Kind: "task.reply_required", Text: reason}); err != nil {
			return nil, err
		}
	}
	return object{"status": "cycle_detected", "task": j.ID,
		"next": "The task remains active and its owner was notified. Continue without waiting, or ask the owner for a decision."}, nil
}

func (tx *transaction) startQuestionWait(j *task, ask message, deadline int64) error {
	if _, err := tx.db.Exec("INSERT INTO question_waits VALUES(?,?,?,?,?,?,?)", ask.ID, tx.ID, j.ID, j.Execution, "waiting", deadline, ""); err != nil {
		return err
	}
	j.ReplyWait = ask.ID
	j.State, j.Reason = awaitingPeerReply, "Waiting for a reply"
	a := tx.me
	// Keep the native busy flag and turn identity. Its Stop must be observed
	// before another assignment is offered, but it must never report a result.
	a.Current = ""
	a.cancelExit()
	tx.dirty = true
	if j.Discussion != "" {
		tx.syncDiscussionState(tx.discussion(j.Discussion))
	}
	return nil
}

func (j *task) retainedReplyWorker() string {
	if j.Mode != "read" || j.ReplyWait == "" || j.State != "waiting" && j.State != "preparing" {
		return ""
	}
	return j.Worker
}

func (tx *transaction) unreadContinuationReply(j *task) (bool, error) {
	if j == nil || j.Mode != "read" || j.ReplyWait == "" {
		return false, nil
	}
	w, err := tx.questionWait(j.ReplyWait)
	if err != nil || w.State != "answered" {
		return false, err
	}
	answer, err := tx.message(w.Answer)
	if err != nil {
		return false, err
	}
	switch answer.State {
	case "queued", "delivering", "uncertain", "delivered":
		return true, nil
	}
	return false, nil
}

func (tx *transaction) withdrawQuestionWait(j *task) error {
	if j.ReplyWait == "" {
		return nil
	}
	ref := j.ReplyWait
	j.ReplyWait = ""
	w, err := tx.questionWait(ref)
	if err != nil {
		return err
	}
	if w.State != "waiting" && w.State != "answered" && w.State != "expired" {
		return nil
	}
	if err := tx.cancelUnread(ref); err != nil {
		return err
	}
	if err := tx.updateQueuedNotice(j, j.Owner, "task.reply_required", "", "cancelled"); err != nil {
		return err
	}
	return tx.setQuestionWait(ref, "cancelled", w.Answer)
}

func (tx *transaction) questionDeliveryMode(a *member) string {
	switch {
	case a == nil:
		return "deferred"
	case a.Parent == "":
		return "root_inbox"
	case !a.Online || a.Held || a.TakenOver || a.Starting || a.manualInbox():
		return "deferred"
	case a.Busy || a.Current != "":
		return "active_inbox"
	case a.Provider == "codex" && a.Session == "":
		return "deferred"
	default:
		return "automatic"
	}
}

func (tx *transaction) answerQuestion(answer message, ownerResolution bool) error {
	w, err := tx.questionWait(answer.Reply)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	j := tx.task(w.Task)
	if j == nil || j.ReplyWait != answer.Reply || j.Execution != w.Execution || j.State != awaitingPeerReply {
		return nil
	}
	if w.State != "waiting" && !(ownerResolution && w.State == "expired") {
		return nil
	}
	if !ownerResolution && time.Now().Unix() >= w.Deadline {
		return tx.expireQuestion(j)
	}
	if w.State == "expired" {
		if err := tx.updateQueuedNotice(j, j.Owner, "task.reply_required", "", "cancelled"); err != nil {
			return err
		}
	}
	j.Reason = "Reply ready. Waiting for the worker to be available"
	return tx.setQuestionWait(j.ReplyWait, "answered", answer.ID)
}

func (tx *transaction) expireQuestion(j *task) error {
	if err := tx.setQuestionWait(j.ReplyWait, "expired", ""); err != nil {
		return err
	}
	j.Reason = "Question timed out. The task owner can answer using question.resolve"
	_, err := tx.emit(message{From: j.Worker, To: j.Owner, Task: j.ID, Execution: j.Execution,
		Kind: "task.reply_required", Text: fmt.Sprintf("%s. Question %s", j.Reason, j.ReplyWait)})
	return err
}

func (tx *transaction) question(method string, raw json.RawMessage) (any, error) {
	var p struct{ Ref, Text string }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	m, err := tx.message(p.Ref)
	if err != nil || (m.Kind != "message.question" && m.Kind != "decision.request") || !tx.canReadMessage(m) {
		return nil, errors.New("unknown question")
	}
	w, err := tx.questionWait(m.ID)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if method == "question.resolve" {
		j := tx.task(w.Task)
		if j == nil || j.Owner != tx.me.ID || j.State != awaitingPeerReply || j.ReplyWait != m.ID ||
			j.Execution != w.Execution || (w.State != "waiting" && w.State != "expired") {
			return nil, errors.New("the delegating parent can resolve only a current unanswered task question")
		}
		if strings.TrimSpace(p.Text) == "" || len(p.Text) > 65536 {
			return nil, errors.New("text must contain 1 to 65536 bytes")
		}
		if err := tx.cancelUnread(m.ID); err != nil {
			return nil, err
		}
		answer, err := tx.emit(message{From: tx.me.ID, To: m.From, Task: m.Task, Execution: m.Execution,
			Kind: m.replyKind(), Reply: m.ID, Thread: m.Thread, Text: p.Text, Depth: m.Depth + 1})
		if err != nil {
			return nil, err
		}
		if err := tx.answerQuestion(answer, true); err != nil {
			return nil, err
		}
		return object{"ref": m.ID, "reply": answer.ID, "status": "answered"}, nil
	}
	status, answer := w.State, w.Answer
	if !exists {
		err = tx.db.QueryRow("SELECT id FROM messages WHERE team=? AND reply=? AND kind IN ('message.reply','decision.response') ORDER BY seq LIMIT 1",
			tx.ID, m.ID).Scan(&answer)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if answer != "" {
			status = "answered"
		}
	}
	status = visibleQuestionStatus(status, m.State)
	out := object{"ref": m.ID, "thread": m.Thread, "status": status, "delivery_state": m.State,
		"delivery_mode": tx.questionDeliveryMode(tx.member(m.To))}
	if peer := tx.member(m.To); peer != nil && (tx.needsInput(peer) || peer.TakenOver) {
		out["needs_input"] = true
	}
	if exists {
		out["task"], out["execution"], out["deadline"] = w.Task, w.Execution, w.Deadline
	}
	if answer != "" {
		out["reply"] = answer
	}
	return out, nil
}

func visibleQuestionStatus(wait, delivery string) string {
	if wait != "" && wait != "waiting" {
		return wait
	}
	switch delivery {
	case "acknowledged":
		return "awaiting_reply"
	case "uncertain":
		return "needs_input"
	default:
		return delivery
	}
}

func (tx *transaction) reconcileQuestions(now int64) error {
	for _, j := range tx.Tasks {
		if j.State != awaitingPeerReply {
			continue
		}
		w, err := tx.questionWait(j.ReplyWait)
		if err != nil {
			return err
		}
		if w.State == "waiting" && now >= w.Deadline {
			if err := tx.expireQuestion(j); err != nil {
				return err
			}
			continue
		}
		a := tx.member(j.Worker)
		if w.State != "answered" || j.Hold || a == nil || a.Active != j.ID || !a.Online ||
			a.Busy || a.Current != "" || a.Held || a.TakenOver || a.Starting {
			continue
		}
		allowed, err := tx.dispatchAllowed()
		if err != nil {
			return err
		}
		if !allowed {
			continue
		}
		if err := tx.checkTaskPlan(j); err != nil {
			if err := tx.failTask(j, a, "blocked", err.Error()); err != nil {
				return err
			}
			continue
		}
		if err := tx.redeliver(j); err != nil {
			return err
		}
		if a.needsFreshLaunchForFollowUp() {
			// A read continuation can use the normal native-session handoff.
			// A write may have an uncommitted worktree, which remains open.
			a.ExitTask = ""
			if j.Mode == "read" && tx.canPreserveResume(a) {
				a.ExitTask = j.ID
			}
		}
		if j.Discussion != "" {
			tx.syncDiscussionState(tx.discussion(j.Discussion))
		}
	}
	return nil
}

func (tx *transaction) attachQuestionAnswer(j *task, m *message) error {
	if j.ReplyWait == "" {
		return nil
	}
	w, err := tx.questionWait(j.ReplyWait)
	if err != nil {
		return err
	}
	if w.Execution != j.Execution || w.Answer == "" || (w.State != "answered" && w.State != "resumed") {
		return nil
	}
	answer, err := tx.message(w.Answer)
	if err != nil {
		return err
	}
	m.ReplyRef = w.Answer
	m.ReplyText = short(answer.Text, 1024)
	if w.State == "answered" {
		return tx.setQuestionWait(j.ReplyWait, "resumed", w.Answer)
	}
	return nil
}
