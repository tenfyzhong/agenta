package bus

import (
	"encoding/json"
	"time"
)

type dashboardPrevious struct {
	Tasks []struct {
		ID, State, Worker, Execution, AckedRef, PlanRef, Reason string
		SchedulingRevision                                      int
		Loop                                                    *reviewLoop
		Hold                                                    bool
		Result                                                  struct{ Ref string }
	}
	Members []struct {
		ID, Title, Active, Block, Turn, Current, Session, Parent string
		Starting, Online, Busy, Held, TakenOver                  bool
	}
	Discussions []struct {
		ID, State string
	}
}

// recordDashboardChanges runs in the same transaction as its team's state.
// Older teams retain unknown times until a transition is actually observed.
func (tx *transaction) recordDashboardChanges() error {
	var before dashboardPrevious
	if len(tx.previousTeam) != 0 {
		if err := json.Unmarshal(tx.previousTeam, &before); err != nil {
			return err
		}
	}
	now := time.Now().Unix()
	if len(tx.Tasks) != 0 && len(before.Tasks) == 0 {
		tx.DashboardCreated = now
	}
	tx.DashboardVersion++
	tx.DashboardUpdated = now

	tasks := make(map[string]int, len(before.Tasks))
	for i, j := range before.Tasks {
		tasks[j.ID] = i
	}
	allFinished := len(tx.Tasks) != 0
	observedFinish := false
	for _, j := range tx.Tasks {
		i, known := tasks[j.ID]
		if !known {
			j.DashboardCreated = now
			if err := tx.dashboardEvent(now, j.ID, j.Worker, "task.created", ""); err != nil {
				return err
			}
		}
		var previousState, previousExecution, previousResult, previousWorker string
		var previousHold bool
		if known {
			previous := before.Tasks[i]
			previousState, previousExecution, previousResult, previousWorker = previous.State, previous.Execution, previous.Result.Ref, previous.Worker
			previousHold = previous.Hold
		}
		reviewChanged := known && j.Loop != nil && j.Loop.changedFrom(before.Tasks[i].Loop)
		schedulingChanged := known && before.Tasks[i].SchedulingRevision != j.SchedulingRevision
		if !known || reviewChanged || schedulingChanged || previousState != j.State || previousResult != j.Result.Ref || previousHold != j.Hold || previousExecution != j.Execution || previousWorker != j.Worker || before.Tasks[i].AckedRef != j.AckedRef || before.Tasks[i].PlanRef != j.PlanRef || before.Tasks[i].Reason != j.Reason {
			j.Changed = tx.DashboardVersion
		}
		if schedulingChanged {
			if err := tx.dashboardEvent(now, j.ID, j.Worker, "task.updated", "Queued task scheduling changed"); err != nil {
				return err
			}
		}
		if previousExecution != j.Execution || previousWorker != "" && j.Worker == "" {
			j.DashboardAssigned, j.DashboardStarted, j.DashboardFinished = 0, 0, 0
		}
		if j.Result.Ref != "" && j.Result.Ref != previousResult {
			if err := tx.dashboardEvent(now, j.ID, j.Worker, "task.submitted", short(j.Result.Commit, 12)); err != nil {
				return err
			}
		}
		if previousState != j.State {
			if dashboardFinal(j.State) {
				j.DashboardFinished = now
				observedFinish = true
			} else {
				j.DashboardFinished = 0
			}
			if j.State == "assigned" && j.DashboardAssigned == 0 {
				j.DashboardAssigned = now
			}
			if j.State == "running" && j.DashboardStarted == 0 {
				j.DashboardStarted = now
			}
			if known || j.State != "waiting" {
				detail := j.Reason
				if j.State == "done" && j.AppliedCommit != "" {
					detail = short(j.AppliedCommit, 12)
				}
				if err := tx.dashboardEvent(now, j.ID, j.Worker, "task."+j.State, detail); err != nil {
					return err
				}
			}
		}
		if previousHold != j.Hold {
			kind := "task.released"
			if j.Hold {
				kind = "task.held"
			}
			if err := tx.dashboardEvent(now, j.ID, j.Worker, kind, j.Reason); err != nil {
				return err
			}
		}
		allFinished = allFinished && j.finished()
	}
	prevDiscs := make(map[string]string, len(before.Discussions))
	for _, d := range before.Discussions {
		prevDiscs[d.ID] = d.State
	}
	for _, d := range tx.Discussions {
		if d.live() {
			allFinished = false
		} else if discussionStateLive(prevDiscs[d.ID]) {
			observedFinish = true
		}
	}
	if !allFinished {
		tx.DashboardFinished = 0
	} else if observedFinish {
		tx.DashboardFinished = now
	}

	members := make(map[string]int, len(before.Members))
	for i, a := range before.Members {
		members[a.ID] = i
	}
	for _, a := range tx.Members {
		if a.Parent == "" {
			continue
		}
		i, known := members[a.ID]
		if known {
			previous := before.Members[i]
			if previous.Active == a.Active && previous.Title == a.Title && previous.Block == a.Block &&
				previous.Current == a.Current && previous.Turn == a.Turn && previous.Starting == a.Starting &&
				previous.Online == a.Online && previous.Busy == a.Busy && previous.Held == a.Held &&
				previous.Session == a.Session && previous.Parent == a.Parent && previous.TakenOver == a.TakenOver {
				continue
			}
			a.DashboardUpdated = now
			a.DashboardRevision = tx.DashboardVersion
			if previous.Starting == a.Starting && previous.Online == a.Online && previous.Busy == a.Busy && previous.Held == a.Held {
				continue
			}
		} else {
			a.DashboardUpdated = now
			a.DashboardRevision = tx.DashboardVersion
			if !a.Starting && !a.Online {
				continue
			}
		}
		kind := dashboardWorkerEvent(a)
		if err := tx.dashboardEvent(now, a.Active, a.ID, kind, ""); err != nil {
			return err
		}
	}
	return nil
}

func dashboardFinal(state string) bool {
	return state == "done" || state == "failed" || state == "cancelled"
}

func dashboardWorkerEvent(a *member) string {
	switch {
	case a.Starting:
		return "worker.starting"
	case !a.Online:
		return "worker.offline"
	case a.Held:
		return "worker.held"
	case a.Busy:
		return "worker.working"
	default:
		return "worker.idle"
	}
}

func (tx *transaction) dashboardEvent(at int64, taskID, workerID, kind, text string) error {
	_, err := tx.db.Exec(`INSERT INTO dashboard_events(team, happened, task, worker, kind, detail)
		VALUES(?, ?, ?, ?, ?, ?)`, tx.ID, at, taskID, workerID, kind, short(text, 640))
	return err
}

func (tx *transaction) dashboardMessageEvent(m message) error {
	if m.Task == "" {
		return nil
	}
	switch m.Kind {
	case "task.overlap", "artifact.published", "task.reply_required", "worker.needs_input":
		return tx.dashboardEvent(time.Now().Unix(), m.Task, m.From, m.Kind, m.Text)
	case "message.question", "message.reply", "decision.request", "decision.response":
		worker := m.From
		if a := tx.member(worker); a != nil && a.Parent == "" {
			worker = m.To
		}
		return tx.dashboardEvent(time.Now().Unix(), m.Task, worker, m.Kind, "")
	default:
		return nil
	}
}
