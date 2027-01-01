package bus

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tenfyzhong/agenta/internal/board"
)

const maxChatStatusRows = 64

// chatSortKey defines a strict, total, transitive ordering across mixed SQLite
// messages, causal discussion events (with AfterSeq/SubSeq), and legacy
// discussion records (anchored monotonically onto the message timeline).
type chatSortKey struct {
	AfterSeq   int64  `json:"a"`
	IsDisc     int    `json:"d"`
	HasSubSeq  int    `json:"h"`
	SubSeq     int64  `json:"s"`
	LegacyTime int64  `json:"t"`
	Phase      int    `json:"p"`
	SubOrder   int    `json:"o"`
	ID         string `json:"i"`
}

func makeMessageSortKey(seq, created int64, id string) chatSortKey {
	return chatSortKey{AfterSeq: seq, IsDisc: 0, ID: id}
}

func makeDiscussionSortKey(afterSeq, subSeq, created int64, phase, subOrder int, id string) chatSortKey {
	return chatSortKey{
		AfterSeq:  afterSeq,
		IsDisc:    1,
		HasSubSeq: 1,
		SubSeq:    subSeq,
		Phase:     phase,
		SubOrder:  subOrder,
		ID:        id,
	}
}

func makeLegacyDiscussionSortKey(anchoredSeq, created int64, phase, subOrder int, id string) chatSortKey {
	return chatSortKey{
		AfterSeq:   anchoredSeq,
		IsDisc:     1,
		HasSubSeq:  0,
		LegacyTime: created,
		Phase:      phase,
		SubOrder:   subOrder,
		ID:         id,
	}
}

func compareChatSortKey(a, b chatSortKey) int {
	return cmp.Or(
		cmp.Compare(a.AfterSeq, b.AfterSeq),
		cmp.Compare(a.IsDisc, b.IsDisc),
		cmp.Compare(a.HasSubSeq, b.HasSubSeq),
		cmp.Compare(a.SubSeq, b.SubSeq),
		cmp.Compare(a.LegacyTime, b.LegacyTime),
		cmp.Compare(a.Phase, b.Phase),
		cmp.Compare(a.SubOrder, b.SubOrder),
		cmp.Compare(a.ID, b.ID),
	)
}

func encodeChatCursor(k chatSortKey) string {
	raw, err := json.Marshal(k)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeChatCursor(cursor string) (chatSortKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return chatSortKey{}, errors.New("invalid chat cursor")
	}
	var k chatSortKey
	if err := json.Unmarshal(raw, &k); err != nil {
		return chatSortKey{}, errors.New("invalid chat cursor")
	}
	return k, nil
}

type chatSortEntry struct {
	msg        board.ChatMessage
	key        chatSortKey
	needsBody  bool
	messageSeq int64
}

type resultSummaryRow struct {
	body   string
	gitSHA string
}

type bodyPreviewRow struct {
	preview      string
	trimmedBytes int
}

type chatPageResult struct {
	messages    []board.ChatMessage
	total       int
	statusTotal int
	hasMore     bool
	cursor      string
	hasNewer    bool
	nextCursor  string
}

// chatStatusPriority ranks status cards for the bounded live status window so
// reply-needed and actively running cards are never crowded out by queued or
// terminal failed tasks.
func chatStatusPriority(state string) int {
	switch state {
	case discussionStateAwaitingReply, awaitingPeerReply, "blocked", "awaiting_result", "awaiting_plan", "integration_blocked", "stale":
		return 0
	case "running", "assigned", "preparing", "awaiting_children":
		return 1
	case "waiting", "paused":
		return 2
	case "failed":
		return 3
	default:
		return 4
	}
}

func projectTeamChatPage(ctx context.Context, db *sql.Tx, t *team, taskID, before, after string, limit int, includeStatus bool) (chatPageResult, error) {
	if before != "" && after != "" {
		return chatPageResult{}, errors.New("specify either before or after cursor, not both")
	}
	if limit <= 0 || limit > dashboardChatLimit {
		limit = dashboardChatLimit
	}
	var hasBefore, hasAfter bool
	var beforeKey, afterKey chatSortKey
	if before != "" {
		k, err := decodeChatCursor(before)
		if err != nil {
			return chatPageResult{}, err
		}
		hasBefore = true
		beforeKey = k
	}
	if after != "" {
		k, err := decodeChatCursor(after)
		if err != nil {
			return chatPageResult{}, err
		}
		hasAfter = true
		afterKey = k
	}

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
		if d.Synthesizer != nil && d.Synthesizer.Member != "" && d.Synthesizer.Key != "" {
			if _, exists := participantKeys[d.Synthesizer.Member]; !exists {
				participantKeys[d.Synthesizer.Member] = d.Synthesizer.Key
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

	// Phase 1: Lightweight metadata scan only. Never read large message bodies
	// (up to 64 KiB each) for rows outside the selected page. Only task.result
	// task.review, and artifact.published store a short ref ID in body.
	msgRows, err := db.QueryContext(ctx, `SELECT m.seq, m.id, m.sender, m.recipient, m.task, m.kind,
		       CASE WHEN m.kind IN ('task.result','task.review','artifact.published') THEN m.body ELSE '' END,
		       m.created, m.depth, d.state, coalesce(peer.title,''), coalesce(peer.agent,''),
		       m.reply, coalesce(qw.state,''),
		       CASE WHEN m.kind IN ('session.message','session.reply') THEN coalesce(
		         link.state='connected' AND own.enabled=1 AND peer.enabled=1 AND own.team=m.team AND own.actor=m.recipient
		         AND own.key=coalesce(nullif(?,''),(SELECT key FROM identities WHERE team=m.team AND actor=m.recipient)), 0)
		       ELSE 1 END
		FROM messages m
		JOIN deliveries d USING(seq)
		LEFT JOIN session_mail sm ON sm.message=m.id
		LEFT JOIN session_endpoints peer ON peer.id=CASE WHEN m.kind='session.sent' THEN sm.recipient ELSE sm.sender END
		LEFT JOIN session_endpoints own ON own.id=sm.recipient
		LEFT JOIN session_links link ON link.id=sm.link
		LEFT JOIN question_waits qw ON qw.ref=m.id
		WHERE m.team=?
		  AND m.kind IN ('task.assign','task.result','task.review','message.question','message.send','message.reply','decision.request','decision.response','task.overlap','artifact.published',
		    'session.invited','session.connected','session.message','session.reply','session.sent','team.transfer_requested')
		  AND NOT (m.kind='task.assign' AND d.state='cancelled')
		ORDER BY m.seq ASC`, t.ControlKey, t.ID)
	if err != nil {
		return chatPageResult{}, err
	}
	type msgMeta struct {
		seq                                            int64
		id, sender, recipient, taskID, kind, resultRef string
		created                                        int64
		depth                                          int
		deliveryState, peerTitle, peerAgent            string
		reply, waitState                               string
		linkAllowsReply                                bool
	}
	type seqTime struct {
		seq        int64
		maxCreated int64
	}
	var rawMsgs []msgMeta
	var timeline []seqTime
	answered := make(map[string]bool)
	var maxCreated int64
	for msgRows.Next() {
		var rm msgMeta
		if err := msgRows.Scan(&rm.seq, &rm.id, &rm.sender, &rm.recipient, &rm.taskID, &rm.kind, &rm.resultRef, &rm.created,
			&rm.depth, &rm.deliveryState, &rm.peerTitle, &rm.peerAgent, &rm.reply, &rm.waitState, &rm.linkAllowsReply); err != nil {
			_ = msgRows.Close()
			return chatPageResult{}, err
		}
		rawMsgs = append(rawMsgs, rm)
		if rm.reply != "" && rm.deliveryState != "cancelled" {
			answered[rm.reply] = true
		}
		if rm.created > maxCreated {
			maxCreated = rm.created
		}
		timeline = append(timeline, seqTime{seq: rm.seq, maxCreated: maxCreated})
	}
	if err := msgRows.Err(); err != nil {
		_ = msgRows.Close()
		return chatPageResult{}, err
	}
	if err := msgRows.Close(); err != nil {
		return chatPageResult{}, err
	}

	anchorLegacySeq := func(ts int64) int64 {
		if len(timeline) == 0 || ts <= 0 {
			return 0
		}
		// Find the largest seq whose monotonic timestamp envelope is <= ts.
		lo, hi := 0, len(timeline)
		for lo < hi {
			mid := lo + (hi-lo)/2
			if timeline[mid].maxCreated <= ts {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		if lo == 0 {
			return 0
		}
		return timeline[lo-1].seq
	}

	var entries []chatSortEntry
	// Deduplicate task.review + task.result notices for the exact same
	// (taskID, resultRef) so accepted/integrated write results appear once
	// while keeping the original notice's Seq, Time, ID, and sort position.
	resultIndex := make(map[string]int)
	root := t.rootMember()

	for _, rm := range rawMsgs {
		j := tasks[rm.taskID]
		if rm.kind == "task.assign" && j != nil && j.Discussion != "" {
			continue
		}
		sName, sProv, sRole := actorLabel(rm.sender)
		rName, _, _ := actorLabel(rm.recipient)
		if rm.kind == "session.sent" {
			rName = cmp.Or(rm.peerTitle, rm.peerAgent, "Connected session")
		} else if strings.HasPrefix(rm.kind, "session.") {
			sName = cmp.Or(rm.peerTitle, rm.peerAgent, "Connected session")
			sProv = rm.peerAgent
		}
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
		if rm.linkAllowsReply {
			cm.ReplyRevision = t.replyActionRevision(root, rm.id, rm.recipient, rm.kind, rm.deliveryState, rm.depth)
		}
		if j != nil {
			cm.Title = j.dashboardTitle()
			cm.DiscussionID = j.Discussion
			cm.Round = j.DiscussionRound
		}
		if rm.kind == "message.question" || rm.kind == "decision.request" {
			wait := rm.waitState
			if wait == "" && answered[rm.id] {
				wait = "answered"
			}
			cm.DeliveryState = visibleQuestionStatus(wait, rm.deliveryState)
		}
		needsBody := false
		switch rm.kind {
		case "task.assign":
			cm.Kind = "assign"
			needsBody = true
			if j != nil && j.ReviewOf == "" {
				pinned := j.AssignmentRefs[rm.id]
				if pinned == "" {
					pinned = j.Assignment
				}
				cm.DocRef = pinned
				if doc, ok := t.Documents[pinned]; ok {
					baseTitle := cmp.Or(doc.Title, cm.Title)
					if v := t.PlanVersions[doc.PlanRef]; v != nil && v.Version > 0 {
						suffix := fmt.Sprintf(" (v%d)", v.Version)
						if !strings.HasSuffix(baseTitle, suffix) {
							baseTitle += suffix
						}
					}
					cm.Title = baseTitle
				}
			}
		case "task.result", "task.review":
			cm.Kind = "result"
			cm.DocRef = rm.resultRef
			if j != nil {
				cm.State = j.State
				if j.Result.Ref == rm.resultRef {
					cm.Summary = j.Result.Summary
					cm.Commit = j.effectiveCommit()
				}
			}
			dedupKey := rm.taskID + "\x00" + rm.resultRef
			if idx, exists := resultIndex[dedupKey]; exists {
				// Preserve original ID, Seq, Time, and causal position; only
				// enrich latest task state, commit SHA, and summary.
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
		case "message.reply", "decision.response", "session.reply":
			cm.Kind = "reply"
			needsBody = true
		case "artifact.published":
			cm.Kind = "message"
			cm.DocRef = rm.resultRef
			cm.Title = t.Documents[rm.resultRef].Title
			cm.Summary = "Published an intermediate artifact"
		case "team.transfer_requested":
			cm.Kind = "message"
			cm.Summary = "Team control transfer requested"
		default:
			cm.Kind = "message"
			needsBody = true
		}
		entries = append(entries, chatSortEntry{
			msg:        cm,
			key:        makeMessageSortKey(rm.seq, rm.created, cm.ID),
			needsBody:  needsBody,
			messageSeq: rm.seq,
		})
	}

	// Project discussion topics, root steering guidance, and completed turns.
	for _, d := range t.Discussions {
		ownerName, ownerProv, ownerRole := actorLabel(d.Owner)
		targetID, targetName := "room", "Room"
		if len(d.Participants) == 1 {
			p := d.Participants[0]
			targetID = p.Member
			targetName = p.Key
		}
		if d.TopicRef != "" {
			id := "topic:" + d.ID
			var key chatSortKey
			if d.TopicSubSeq > 0 {
				key = makeDiscussionSortKey(d.TopicAfterSeq, d.TopicSubSeq, d.CreatedAt, 1, 0, id)
			} else {
				key = makeLegacyDiscussionSortKey(anchorLegacySeq(d.CreatedAt), d.CreatedAt, 1, 0, id)
			}
			entries = append(entries, chatSortEntry{
				msg: board.ChatMessage{
					ID:             id,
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
				key: key,
			})
		}
		for _, g := range d.Guidance {
			id := "guide:" + g.Ref
			phase := 10 + g.BeforeRound*10
			var key chatSortKey
			if g.SubSeq > 0 {
				key = makeDiscussionSortKey(g.AfterSeq, g.SubSeq, g.CreatedAt, phase, 0, id)
			} else {
				key = makeLegacyDiscussionSortKey(anchorLegacySeq(g.CreatedAt), g.CreatedAt, phase, 0, id)
			}
			entries = append(entries, chatSortEntry{
				msg: board.ChatMessage{
					ID:             id,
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
				key: key,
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
				id := "turn:" + turn.Task
				phase := 10 + rd.Round*10 + 5
				var key chatSortKey
				if turn.SubSeq > 0 {
					key = makeDiscussionSortKey(turn.AfterSeq, turn.SubSeq, turn.CompletedAt, phase, turn.CompletedOrder, id)
				} else {
					key = makeLegacyDiscussionSortKey(anchorLegacySeq(turn.CompletedAt), turn.CompletedAt, phase, turn.CompletedOrder, id)
				}
				entries = append(entries, chatSortEntry{
					msg: board.ChatMessage{
						ID:             id,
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
					key: key,
				})
			}
		}
		allSyntheses := slices.Clone(d.SynthesisHistory)
		if d.Synthesis != nil {
			allSyntheses = append(allSyntheses, *d.Synthesis)
		}
		for _, syn := range allSyntheses {
			if syn.State != "done" {
				continue
			}
			sName, sProv, sRole := actorLabel(syn.Member)
			if sName == "" {
				sName = syn.Participant
			}
			id := "synthesis:" + syn.Task
			phase := 10 + syn.Round*10 + 8
			var key chatSortKey
			if syn.SubSeq > 0 {
				key = makeDiscussionSortKey(syn.AfterSeq, syn.SubSeq, syn.CompletedAt, phase, 0, id)
			} else {
				key = makeLegacyDiscussionSortKey(anchorLegacySeq(syn.CompletedAt), syn.CompletedAt, phase, 0, id)
			}
			entries = append(entries, chatSortEntry{
				msg: board.ChatMessage{
					ID:             id,
					Time:           syn.CompletedAt,
					Kind:           "result",
					Sender:         syn.Member,
					SenderName:     sName,
					SenderProvider: sProv,
					SenderRole:     sRole,
					Recipient:      d.Owner,
					RecipientName:  ownerName,
					TaskID:         syn.Task,
					DiscussionID:   d.ID,
					Round:          syn.Round,
					Stance:         "synthesis",
					State:          "done",
					Title:          fmt.Sprintf("%s Synthesis (R%d)", d.Title, syn.Round),
					Summary:        truncateUTF8(strings.TrimSpace(syn.Summary), maxChatSummaryBytes),
					DocRef:         syn.ResultRef,
				},
				key: key,
			})
		}
	}

	// Scope the canonical timeline before counting, paging or fetching bodies.
	// Keep the full timeline for causal ordering and reply state above.
	outside := func(msg board.ChatMessage) bool { return taskID != "" && msg.TaskID != taskID }
	entries = slices.DeleteFunc(entries, func(e chatSortEntry) bool { return outside(e.msg) })
	slices.SortFunc(entries, func(a, b chatSortEntry) int {
		return compareChatSortKey(a.key, b.key)
	})

	totalHistory := len(entries)
	var window []chatSortEntry
	var hasMore, hasNewer bool
	if hasAfter {
		start, found := slices.BinarySearchFunc(entries, afterKey, func(e chatSortEntry, target chatSortKey) int {
			return compareChatSortKey(e.key, target)
		})
		if found {
			start++
		}
		end := min(len(entries), start+limit)
		window = entries[start:end]
		hasMore = start > 0
		hasNewer = end < len(entries)
	} else {
		end := len(entries)
		if hasBefore {
			end, _ = slices.BinarySearchFunc(entries, beforeKey, func(e chatSortEntry, target chatSortKey) int {
				return compareChatSortKey(e.key, target)
			})
		}
		start := max(0, end-limit)
		window = entries[start:end]
		hasMore = start > 0
		hasNewer = end < len(entries)
	}
	var oldestCursor, nextCursor string
	if hasMore && len(window) > 0 {
		oldestCursor = encodeChatCursor(window[0].key)
	}
	if hasNewer && len(window) > 0 {
		nextCursor = encodeChatCursor(window[len(window)-1].key)
	}

	// Phase 2: Fetch bounded message previews and result summaries ONLY for
	// the exact rows selected in this page (at most `limit` rows).
	var needSeqs []int64
	var needRefs []string
	seenRef := make(map[string]bool)
	for i := range window {
		window[i].msg.Cursor = encodeChatCursor(window[i].key)
		entry := window[i]
		if entry.needsBody && entry.messageSeq > 0 {
			needSeqs = append(needSeqs, entry.messageSeq)
		}
		if entry.msg.Kind == "result" && entry.msg.DiscussionID == "" && entry.msg.DocRef != "" && !seenRef[entry.msg.DocRef] {
			seenRef[entry.msg.DocRef] = true
			needRefs = append(needRefs, entry.msg.DocRef)
		}
	}
	if len(needSeqs) > 0 {
		previews, err := queryMessageBodyPreviews(ctx, db, t.ID, needSeqs)
		if err != nil {
			return chatPageResult{}, err
		}
		for i := range window {
			if !window[i].needsBody {
				continue
			}
			if p, ok := previews[window[i].messageSeq]; ok {
				trimmed := strings.TrimSpace(p.preview)
				window[i].msg.Summary = truncateUTF8(trimmed, maxChatSummaryBytes)
				window[i].msg.Truncated = p.trimmedBytes > maxChatSummaryBytes || len(trimmed) > maxChatSummaryBytes
			}
		}
	}
	if len(needRefs) > 0 {
		results, err := queryResultSummaries(ctx, db, t.ID, needRefs)
		if err != nil {
			return chatPageResult{}, err
		}
		for i := range window {
			msg := &window[i].msg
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

	extraCap := 0
	if includeStatus {
		extraCap = min(len(t.Tasks), maxChatStatusRows)
	}
	chat := make([]board.ChatMessage, 0, len(window)+extraCap)
	for _, entry := range window {
		chat = append(chat, entry.msg)
	}

	totalStatuses := 0
	if includeStatus {
		var statuses []board.ChatMessage
		for _, j := range t.Tasks {
			switch j.State {
			case "waiting", "paused", "preparing", "assigned", "running", awaitingPeerReply, "blocked", "failed", "awaiting_result", "awaiting_plan", "awaiting_children", "integration_blocked", "stale":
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
		statuses = slices.DeleteFunc(statuses, outside)
		totalStatuses = len(statuses)
		if len(statuses) > maxChatStatusRows {
			// Select highest-priority and newest cards first so live working and
			// reply-needed cards survive overflow ahead of queued/failed items.
			slices.SortStableFunc(statuses, func(a, b board.ChatMessage) int {
				return cmp.Or(
					cmp.Compare(chatStatusPriority(a.State), chatStatusPriority(b.State)),
					cmp.Compare(b.Time, a.Time),
					cmp.Compare(b.ID, a.ID),
				)
			})
			statuses = statuses[:maxChatStatusRows]
		}
		// Always display the selected status cards in chronological order.
		slices.SortStableFunc(statuses, func(a, b board.ChatMessage) int {
			return cmp.Or(cmp.Compare(a.Time, b.Time), cmp.Compare(a.ID, b.ID))
		})
		chat = append(chat, statuses...)
	}
	return chatPageResult{
		messages:    chat,
		total:       totalHistory,
		statusTotal: totalStatuses,
		hasMore:     hasMore,
		cursor:      oldestCursor,
		hasNewer:    hasNewer,
		nextCursor:  nextCursor,
	}, nil
}

func queryMessageBodyPreviews(ctx context.Context, db *sql.Tx, teamID string, seqs []int64) (map[int64]bodyPreviewRow, error) {
	out := make(map[int64]bodyPreviewRow, len(seqs))
	const batchSize = 200
	for start := 0; start < len(seqs); start += batchSize {
		chunk := seqs[start:min(start+batchSize, len(seqs))]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(chunk)+2)
		args = append(args, maxChatSummaryBytes+1, teamID)
		for _, s := range chunk {
			args = append(args, s)
		}
		rows, err := db.QueryContext(ctx, `SELECT seq,
			       substr(ltrim(body, char(9,10,13,32)), 1, ?),
			       length(CAST(trim(body, char(9,10,13,32)) AS BLOB))
			FROM messages WHERE team=? AND seq IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var seq int64
			var preview string
			var trimmedBytes int
			if err := rows.Scan(&seq, &preview, &trimmedBytes); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[seq] = bodyPreviewRow{preview: preview, trimmedBytes: trimmedBytes}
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
