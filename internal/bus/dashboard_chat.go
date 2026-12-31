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

const maxChatStatusRows = 64

type chatSortEntry struct {
	msg       board.ChatMessage
	afterSeq  int64
	subSeq    int64
	hasCausal bool
	phase     int
	subOrder  int
}

type resultSummaryRow struct {
	body   string
	gitSHA string
}

func projectTeamChat(ctx context.Context, db *sql.Tx, t *team) ([]board.ChatMessage, int, bool, error) {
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

	// 1. Read non-cancelled user-visible bus messages. Cancelled task.assign
	// rows are withdrawn unclaimed handoff/redelivery attempts and never
	// represent distinct user messages. Discussion task.assign rows are also
	// filtered out before applying the unified chat window budget.
	msgRows, err := db.QueryContext(ctx, `SELECT m.seq, m.id, m.sender, m.recipient, m.task, m.kind, m.body, m.created
		FROM messages m
		JOIN deliveries d USING(seq)
		WHERE m.team=?
		  AND m.kind IN ('task.assign','task.result','task.review','message.question','message.send','message.reply','decision.request','decision.response')
		  AND NOT (m.kind='task.assign' AND d.state='cancelled')
		ORDER BY m.seq ASC`, t.ID)
	if err != nil {
		return nil, 0, false, err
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
			return nil, 0, false, err
		}
		rawMsgs = append(rawMsgs, rm)
	}
	if err := msgRows.Err(); err != nil {
		_ = msgRows.Close()
		return nil, 0, false, err
	}
	if err := msgRows.Close(); err != nil {
		return nil, 0, false, err
	}

	var entries []chatSortEntry
	// Deduplicate task.review + task.result notices for the exact same
	// (taskID, resultRef) so accepted/integrated write results appear once
	// with their latest state and commit SHA.
	resultIndex := make(map[string]int)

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
			trimmed := strings.TrimSpace(rm.txt)
			cm.Summary = truncateUTF8(trimmed, maxChatSummaryBytes)
			cm.Truncated = len(trimmed) > maxChatSummaryBytes
			if j != nil && j.ReviewOf == "" {
				if pinned := j.AssignmentRefs[rm.id]; pinned != "" {
					cm.DocRef = pinned
				} else {
					cm.DocRef = j.Assignment
				}
			}
		case "task.result", "task.review":
			cm.Kind = "result"
			cm.DocRef = rm.txt
			if j != nil {
				cm.State = j.State
				if j.Result.Ref == rm.txt {
					cm.Summary = j.Result.Summary
					cm.Commit = j.effectiveCommit()
				}
			}
			dedupKey := rm.taskID + "\x00" + rm.txt
			if idx, exists := resultIndex[dedupKey]; exists {
				// Update the existing result entry in place with latest notice
				// metadata without duplicating the agent reply.
				entries[idx].msg.Seq = cm.Seq
				entries[idx].msg.Time = max(entries[idx].msg.Time, cm.Time)
				if cm.State != "" {
					entries[idx].msg.State = cm.State
				}
				if cm.Commit != "" {
					entries[idx].msg.Commit = cm.Commit
				}
				if cm.Summary != "" {
					entries[idx].msg.Summary = cm.Summary
				}
				continue
			}
			resultIndex[dedupKey] = len(entries)
		case "message.reply", "decision.response":
			cm.Kind = "reply"
			trimmed := strings.TrimSpace(rm.txt)
			cm.Summary = truncateUTF8(trimmed, maxChatSummaryBytes)
			cm.Truncated = len(trimmed) > maxChatSummaryBytes
		default:
			cm.Kind = "message"
			trimmed := strings.TrimSpace(rm.txt)
			cm.Summary = truncateUTF8(trimmed, maxChatSummaryBytes)
			cm.Truncated = len(trimmed) > maxChatSummaryBytes
		}
		entries = append(entries, chatSortEntry{
			msg:       cm,
			afterSeq:  rm.seq,
			subSeq:    0,
			hasCausal: rm.seq > 0,
			phase:     2,
		})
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
				afterSeq:  d.TopicAfterSeq,
				subSeq:    d.TopicSubSeq,
				hasCausal: d.TopicSubSeq > 0,
				phase:     1,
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
				afterSeq:  g.AfterSeq,
				subSeq:    g.SubSeq,
				hasCausal: g.SubSeq > 0,
				phase:     10 + g.BeforeRound*10,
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
					afterSeq:  turn.AfterSeq,
					subSeq:    turn.SubSeq,
					hasCausal: turn.SubSeq > 0,
					phase:     10 + rd.Round*10 + 5,
					subOrder:  turn.CompletedOrder,
				})
			}
		}
	}

	slices.SortStableFunc(entries, func(a, b chatSortEntry) int {
		if a.hasCausal && b.hasCausal {
			if c := cmp.Compare(a.afterSeq, b.afterSeq); c != 0 {
				return c
			}
			if c := cmp.Compare(a.subSeq, b.subSeq); c != 0 {
				return c
			}
			return cmp.Compare(a.msg.ID, b.msg.ID)
		}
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

	totalHistory := len(entries)
	truncatedHistory := false
	if len(entries) > dashboardChatLimit {
		entries = entries[len(entries)-dashboardChatLimit:]
		truncatedHistory = true
	}

	// Load result summaries ONLY for the exact result refs in this bounded window.
	var needRefs []string
	seenRef := make(map[string]bool)
	for _, entry := range entries {
		if entry.msg.Kind == "result" && entry.msg.DiscussionID == "" && entry.msg.DocRef != "" && !seenRef[entry.msg.DocRef] {
			seenRef[entry.msg.DocRef] = true
			needRefs = append(needRefs, entry.msg.DocRef)
		}
	}
	if len(needRefs) > 0 {
		results, err := queryResultSummaries(ctx, db, t.ID, needRefs)
		if err != nil {
			return nil, 0, false, err
		}
		for i := range entries {
			msg := &entries[i].msg
			if msg.Kind != "result" || msg.DiscussionID != "" || msg.DocRef == "" {
				continue
			}
			if r, ok := results[msg.DocRef]; ok {
				if msg.Summary == "" || len(r.body) > 0 {
					msg.Summary = truncateUTF8(strings.TrimSpace(r.body), maxChatSummaryBytes)
				}
				if msg.Commit == "" {
					msg.Commit = r.gitSHA
				}
			}
		}
	}

	chat := make([]board.ChatMessage, 0, len(entries)+min(len(t.Tasks), maxChatStatusRows))
	for _, entry := range entries {
		chat = append(chat, entry.msg)
	}

	// 3. Append bounded live status bubbles for currently active/unfinished
	// tasks and 1v1 discussions waiting for root reply.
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
	if len(statuses) > maxChatStatusRows {
		statuses = statuses[:maxChatStatusRows]
	}
	chat = append(chat, statuses...)
	return chat, totalHistory, truncatedHistory, nil
}

func queryResultSummaries(ctx context.Context, db *sql.Tx, teamID string, refs []string) (map[string]resultSummaryRow, error) {
	out := make(map[string]resultSummaryRow, len(refs))
	const batchSize = 200
	for start := 0; start < len(refs); start += batchSize {
		chunk := refs[start:min(start+batchSize, len(refs))]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, teamID)
		for _, r := range chunk {
			args = append(args, r)
		}
		rows, err := db.QueryContext(ctx, `SELECT ref, body, git_sha FROM results WHERE team=? AND ref IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var ref, body, sha string
			if err := rows.Scan(&ref, &body, &sha); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[ref] = resultSummaryRow{body: body, gitSHA: sha}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
