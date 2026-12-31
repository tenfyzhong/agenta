package bus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tenfyzhong/agenta/internal/board"
)

const dashboardActionKind = "dashboard.action"

var errDashboardTarget = errors.New("unknown target or the target is outside the main agent's scope")
var errDashboardChanged = errors.New("the selected target changed. Review the current state and confirm again")

// DashboardAction handles owner operations from the private local Dashboard
// transport. The Dashboard may act in the scope of the team's root. It never
// impersonates a nested worker or a different team.
func (b *Broker) DashboardAction(ctx context.Context, p board.Action) (board.ActionResult, error) {
	var result board.ActionResult
	if !p.Confirmed {
		return result, errors.New("confirm the action in the Dashboard first")
	}
	if len(p.Team) == 0 || len(p.Team) > 128 || len(p.Target) == 0 || len(p.Target) > 128 ||
		len(p.RequestID) == 0 || len(p.RequestID) > 128 || p.Revision == "" {
		return result, errors.New("supply a team, target, revision and request ID")
	}
	switch p.Kind {
	case "question", "reply", "guide":
		if strings.TrimSpace(p.Text) == "" {
			return result, errors.New("enter the message text")
		}
	case "pause", "resume", "retry", "accept", "hold", "release", "handback":
		if p.Text != "" {
			return result, errors.New("this action does not accept text")
		}
	default:
		return result, errors.New("unknown Dashboard action")
	}

	input, err := json.Marshal(p)
	if err != nil {
		return result, err
	}
	digest := hash(string(input))
	err = b.update(ctx, p.Team, func(tx *transaction) error {
		tx.me = tx.rootMember()
		if tx.me == nil {
			return errors.New("team has no main agent")
		}
		actor := fmt.Sprintf("%s:%s:%d", dashboardActionKind, tx.ID, tx.ControlGeneration)
		var previousDigest string
		var saved []byte
		err := tx.db.QueryRow("SELECT digest,result FROM receipts WHERE actor=? AND key=?", actor, p.RequestID).Scan(&previousDigest, &saved)
		switch {
		case err == nil:
			if previousDigest != digest {
				return errors.New("request ID already used with different input")
			}
			return json.Unmarshal(saved, &result)
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		taskID, workerID, err := tx.applyDashboardAction(ctx, p)
		if err != nil {
			return err
		}
		body := fmt.Sprintf("A person used the Dashboard to %s %s.", p.Kind, p.Target)
		if err := tx.dashboardEvent(time.Now().Unix(), taskID, workerID, dashboardActionKind, body); err != nil {
			return err
		}
		event, err := tx.emit(message{From: tx.me.ID, To: tx.me.ID, Task: taskID, Kind: dashboardActionKind, Text: body})
		if err != nil {
			return err
		}
		result.Event = event.ID
		receipt, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.db.Exec("INSERT INTO receipts VALUES(?,?,?,?)", actor, p.RequestID, digest, receipt)
		return err
	})
	return result, err
}

func (tx *transaction) applyDashboardAction(ctx context.Context, p board.Action) (taskID, workerID string, err error) {
	root := tx.me
	switch p.Kind {
	case "question", "hold", "release", "handback":
		w := tx.member(p.Target)
		if w == nil || p.Kind == "question" && w.Parent == "" || p.Kind != "question" && w.Parent != root.ID {
			return "", "", errDashboardTarget
		}
		if tx.workerActionRevision(root, w) != p.Revision {
			return "", "", errDashboardChanged
		}
		if p.Kind == "question" {
			raw, _ := json.Marshal(outgoing{To: w.ID, Task: w.Active, Text: p.Text})
			_, err = tx.send(raw)
		} else {
			raw, _ := json.Marshal(object{"agent": w.ID})
			_, err = tx.worker(ctx, p.Kind, raw)
		}
		return w.Active, w.ID, err
	case "reply":
		m, err := tx.message(p.Target)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", errDashboardTarget
		}
		if err != nil {
			return "", "", err
		}
		revision := tx.replyActionRevision(root, m.ID, m.To, m.Kind, m.State, m.Depth)
		if revision == "" {
			return "", "", errDashboardTarget
		}
		if revision != p.Revision {
			return "", "", errDashboardChanged
		}
		if m.Kind == "session.message" || m.Kind == "session.reply" {
			_, err = tx.dashboardSessionReply(m.ID, p.Text)
			return "", "", err
		}
		raw, _ := json.Marshal(outgoing{Reply: m.ID, Text: p.Text})
		_, err = tx.send(raw)
		return m.Task, m.From, err
	case "guide":
		d := tx.discussion(p.Target)
		if d == nil || d.Owner != root.ID {
			return "", "", errDashboardTarget
		}
		if tx.discussionActionRevision(root, d) != p.Revision {
			return "", "", errDashboardChanged
		}
		raw, _ := json.Marshal(object{"discussion": d.ID, "guidance": p.Text})
		_, err = tx.manageDiscussion(ctx, "discuss.continue", raw)
		return "", "", err
	default:
		j := tx.task(p.Target)
		if j == nil || j.Owner != root.ID {
			return "", "", errDashboardTarget
		}
		if tx.taskActionRevision(root, j) != p.Revision {
			return "", "", errDashboardChanged
		}
		raw, _ := json.Marshal(object{"task": j.ID})
		workerID = j.Worker
		_, err = tx.control(ctx, p.Kind, raw)
		return j.ID, workerID, err
	}
}

func (t *team) dashboardRevision(root *member, keys ...string) string {
	if root == nil {
		return ""
	}
	input, _ := json.Marshal(append([]string{t.ID, root.ID, t.MainAgent, t.MainSession, strconv.Itoa(t.ControlGeneration)}, keys...))
	return hash(string(input))
}

func (t *team) taskActionRevision(root *member, j *task) string {
	if root == nil || j.Owner != root.ID {
		return ""
	}
	keys := []string{"task", j.ID, strconv.FormatInt(j.Changed, 10)}
	for _, id := range j.reviewTaskIDs() {
		keys = append(keys, id)
		if review := t.task(id); review != nil {
			keys = append(keys, strconv.FormatInt(review.Changed, 10), review.State, review.Verdict, review.Result.Ref, review.ReviewRef)
		}
	}
	return t.dashboardRevision(root, keys...)
}

func (t *team) workerActionRevision(root, a *member) string {
	return t.dashboardRevision(root, "worker", a.ID, strconv.FormatInt(a.DashboardRevision, 10), strconv.FormatBool(t.needsInput(a)))
}

func (t *team) discussionActionRevision(root *member, d *discussion) string {
	if root == nil || d.Owner != root.ID {
		return ""
	}
	return t.dashboardRevision(root, "discussion", d.ID, d.State, strconv.Itoa(d.CurrentRound), strconv.Itoa(d.MaxRounds), d.PlanRef, d.SummaryRef)
}

func (t *team) replyActionRevision(root *member, id, recipient, kind, state string, depth int) string {
	if root == nil || recipient != root.ID || state == "cancelled" || depth >= 8 {
		return ""
	}
	switch kind {
	case "message.question", "message.send", "message.reply", "decision.request", "session.message", "session.reply":
		return t.dashboardRevision(root, "reply", id)
	default:
		return ""
	}
}
