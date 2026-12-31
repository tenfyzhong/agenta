package bus

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/tenfyzhong/agenta/internal/board"
)

type chatSortEntry struct {
	msg      board.ChatMessage
	phase    int
	subOrder int
}

type resultSummaryRow struct {
	body   string
	gitSHA string
}

func projectTeamChat(ctx context.Context, db *sql.Tx, t *team) ([]board.ChatMessage, error) {
	members := make(map[string]*member, len(t.Members))
	for _, m := range t.Members {
		members[m.ID] = m
	}
	tasks := make(map[string]*task, len(t.Tasks))
	for _, j := range t.Tasks {
		tasks[j.ID] = j
	}
	participantKeys := make(map[string]string)
	for _, d := range t.Discussions {
		for _, p := range d.Participants {
			if p.Member != "" && p.Key != "" {
				participantKeys[p.Member] = p.Key
			}
		}
	}
	actorLabel := func(id string) (name, provider, role string) {
		m := members[id]
		if m == nil {
			if id == "" {
				return "", "", ""
			}
			return id, "", ""
		}
		if m.Parent == "" {
			return cmp.Or(strings.TrimSpace(t.MainAgent), "Main"), strings.TrimSpace(t.MainAgent), "Main"
		}
		if key := participantKeys[m.ID]; key != "" {
			return key, m.Provider, m.Role
		}
		return cmp.Or(m.Role, m.Worker, m.Provider, m.ID), m.Provider, m.Role
	}

	// Load bounded result summaries for this team in one query.
	results := make(map[string]resultSummaryRow)
	resRows, err := db.QueryContext(ctx, `SELECT ref, body, git_sha FROM results WHERE team=?`, t.ID)
	if err != nil {
		return nil, err
	}
	for resRows.Next() {
		var ref, body, sha string
		if err := resRows.Scan(&ref, &body, &sha); err != nil {
			_ = resRows.Close()
			return nil, err
		}
		results[ref] = resultSummaryRow{body: body, gitSHA: sha}
	}
	if err := resRows.Err(); err != nil {
		_ = resRows.Close()
		return nil, err
	}
	if err := resRows.Close(); err != nil {
		return nil, err
	}

	var entries []chatSortEntry

	// 1. Project persisted bus messages (delegate assignments, results, direct
	// peer/root messages and replies). Skip boilerplate task.assign messages for
	// discussion turns because discussions project topic + guidance directly.
	msgRows, err := db.QueryContext(ctx, `SELECT seq, id, sender, recipient, task, kind, body, created
		FROM messages
		WHERE team=? AND kind IN ('task.assign','task.result','task.review','message.question','message.send','message.reply','decision.request','decision.response')
		ORDER BY seq DESC LIMIT ?`, t.ID, dashboardChatLimit)
	if err != nil {
		return nil, err
	}
	type rawMsg struct {
		seq                                      int64
		id, sender, recipient, taskID, kind, txt string
		created                                  int64
	}
	var rawMsgs []rawMsg
	for msgRows.Next() {
		var rm rawMsg
		if err := msgRows.Scan(&rm.seq, &rm.id, &rm.sender, &rm.recipient, &rm.taskID, &rm.kind, &rm.txt, &rm.created); err != nil {
			_ = msgRows.Close()
			return nil, err
		}
		rawMsgs = append(rawMsgs, rm)
	}
	if err := msgRows.Err(); err != nil {
		_ = msgRows.Close()
		return nil, err
	}
	if err := msgRows.Close(); err != nil {
		return nil, err
	}
	slices.Reverse(rawMsgs)

	for _, rm := range rawMsgs {
		j := tasks[rm.taskID]
		if rm.kind == "task.assign" && j != nil && j.Discussion != "" {
			continue
		}
		sName, sProv, sRole := actorLabel(rm.sender)
		rName, _, _ := actorLabel(rm.recipient)
		cm := board.ChatMessage{
			ID:             rm.id,
			Seq:            rm.seq,
			Time:           rm.created,
			Sender:         rm.sender,
			SenderName:     sName,
			SenderProvider: sProv,
			SenderRole:     sRole,
			Recipient:      rm.recipient,
			RecipientName:  rName,
			TaskID:         rm.taskID,
		}
		if j != nil {
			cm.Title = j.dashboardTitle()
			cm.DiscussionID = j.Discussion
			cm.Round = j.DiscussionRound
		}
		switch rm.kind {
		case "task.assign":
			cm.Kind = "assign"
			cm.Summary = truncateUTF8(strings.TrimSpace(rm.txt), maxChatSummaryBytes)
			if j != nil {
				cm.DocRef = j.Assignment
			}
		case "task.result", "task.review":
			cm.Kind = "result"
			cm.DocRef = rm.txt
			if r, ok := results[rm.txt]; ok {
				cm.Summary = truncateUTF8(strings.TrimSpace(r.body), maxChatSummaryBytes)
				cm.Commit = r.gitSHA
			}
			if j != nil {
				cm.State = j.State
				if cm.Summary == "" {
					cm.Summary = j.Result.Summary
				}
				if cm.Commit == "" {
					cm.Commit = j.effectiveCommit()
				}
			}
		case "message.reply", "decision.response":
			cm.Kind = "reply"
			cm.Summary = truncateUTF8(strings.TrimSpace(rm.txt), maxChatSummaryBytes)
		default:
			cm.Kind = "message"
			cm.Summary = truncateUTF8(strings.TrimSpace(rm.txt), maxChatSummaryBytes)
		}
		entries = append(entries, chatSortEntry{msg: cm, phase: 2})
	}

	// 2. Project discussion topics, root steering guidance, and completed turns.
	for _, d := range t.Discussions {
		ownerName, ownerProv, ownerRole := actorLabel(d.Owner)
		targetID, targetName := "room", "Room"
		if len(d.Participants) == 1 {
			p := d.Participants[0]
			targetID = p.Member
			targetName = p.Key
		}
		if d.TopicRef != "" {
			entries = append(entries, chatSortEntry{
				msg: board.ChatMessage{
					ID:             "topic:" + d.ID,
					Time:           d.CreatedAt,
					Kind:           "topic",
					Sender:         d.Owner,
					SenderName:     ownerName,
					SenderProvider: ownerProv,
					SenderRole:     ownerRole,
					Recipient:      targetID,
					RecipientName:  targetName,
					DiscussionID:   d.ID,
					Title:          d.Title,
					Summary:        d.Title,
					DocRef:         d.TopicRef,
				},
				phase: 1,
			})
		}
		for _, g := range d.Guidance {
			entries = append(entries, chatSortEntry{
				msg: board.ChatMessage{
					ID:             "guide:" + g.Ref,
					Time:           g.CreatedAt,
					Kind:           "guidance",
					Sender:         d.Owner,
					SenderName:     ownerName,
					SenderProvider: ownerProv,
					SenderRole:     ownerRole,
					Recipient:      targetID,
					RecipientName:  targetName,
					DiscussionID:   d.ID,
					Round:          g.BeforeRound,
					Title:          fmt.Sprintf("%s — Guidance (R%d)", d.Title, g.BeforeRound),
					DocRef:         g.Ref,
				},
				phase: 10 + g.BeforeRound*10,
			})
		}
		for _, rd := range d.Rounds {
			for _, turn := range rd.Turns {
				if turn.State != "done" {
					continue
				}
				var memberID string
				if p := d.participant(turn.Participant); p != nil {
					memberID = p.Member
				}
				sName, sProv, sRole := actorLabel(memberID)
				if sName == "" {
					sName = turn.Participant
				}
				recipID, recipName := "room", "Room"
				if len(d.Participants) == 1 {
					recipID, recipName = d.Owner, ownerName
				}
				entries = append(entries, chatSortEntry{
					msg: board.ChatMessage{
						ID:             "turn:" + turn.Task,
						Time:           turn.CompletedAt,
						Kind:           "result",
						Sender:         memberID,
						SenderName:     sName,
						SenderProvider: sProv,
						SenderRole:     sRole,
						Recipient:      recipID,
						RecipientName:  recipName,
						TaskID:         turn.Task,
						DiscussionID:   d.ID,
						Round:          rd.Round,
						Stance:         turn.Stance,
						State:          "done",
						Title:          fmt.Sprintf("%s R%d", d.Title, rd.Round),
						Summary:        truncateUTF8(strings.TrimSpace(turn.Summary), maxChatSummaryBytes),
						DocRef:         turn.ResultRef,
					},
					phase:    10 + rd.Round*10 + 5,
					subOrder: turn.CompletedOrder,
				})
			}
		}
	}

	slices.SortStableFunc(entries, func(a, b chatSortEntry) int {
		if c := cmp.Compare(a.msg.Time, b.msg.Time); c != 0 {
			return c
		}
		if a.msg.Seq > 0 && b.msg.Seq > 0 {
			if c := cmp.Compare(a.msg.Seq, b.msg.Seq); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(a.phase, b.phase); c != 0 {
			return c
		}
		if c := cmp.Compare(a.subOrder, b.subOrder); c != 0 {
			return c
		}
		return cmp.Compare(a.msg.ID, b.msg.ID)
	})

	chat := make([]board.ChatMessage, 0, len(entries)+len(t.Tasks))
	for _, entry := range entries {
		chat = append(chat, entry.msg)
	}

	// 3. Append live status bubbles for currently active/unfinished tasks and
	// 1v1 discussions waiting for root reply.
	var statuses []board.ChatMessage
	for _, j := range t.Tasks {
		switch j.State {
		case "waiting", "paused", "preparing", "assigned", "running", "blocked", "failed", "awaiting_result", "awaiting_plan", "awaiting_children", "integration_blocked", "stale":
			sName, sProv, sRole := actorLabel(j.Worker)
			if sName == "" && j.ParticipantKey != "" {
				sName = j.ParticipantKey
			}
			statuses = append(statuses, board.ChatMessage{
				ID:             "status:" + j.ID,
				Time:           cmp.Or(j.DashboardStarted, j.DashboardAssigned, j.DashboardCreated),
				Kind:           "status",
				Sender:         j.Worker,
				SenderName:     sName,
				SenderProvider: sProv,
				SenderRole:     sRole,
				TaskID:         j.ID,
				DiscussionID:   j.Discussion,
				Round:          j.DiscussionRound,
				State:          j.State,
				Title:          j.dashboardTitle(),
				Summary:        j.Reason,
			})
		}
	}
	for _, d := range t.Discussions {
		if d.State == discussionStateAwaitingReply {
			ownerName, ownerProv, ownerRole := actorLabel(d.Owner)
			statuses = append(statuses, board.ChatMessage{
				ID:             "status:disc:" + d.ID,
				Time:           d.UpdatedAt,
				Kind:           "status",
				Sender:         d.Owner,
				SenderName:     ownerName,
				SenderProvider: ownerProv,
				SenderRole:     ownerRole,
				DiscussionID:   d.ID,
				Round:          d.CurrentRound,
				State:          d.State,
				Title:          d.Title,
				Summary:        "Waiting for main agent reply (discuss.continue or discuss.conclude)",
			})
		}
	}
	slices.SortStableFunc(statuses, func(a, b board.ChatMessage) int {
		return cmp.Or(cmp.Compare(a.Time, b.Time), cmp.Compare(a.ID, b.ID))
	})
	chat = append(chat, statuses...)
	return chat, nil
}
