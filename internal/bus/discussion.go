package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/delivery"
	"github.com/tenfyzhong/agenta/internal/markdown"
)

const (
	discussionModeParallel   = "parallel"
	discussionModeSequential = "sequential"
	discussionModeDebate     = "debate"

	discussionStateRunning       = "running"
	discussionStateAwaitingReply = "awaiting_reply"
	discussionStateConverged     = "converged"
	discussionStateMaxRounds     = "max_rounds"
	discussionStateBlocked       = "blocked"
	discussionStateConcluded     = "concluded"
	discussionStateCancelled     = "cancelled"

	maxDiscussionTopicBytes  = 32768
	maxDiscussionFocusBytes  = 2048
	maxDiscussionTotalRounds = 12
	maxCompiledTurnBodyBytes = 512 * 1024
)

type discussion struct {
	ID             string                  `json:"id"`
	Title          string                  `json:"title"`
	Owner          string                  `json:"owner"`
	Batch          string                  `json:"batch"`
	Mode           string                  `json:"mode"`
	State          string                  `json:"state"`
	Reason         string                  `json:"reason,omitempty"`
	PlanRef        string                  `json:"plan_ref,omitempty"`
	TopicRef       string                  `json:"topic_ref"`
	TopicAfterSeq  int64                   `json:"topic_after_seq,omitempty"`
	TopicSubSeq    int64                   `json:"topic_sub_seq,omitempty"`
	SummaryRef     string                  `json:"summary_ref,omitempty"`
	SummaryHistory []string                `json:"summary_history,omitempty"`
	CurrentRound   int                     `json:"current_round"`
	MaxRounds      int                     `json:"max_rounds"`
	Participants   []discussionParticipant `json:"participants"`
	Guidance       []discussionGuidance    `json:"guidance,omitempty"`
	Rounds         []discussionRound       `json:"rounds,omitempty"`
	CreatedAt      int64                   `json:"created_at"`
	UpdatedAt      int64                   `json:"updated_at"`
	FinishedAt     int64                   `json:"finished_at,omitempty"`
}

type discussionParticipant struct {
	Key    string `json:"key"`
	Member string `json:"member"`
	Queue  string `json:"queue"`
	Focus  string `json:"focus,omitempty"`
}

type discussionGuidance struct {
	BeforeRound int    `json:"before_round"`
	Ref         string `json:"ref"`
	PlanRef     string `json:"plan_ref,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	AfterSeq    int64  `json:"after_seq,omitempty"`
	SubSeq      int64  `json:"sub_seq,omitempty"`
}

type discussionRound struct {
	Round      int              `json:"round"`
	PlanRef    string           `json:"plan_ref,omitempty"`
	DocRef     string           `json:"doc_ref,omitempty"`
	Turns      []discussionTurn `json:"turns"`
	FinishedAt int64            `json:"finished_at,omitempty"`
}

type discussionTurn struct {
	Participant    string `json:"participant"`
	Task           string `json:"task"`
	State          string `json:"state"`
	Stance         string `json:"stance,omitempty"`
	Summary        string `json:"summary,omitempty"`
	ResultRef      string `json:"result_ref,omitempty"`
	CompletedAt    int64  `json:"completed_at,omitempty"`
	CompletedOrder int    `json:"completed_order,omitempty"`
	AfterSeq       int64  `json:"after_seq,omitempty"`
	SubSeq         int64  `json:"sub_seq,omitempty"`
}

func (tx *transaction) nextDiscussionOrder() (afterSeq, subSeq int64) {
	_ = tx.db.QueryRow(`SELECT coalesce(MAX(seq), 0) FROM messages WHERE team=?`, tx.ID).Scan(&afterSeq)
	tx.DiscussionSeq++
	return afterSeq, tx.DiscussionSeq
}

type discussionEventPayload struct {
	Discussion string `json:"discussion"`
	Title      string `json:"title"`
	Batch      string `json:"batch,omitempty"`
	State      string `json:"state"`
	Round      int    `json:"round"`
	MaxRounds  int    `json:"max_rounds"`
	Ref        string `json:"ref,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

func encodeDiscussionEvent(d *discussion, ref, reason string) string {
	payload := discussionEventPayload{
		Discussion: d.ID,
		Title:      d.Title,
		Batch:      d.Batch,
		State:      d.State,
		Round:      d.CurrentRound,
		MaxRounds:  d.MaxRounds,
		Ref:        cmp.Or(ref, d.SummaryRef, d.TopicRef),
		Reason:     reason,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return d.ID
	}
	return string(raw)
}

func decodeDiscussionEvent(t *team, raw string) (discussionEventPayload, bool) {
	if strings.HasPrefix(raw, "{") {
		var payload discussionEventPayload
		if err := json.Unmarshal([]byte(raw), &payload); err == nil && payload.Discussion != "" {
			return payload, true
		}
	}
	d := t.discussion(raw)
	if d == nil {
		return discussionEventPayload{}, false
	}
	return discussionEventPayload{
		Discussion: d.ID,
		Title:      d.Title,
		Batch:      d.Batch,
		State:      d.State,
		Round:      d.CurrentRound,
		MaxRounds:  d.MaxRounds,
		Ref:        cmp.Or(d.SummaryRef, d.TopicRef),
		Reason:     d.Reason,
	}, true
}

type discussionPeerInfo struct {
	Key           string `json:"key"`
	Focus         string `json:"focus,omitempty"`
	LatestStance  string `json:"latest_stance,omitempty"`
	LatestSummary string `json:"latest_summary,omitempty"`
}

type discussionDelivery struct {
	ID             string               `json:"id"`
	Title          string               `json:"title"`
	Round          int                  `json:"round"`
	MaxRounds      int                  `json:"max_rounds"`
	Mode           string               `json:"mode"`
	Participant    string               `json:"participant"`
	Focus          string               `json:"focus,omitempty"`
	AllowedStances []string             `json:"allowed_stances"`
	Peers          []discussionPeerInfo `json:"peers,omitempty"`
}

func discussionStateLive(state string) bool {
	return state == discussionStateRunning || state == discussionStateBlocked || state == discussionStateAwaitingReply
}

func (d *discussion) live() bool {
	return discussionStateLive(d.State)
}

func (d *discussion) open() bool {
	return d.State != discussionStateConcluded && d.State != discussionStateCancelled
}

func (t *team) liveTurnState(turn discussionTurn) (state, reason string) {
	if j := t.task(turn.Task); j != nil {
		return j.State, j.Reason
	}
	return turn.State, ""
}

func isBlockingTurnState(state string) bool {
	switch state {
	case "blocked", "failed", "awaiting_plan", "awaiting_result", "awaiting_children", "stale":
		return true
	}
	return false
}

// syncDiscussionState reconciles a live discussion's state and reason strictly
// from its current round's live turn states (Single Source of Truth).
func (tx *transaction) syncDiscussionState(d *discussion) {
	if d == nil || (d.State != discussionStateRunning && d.State != discussionStateBlocked) {
		return
	}
	rd := d.roundEntry(d.CurrentRound)
	if rd == nil {
		return
	}
	var blockingReason string
	for i := range rd.Turns {
		state, reason := tx.liveTurnState(rd.Turns[i])
		rd.Turns[i].State = state
		j := tx.task(rd.Turns[i].Task)
		unconfirmed := j != nil && tx.member(j.Worker).hasUnconfirmedLaunch(j)
		if blockingReason == "" && (isBlockingTurnState(state) || unconfirmed) {
			blockingReason = short(fmt.Sprintf("participant %s (%s) %s: %s", rd.Turns[i].Participant, rd.Turns[i].Task, state, reason), 640)
		}
	}
	now := time.Now().Unix()
	if blockingReason != "" {
		d.State = discussionStateBlocked
		d.Reason = blockingReason
		d.UpdatedAt = now
		return
	}
	if d.State == discussionStateBlocked {
		d.State = discussionStateRunning
		d.Reason = ""
		d.UpdatedAt = now
	}
}

func (d *discussion) participant(key string) *discussionParticipant {
	for i := range d.Participants {
		if d.Participants[i].Key == key {
			return &d.Participants[i]
		}
	}
	return nil
}

func (d *discussion) roundEntry(round int) *discussionRound {
	for i := range d.Rounds {
		if d.Rounds[i].Round == round {
			return &d.Rounds[i]
		}
	}
	return nil
}

// roundIsSequential is the Single Source of Truth for whether turns within a
// given round execute sequentially (later turns read earlier turns in the same
// round). In "debate" mode Round 1 runs in parallel (independent proposals to
// avoid anchoring) and Round 2+ runs sequentially for direct cross-examination.
func (d *discussion) roundIsSequential(round int) bool {
	return d.Mode == discussionModeSequential || (d.Mode == discussionModeDebate && round >= 2)
}

func (d *discussion) latestCompletedTurn(key string) *discussionTurn {
	for i := len(d.Rounds) - 1; i >= 0; i-- {
		for j := range d.Rounds[i].Turns {
			turn := &d.Rounds[i].Turns[j]
			if turn.Participant == key && turn.State == "done" {
				return turn
			}
		}
	}
	return nil
}

func (d *discussion) latestStance(key string) string {
	if turn := d.latestCompletedTurn(key); turn != nil && turn.Stance != "" {
		return turn.Stance
	}
	for i := len(d.Rounds) - 1; i >= 0; i-- {
		for _, turn := range d.Rounds[i].Turns {
			if turn.Participant == key && turn.Stance != "" {
				return turn.Stance
			}
		}
	}
	return ""
}

func (d *discussion) peerContext(selfKey string) []discussionPeerInfo {
	var peers []discussionPeerInfo
	for _, p := range d.Participants {
		if p.Key == selfKey {
			continue
		}
		info := discussionPeerInfo{Key: p.Key, Focus: p.Focus}
		if turn := d.latestCompletedTurn(p.Key); turn != nil {
			info.LatestStance = turn.Stance
			info.LatestSummary = short(turn.Summary, 240)
		}
		peers = append(peers, info)
	}
	return peers
}

func allowedStances(round int) []string {
	if round <= 1 {
		return []string{"propose", "agree", "concerns", "object"}
	}
	return []string{"agree", "revise", "concerns", "object"}
}

func (d *discussion) isRoundConverged(round int) bool {
	// Strict Round Unanimity applies only to multi-agent discussions (2..6).
	// Single-participant (1v1) discussions pause in awaiting_reply while
	// round < max_rounds and terminate in max_rounds at the limit.
	if len(d.Participants) < 2 {
		return false
	}
	rd := d.roundEntry(round)
	if rd == nil || len(rd.Turns) != len(d.Participants) {
		return false
	}
	if round < 2 && d.PlanRef == "" {
		return false
	}
	for _, turn := range rd.Turns {
		if turn.State != "done" || turn.Stance != "agree" {
			return false
		}
	}
	return true
}

func (t *team) discussion(id string) *discussion {
	for _, d := range t.Discussions {
		if d.ID == id {
			return d
		}
	}
	return nil
}

func (t *team) memberInOpenDiscussion(memberID string) bool {
	for _, d := range t.Discussions {
		if !d.open() {
			continue
		}
		for _, p := range d.Participants {
			if p.Member == memberID {
				return true
			}
		}
	}
	return false
}

func (tx *transaction) checkBindablePlan(ref string) error {
	if err := tx.checkPlan(ref); err != nil {
		return err
	}
	if v := tx.PlanVersions[ref]; v != nil && v.State == "superseded" {
		return callError("plan_superseded", "This plan version is no longer current.",
			"Use plan.history with plan_ref to select a current draft or approved version.")
	}
	return nil
}

func (tx *transaction) retireDiscussionNotices(d *discussion, kinds ...string) error {
	if len(kinds) == 0 {
		return nil
	}
	rows, err := tx.db.Query(selectMsg+` AND d.actor=? AND d.state='queued' AND m.kind LIKE 'discussion.%'`, tx.ID, d.Owner)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		m, err := scan(rows)
		if err != nil {
			_ = rows.Close()
			return err
		}
		if !slices.Contains(kinds, m.Kind) {
			continue
		}
		if ev, ok := decodeDiscussionEvent(tx.team, m.Text); ok && ev.Discussion == d.ID {
			ids = append(ids, m.ID)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, mid := range ids {
		if err := tx.setState(mid, "cancelled"); err != nil {
			return err
		}
	}
	return nil
}

func (tx *transaction) manageDiscussion(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method == "discuss.list" {
		return tx.listDiscussions(raw)
	}
	if tx.me.Parent != "" {
		return nil, errors.New("only the team root can manage discussions")
	}
	switch method {
	case "discuss.start":
		return tx.startDiscussion(ctx, raw)
	case "discuss.continue":
		return tx.continueDiscussion(raw)
	case "discuss.conclude":
		return tx.concludeDiscussion(raw)
	case "discuss.cancel":
		return tx.cancelDiscussion(raw)
	default:
		return nil, errors.New("unknown discussion method")
	}
}

func (tx *transaction) listDiscussions(raw json.RawMessage) (object, error) {
	var p struct{ After int64 }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.After < 0 {
		return nil, errors.New("invalid cursor")
	}
	items := make([]object, 0, len(tx.Discussions))
	for _, d := range tx.Discussions {
		items = append(items, tx.discussionSummaryItem(d))
	}
	start := min(p.After, int64(len(items)))
	end := min(start+20, int64(len(items)))
	out := object{"discussions": items[start:end]}
	if end < int64(len(items)) {
		out["cursor"] = end
	}
	return out, nil
}

func (tx *transaction) discussionSummaryItem(d *discussion) object {
	out := object{
		"id": d.ID, "title": d.Title, "state": d.State, "mode": d.Mode,
		"round": d.CurrentRound, "max_rounds": d.MaxRounds, "batch": d.Batch,
		"topic_ref": d.TopicRef, "created_at": d.CreatedAt, "updated_at": d.UpdatedAt,
	}
	if d.PlanRef != "" {
		out["plan_ref"] = d.PlanRef
	}
	if d.SummaryRef != "" {
		out["summary_ref"] = d.SummaryRef
	}
	if d.Reason != "" {
		out["reason"] = d.Reason
	}
	if d.FinishedAt != 0 {
		out["finished_at"] = d.FinishedAt
	}
	return out
}

type participantSpec struct {
	workerRequest
	Key   string `json:"key"`
	Focus string `json:"focus"`
}

func (tx *transaction) startDiscussion(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Title        string            `json:"title"`
		TeamTitle    string            `json:"team_title"`
		SessionTitle string            `json:"session_title"`
		Topic        string            `json:"topic"`
		PlanRef      string            `json:"plan_ref"`
		Mode         string            `json:"mode"`
		MaxRounds    int               `json:"max_rounds"`
		Participants []participantSpec `json:"participants"`
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if !delivery.ValidTitle(p.Title) {
		return nil, errors.New("supply title as a short public English summary of the discussion, 1-72 ASCII characters starting with a letter or digit")
	}
	if p.TeamTitle != "" {
		title := mainIdentityLabel(p.TeamTitle)
		if tx.me.Depth != 0 || title == "" {
			return nil, errors.New("only the root may supply a single-line team_title of up to 120 characters")
		}
		if tx.TeamTitle == "" && !tx.mainConflict {
			tx.TeamTitle = title
		}
	}
	if p.SessionTitle != "" {
		title := sessionTitle(p.SessionTitle)
		if tx.me.Depth != 0 || title == "" {
			return nil, errors.New("only the root may supply a single-line session_title of up to 120 characters")
		}
		if tx.SessionTitle == "" && !tx.mainConflict {
			tx.SessionTitle = title
		}
	}
	mode := cmp.Or(p.Mode, discussionModeParallel)
	if mode != discussionModeParallel && mode != discussionModeSequential && mode != discussionModeDebate {
		return nil, errors.New("mode must be debate, parallel, or sequential")
	}
	if p.PlanRef != "" {
		if err := tx.checkBindablePlan(p.PlanRef); err != nil {
			return nil, err
		}
	}
	if !utf8.ValidString(p.Topic) || strings.ContainsRune(p.Topic, 0) || len(p.Topic) > maxDiscussionTopicBytes {
		return nil, errors.New("topic must be valid UTF-8 up to 32768 bytes")
	}
	if p.PlanRef == "" && strings.TrimSpace(p.Topic) == "" {
		return nil, errors.New("provide topic or plan_ref")
	}
	maxRounds := p.MaxRounds
	if maxRounds == 0 {
		maxRounds = 3
	}
	minRounds := 2
	if p.PlanRef != "" || len(p.Participants) == 1 {
		minRounds = 1
	}
	if maxRounds < minRounds || maxRounds > 6 {
		return nil, fmt.Errorf("max_rounds must be between %d and 6", minRounds)
	}
	if len(p.Participants) < 1 || len(p.Participants) > 6 {
		return nil, errors.New("provide between 1 and 6 participants")
	}
	if tx.capacityUsed()+len(p.Participants) > 6 {
		return nil, errors.New("team limit is six workers")
	}

	seenKeys := make(map[string]bool, len(p.Participants))
	resolvedMembers := make([]member, 0, len(p.Participants))
	for _, spec := range p.Participants {
		if !markdown.ValidKey(spec.Key) || seenKeys[spec.Key] {
			return nil, fmt.Errorf("invalid or duplicate participant key %q", spec.Key)
		}
		if spec.Mode != "" && spec.Mode != "read" {
			return nil, fmt.Errorf("participant %q must run in read mode", spec.Key)
		}
		if !utf8.ValidString(spec.Focus) || strings.ContainsRune(spec.Focus, 0) || len(spec.Focus) > maxDiscussionFocusBytes {
			return nil, fmt.Errorf("participant %q focus must be valid UTF-8 at most %d bytes", spec.Key, maxDiscussionFocusBytes)
		}
		if !utf8.ValidString(spec.Role) || strings.ContainsRune(spec.Role, 0) {
			return nil, fmt.Errorf("participant %q role must be valid UTF-8 without NUL bytes", spec.Key)
		}
		spec.workerRequest.Mode = "read"
		m, err := spec.workerRequest.resolve(tx.Root)
		if err != nil {
			return nil, workerSelectionError(err)
		}
		if !utf8.ValidString(m.Role) || strings.ContainsRune(m.Role, 0) {
			return nil, fmt.Errorf("participant %q role must be valid UTF-8 without NUL bytes", spec.Key)
		}
		m.Mode = "read"
		if m.Role == "" {
			m.Role = spec.Key
		}
		seenKeys[spec.Key] = true
		resolvedMembers = append(resolvedMembers, m)
	}

	now := time.Now().Unix()
	discID := id("dc")
	batch := id("b")
	participants := make([]discussionParticipant, 0, len(p.Participants))
	participantReplies := make([]object, 0, len(p.Participants))
	for i, spec := range p.Participants {
		m := resolvedMembers[i]
		m.ID = id("a")
		m.Parent = tx.me.ID
		m.Depth = tx.me.Depth + 1
		m.Queue = id("q")
		m.Index = len(tx.Members) - 1
		tx.Members = append(tx.Members, &m)
		participants = append(participants, discussionParticipant{
			Key:    spec.Key,
			Member: m.ID,
			Queue:  m.Queue,
			Focus:  strings.TrimSpace(spec.Focus),
		})
		item := object{"key": spec.Key, "agent": m.ID, "queue": m.Queue}
		if spec.Focus != "" {
			item["focus"] = strings.TrimSpace(spec.Focus)
		}
		m.describeWorker(item)
		participantReplies = append(participantReplies, item)
	}

	topicRef := id("f")
	topicAfterSeq, topicSubSeq := tx.nextDiscussionOrder()
	d := &discussion{
		ID:            discID,
		Title:         p.Title,
		Owner:         tx.me.ID,
		Batch:         batch,
		Mode:          mode,
		State:         discussionStateRunning,
		PlanRef:       p.PlanRef,
		TopicRef:      topicRef,
		TopicAfterSeq: topicAfterSeq,
		TopicSubSeq:   topicSubSeq,
		CurrentRound:  1,
		MaxRounds:     maxRounds,
		Participants:  participants,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	topicBody := tx.formatDiscussionTopic(d, strings.TrimSpace(p.Topic))
	if err := tx.stageDiscussionDoc(document{
		Ref:        topicRef,
		Kind:       "discussion_topic",
		Key:        "topic",
		Title:      d.Title,
		Discussion: d.ID,
		Path:       filepath.Join("discussions", tx.ID, d.ID, topicRef, "topic.md"),
	}, topicBody); err != nil {
		return nil, err
	}

	tx.Discussions = append(tx.Discussions, d)
	tx.SessionCleanupAt = 0
	if err := tx.queueDiscussionRound(d, 1); err != nil {
		return nil, err
	}
	if err := tx.dashboardEvent(now, "", tx.me.ID, "discussion.started", fmt.Sprintf("%s (%d participants, %s, max %d rounds)", d.Title, len(d.Participants), d.Mode, d.MaxRounds)); err != nil {
		return nil, err
	}
	tx.dirty = true
	return tx.discussionReceipt(d, participantReplies), nil
}

func (tx *transaction) continueDiscussion(raw json.RawMessage) (any, error) {
	var p struct {
		Discussion string `json:"discussion"`
		Guidance   string `json:"guidance"`
		Rounds     int    `json:"rounds"`
		PlanRef    string `json:"plan_ref"`
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	d := tx.discussion(p.Discussion)
	if d == nil || d.Owner != tx.me.ID {
		return nil, errors.New("unknown discussion")
	}
	if d.State != discussionStateMaxRounds && d.State != discussionStateConverged && d.State != discussionStateAwaitingReply {
		return nil, errors.New("continue requires a discussion in awaiting_reply, max_rounds, or converged state")
	}
	if strings.TrimSpace(p.Guidance) == "" || !utf8.ValidString(p.Guidance) || strings.ContainsRune(p.Guidance, 0) || len(p.Guidance) > maxDiscussionTopicBytes {
		return nil, errors.New("guidance must be 1 to 32768 bytes of UTF-8 text")
	}
	newMaxRounds := d.MaxRounds
	if d.State == discussionStateAwaitingReply && p.Rounds == 0 && d.CurrentRound < d.MaxRounds {
		// Keep the existing round budget when replying within a 1v1 discussion.
	} else {
		rounds := p.Rounds
		if rounds == 0 {
			rounds = 2
		}
		if rounds < 1 || rounds > 3 || d.CurrentRound+rounds > maxDiscussionTotalRounds {
			return nil, fmt.Errorf("rounds must be 1 to 3 and total rounds cannot exceed %d", maxDiscussionTotalRounds)
		}
		newMaxRounds = d.CurrentRound + rounds
	}
	if p.PlanRef != "" {
		if err := tx.checkBindablePlan(p.PlanRef); err != nil {
			return nil, err
		}
		d.PlanRef = p.PlanRef
	}

	now := time.Now().Unix()
	nextRound := d.CurrentRound + 1
	guidanceRef := id("f")
	guidanceBody := tx.formatDiscussionGuidance(d, nextRound, strings.TrimSpace(p.Guidance), p.PlanRef)
	if err := tx.stageDiscussionDoc(document{
		Ref:        guidanceRef,
		Kind:       "discussion_guidance",
		Key:        fmt.Sprintf("guidance-r%d", nextRound),
		Title:      fmt.Sprintf("%s — Guidance before Round %d", d.Title, nextRound),
		Discussion: d.ID,
		Path:       filepath.Join("discussions", tx.ID, d.ID, guidanceRef, fmt.Sprintf("guidance-r%d.md", nextRound)),
	}, guidanceBody); err != nil {
		return nil, err
	}

	if err := tx.retireDiscussionNotices(d, "discussion.converged", "discussion.max_rounds", "discussion.turn_ready"); err != nil {
		return nil, err
	}
	if d.SummaryRef != "" {
		d.SummaryHistory = append(d.SummaryHistory, d.SummaryRef)
		d.SummaryRef = ""
	}
	guideAfterSeq, guideSubSeq := tx.nextDiscussionOrder()
	d.Guidance = append(d.Guidance, discussionGuidance{
		BeforeRound: nextRound,
		Ref:         guidanceRef,
		PlanRef:     p.PlanRef,
		CreatedAt:   now,
		AfterSeq:    guideAfterSeq,
		SubSeq:      guideSubSeq,
	})
	d.MaxRounds = newMaxRounds
	d.CurrentRound = nextRound
	d.State = discussionStateRunning
	d.Reason = ""
	d.FinishedAt = 0
	d.UpdatedAt = now
	if tx.capacityUsed() > 6 {
		return nil, errors.New("team limit is six workers")
	}
	if err := tx.queueDiscussionRound(d, nextRound); err != nil {
		return nil, err
	}
	if err := tx.dashboardEvent(now, "", tx.me.ID, "discussion.continued", fmt.Sprintf("%s -> round %d/%d", d.Title, d.CurrentRound, d.MaxRounds)); err != nil {
		return nil, err
	}
	tx.dirty = true
	return tx.discussionReceipt(d, nil), nil
}

func (tx *transaction) concludeDiscussion(raw json.RawMessage) (any, error) {
	var p struct{ Discussion string }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	d := tx.discussion(p.Discussion)
	if d == nil || d.Owner != tx.me.ID {
		return nil, errors.New("unknown discussion")
	}
	if d.State == discussionStateConcluded || d.State == discussionStateCancelled {
		return nil, errors.New("discussion is already closed")
	}
	if err := tx.cancelDiscussionTurns(d); err != nil {
		return nil, err
	}
	if err := tx.retireDiscussionNotices(d, "discussion.converged", "discussion.max_rounds", "discussion.blocked", "discussion.turn_ready"); err != nil {
		return nil, err
	}
	for _, part := range d.Participants {
		if m := tx.member(part.Member); m != nil {
			if m.Online {
				m.SessionClosed = true
			}
			m.clearResume(!m.Online)
		}
	}
	now := time.Now().Unix()
	d.State = discussionStateConcluded
	d.Reason = ""
	d.UpdatedAt = now
	d.FinishedAt = now
	summaryRef, err := tx.stageDiscussionSummary(d, "summary-concluded.md")
	if err != nil {
		return nil, err
	}
	if d.SummaryRef != "" {
		d.SummaryHistory = append(d.SummaryHistory, d.SummaryRef)
	}
	d.SummaryRef = summaryRef
	if err := tx.dashboardEvent(now, "", tx.me.ID, "discussion.concluded", d.Title); err != nil {
		return nil, err
	}
	tx.dirty = true
	return object{
		"discussion":   d.ID,
		"state":        d.State,
		"round":        d.CurrentRound,
		"summary_ref":  d.SummaryRef,
		"summary_path": tx.describe(d.SummaryRef).Path,
	}, nil
}

func (tx *transaction) cancelDiscussion(raw json.RawMessage) (any, error) {
	var p struct{ Discussion string }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	d := tx.discussion(p.Discussion)
	if d == nil || d.Owner != tx.me.ID {
		return nil, errors.New("unknown discussion")
	}
	if d.State == discussionStateConcluded || d.State == discussionStateCancelled {
		return nil, errors.New("discussion is already closed")
	}
	if err := tx.cancelDiscussionTurns(d); err != nil {
		return nil, err
	}
	if err := tx.retireDiscussionNotices(d, "discussion.converged", "discussion.max_rounds", "discussion.blocked", "discussion.turn_ready"); err != nil {
		return nil, err
	}
	for _, part := range d.Participants {
		if m := tx.member(part.Member); m != nil {
			if m.Online {
				m.SessionClosed = true
			}
			m.clearResume(!m.Online)
		}
	}
	now := time.Now().Unix()
	if d.SummaryRef != "" {
		d.SummaryHistory = append(d.SummaryHistory, d.SummaryRef)
		d.SummaryRef = ""
	}
	d.State = discussionStateCancelled
	d.Reason = ""
	d.UpdatedAt = now
	d.FinishedAt = now
	if err := tx.dashboardEvent(now, "", tx.me.ID, "discussion.cancelled", d.Title); err != nil {
		return nil, err
	}
	tx.dirty = true
	return object{"discussion": d.ID, "state": d.State, "round": d.CurrentRound}, nil
}

func (tx *transaction) cancelDiscussionTurns(d *discussion) error {
	for rIdx := range d.Rounds {
		for tIdx := range d.Rounds[rIdx].Turns {
			turn := &d.Rounds[rIdx].Turns[tIdx]
			j := tx.task(turn.Task)
			if j == nil || j.State == "done" || j.State == "cancelled" {
				continue
			}
			if err := tx.cancelTask(j); err != nil {
				return err
			}
			turn.State = "cancelled"
		}
	}
	return nil
}

func (tx *transaction) discussionReceipt(d *discussion, participants []object) object {
	cursor := tx.latestActorSeq(tx.me.ID)
	mode := tx.rootWakeMode()
	reply := object{
		"discussion":    d.ID,
		"batch":         d.Batch,
		"team":          tx.ID,
		"state":         d.State,
		"mode":          d.Mode,
		"round":         d.CurrentRound,
		"max_rounds":    d.MaxRounds,
		"topic_ref":     d.TopicRef,
		"cursor":        cursor,
		"wake_mode":     mode,
		"watch_command": fmt.Sprintf("agenta wait --team %s --after %d", tx.ID, cursor),
		"next":          rootDiscussionNext(mode, tx.MainAgent, d.ID),
	}
	if d.PlanRef != "" {
		reply["plan_ref"] = d.PlanRef
	}
	if len(participants) > 0 {
		reply["participants"] = participants
	}
	return reply
}

func rootDiscussionNext(mode, mainAgent, discID string) string {
	var wait string
	switch mode {
	case wakeModePush:
		wait = "Agenta will automatically wake this session when a turn is ready, converges, hits max_rounds, or blocks. End your turn without polling."
	case wakeModePluginWatch:
		wait = "Agenta will automatically wake this session after agenta install; end your turn without polling, or run watch_command if wake is unavailable."
	case wakeModeBackgroundWait:
		switch strings.ToLower(strings.TrimSpace(mainAgent)) {
		case "claude code", "claude":
			wait = "Run watch_command with --stream in Monitor, or run it once in a background shell without polling."
		default:
			wait = "Run watch_command once in the background and end your turn to wait for notification; do not poll."
		}
	default:
		wait = "Run watch_command once in the background if the shell notifies this session, otherwise once in the foreground without polling."
	}
	return fmt.Sprintf("%s On wake run agenta call receive, then inspect the summary with agenta call read '{\"ref\":\"%s\",\"view\":\"full\"}'. Critically evaluate all arguments instead of passively relaying them; challenge unresolved flaws or push for a cleaner unified design via discuss.continue on this same discussion ID (keeping the same session and team tab), and call discuss.conclude only once the best design is verified.", wait, discID)
}

func (tx *transaction) queueDiscussionRound(d *discussion, round int) error {
	rd := discussionRound{Round: round, PlanRef: d.PlanRef}
	d.Rounds = append(d.Rounds, rd)
	d.CurrentRound = round
	if d.roundIsSequential(round) {
		return tx.queueDiscussionTurn(d, len(d.Rounds)-1, 0)
	}
	for i := range d.Participants {
		if err := tx.queueDiscussionTurn(d, len(d.Rounds)-1, i); err != nil {
			return err
		}
	}
	return nil
}

func (tx *transaction) queueDiscussionTurn(d *discussion, roundIdx, participantIdx int) error {
	p := d.Participants[participantIdx]
	round := d.Rounds[roundIdx].Round
	turnTitle := discussionTurnTitle(d.Title, p.Key, round)
	instructions := tx.formatTurnInstructions(d, p, round)
	j := &task{
		ID:              id("t"),
		Key:             fmt.Sprintf("%s-r%d-%s", d.ID, round, p.Key),
		Title:           turnTitle,
		Description:     instructions,
		PlanRef:         d.Rounds[roundIdx].PlanRef,
		Queue:           p.Queue,
		Mode:            "read",
		Owner:           d.Owner,
		State:           "waiting",
		Batch:           d.Batch,
		Discussion:      d.ID,
		DiscussionRound: round,
		ParticipantKey:  p.Key,
	}
	if err := tx.bindTask(j, nil); err != nil {
		return err
	}
	tx.Tasks = append(tx.Tasks, j)
	d.Rounds[roundIdx].Turns = append(d.Rounds[roundIdx].Turns, discussionTurn{
		Participant: p.Key,
		Task:        j.ID,
		State:       "waiting",
	})
	return nil
}

func discussionTurnTitle(title, participant string, round int) string {
	suffix := fmt.Sprintf(" R%d %s", round, participant)
	maxPrefix := 72 - len(suffix)
	if maxPrefix < 1 {
		candidate := fmt.Sprintf("Discuss R%d %s", round, participant)
		if len(candidate) > 72 {
			candidate = candidate[:72]
		}
		return candidate
	}
	prefix := title
	if len(prefix) > maxPrefix {
		prefix = strings.TrimSpace(prefix[:maxPrefix])
	}
	candidate := prefix + suffix
	if delivery.ValidTitle(candidate) {
		return candidate
	}
	return fmt.Sprintf("Discussion R%d %s", round, participant)
}

func (tx *transaction) formatTurnInstructions(d *discussion, p discussionParticipant, round int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Discussion %s (%s) — R%d/%d (%s) as %q.\n", d.ID, d.Title, round, d.MaxRounds, d.Mode, p.Key)
	if p.Focus != "" {
		fmt.Fprintf(&b, "Focus: %s\n", short(p.Focus, 160))
	}
	peers := d.peerContext(p.Key)
	if len(peers) > 0 {
		var tags []string
		for _, peer := range peers {
			tag := peer.Key
			if peer.LatestStance != "" {
				tag += "[" + peer.LatestStance + "]"
			}
			tags = append(tags, tag)
		}
		fmt.Fprintf(&b, "Peers: %s (details in discussion.peers & required files).\n", strings.Join(tags, ", "))
	}
	b.WriteString("Read all required files first. Do NOT merely summarize or relay peer ideas: verify claims against the codebase (read-only), challenge weak assumptions/failure modes, and drive toward the single best, simplest design.\n")

	hasPeerTurnsToCritique := false
	if round > 1 && len(peers) > 0 {
		hasPeerTurnsToCritique = true
	} else if d.roundIsSequential(round) && len(peers) > 0 {
		if rd := d.roundEntry(round); rd != nil {
			for _, turn := range rd.Turns {
				if turn.State == "done" {
					hasPeerTurnsToCritique = true
					break
				}
			}
		}
	}

	if round == 1 {
		if d.PlanRef != "" {
			b.WriteString("Sections: ## Position & Plan Critique | ## Assumptions & Failure Modes | ## Key Questions to Challenge.\n")
		} else {
			b.WriteString("Sections: ## Position & Proposed Design | ## Assumptions & Failure Modes | ## Key Questions to Challenge.\n")
		}
		if hasPeerTurnsToCritique {
			b.WriteString("Also add ## Cross-Examination addressing earlier R1 peers by key.\n")
		}
		b.WriteString("Submit via complete with stance: propose, agree, concerns, or object. Use result.prepare for >2048B Markdown.")
		return b.String()
	}

	if len(d.Participants) == 1 {
		b.WriteString("Challenge weak assumptions in the latest guidance with codebase evidence instead of passively agreeing.\n")
	} else {
		b.WriteString("Sections: 1. ## Cross-Examination (critique each peer by key with codebase evidence; reject flaws, adopt stronger parts on merit) 2. ## Best Unified Design (head-to-head comparison, not a mashup) 3. ## Verdict.\n")
	}
	b.WriteString("Stance: \"agree\" ONLY if a design already on the table has zero material flaws and you add no new changes; \"revise\" if proposing any modified/unified design for peers to verify; \"concerns\"/\"object\" for open risks/flaws.\n")
	b.WriteString("Submit via complete with stance: agree, revise, concerns, or object. Use result.prepare for >2048B Markdown.")
	return b.String()
}

func (tx *transaction) validateDiscussionTurn(j *task, p report) error {
	if j.Discussion == "" {
		if p.Stance != "" {
			return errors.New("stance is only valid on discussion turns")
		}
		return nil
	}
	d := tx.discussion(j.Discussion)
	if d == nil || (d.State != discussionStateRunning && d.State != discussionStateBlocked) || j.DiscussionRound != d.CurrentRound {
		return errors.New("discussion is not active")
	}
	allowed := allowedStances(j.DiscussionRound)
	if !slices.Contains(allowed, p.Stance) {
		return callError(
			"stance_required",
			fmt.Sprintf("Discussion round %d requires stance to be one of: %s.", j.DiscussionRound, strings.Join(allowed, ", ")),
			"Submit via agenta call complete with delivery, summary, optional result_ref, and stance.",
		)
	}
	return nil
}

func (tx *transaction) advanceDiscussion(j *task) error {
	d := tx.discussion(j.Discussion)
	if d == nil {
		return nil
	}
	now := time.Now().Unix()
	d.UpdatedAt = now
	rd := d.roundEntry(j.DiscussionRound)
	if rd == nil {
		return nil
	}
	nextOrder := 0
	for _, turn := range rd.Turns {
		if turn.CompletedOrder > nextOrder {
			nextOrder = turn.CompletedOrder
		}
	}
	nextOrder++
	turnAfterSeq, turnSubSeq := tx.nextDiscussionOrder()
	for i := range rd.Turns {
		if rd.Turns[i].Task == j.ID {
			rd.Turns[i].State = "done"
			rd.Turns[i].Stance = j.Stance
			rd.Turns[i].Summary = j.Result.Summary
			rd.Turns[i].ResultRef = j.Result.Ref
			rd.Turns[i].CompletedAt = now
			rd.Turns[i].CompletedOrder = nextOrder
			rd.Turns[i].AfterSeq = turnAfterSeq
			rd.Turns[i].SubSeq = turnSubSeq
			break
		}
	}
	if err := tx.dashboardEvent(now, j.ID, j.Worker, "discussion.turn_done", fmt.Sprintf("R%d %s: %s", j.DiscussionRound, j.ParticipantKey, j.Stance)); err != nil {
		return err
	}
	tx.syncDiscussionState(d)
	if d.State != discussionStateRunning || j.DiscussionRound != d.CurrentRound {
		return nil
	}

	// Sequential rounds (sequential mode, or Round 2+ of debate mode): queue
	// the next participant in the current round if any remain.
	if d.roundIsSequential(rd.Round) && len(rd.Turns) < len(d.Participants) {
		roundIdx := len(d.Rounds) - 1
		return tx.queueDiscussionTurn(d, roundIdx, len(rd.Turns))
	}

	// Check whether all turns in the current round are complete.
	if len(rd.Turns) < len(d.Participants) {
		return nil
	}
	for _, turn := range rd.Turns {
		if turn.State != "done" {
			return nil
		}
	}

	// Compile the completed round document atomically.
	roundRef, err := tx.stageDiscussionRoundDoc(d, rd)
	if err != nil {
		return err
	}
	rd.DocRef = roundRef
	rd.FinishedAt = now

	// 1v1 discussions (Main Agent <-> 1 Sub-Agent) pause after each round so the
	// main agent can inspect the turn and reply via discuss.continue (reusing the
	// same worker session) or finish via discuss.conclude.
	if len(d.Participants) == 1 && rd.Round < d.MaxRounds {
		d.State = discussionStateAwaitingReply
		if err := tx.dashboardEvent(now, j.ID, d.Owner, "discussion.turn_ready", fmt.Sprintf("%s round %d/%d", d.Title, rd.Round, d.MaxRounds)); err != nil {
			return err
		}
		_, err = tx.emit(message{
			From:      j.Worker,
			To:        d.Owner,
			Kind:      "discussion.turn_ready",
			Task:      j.ID,
			Execution: j.Execution,
			Text:      encodeDiscussionEvent(d, rd.DocRef, ""),
		})
		return err
	}

	if d.isRoundConverged(rd.Round) || rd.Round >= d.MaxRounds {
		if d.isRoundConverged(rd.Round) {
			d.State = discussionStateConverged
		} else {
			d.State = discussionStateMaxRounds
		}
		d.FinishedAt = now
		summaryRef, err := tx.stageDiscussionSummary(d, fmt.Sprintf("summary-r%d.md", rd.Round))
		if err != nil {
			return err
		}
		d.SummaryRef = summaryRef
		eventKind := "discussion." + d.State
		if err := tx.dashboardEvent(now, "", d.Owner, eventKind, fmt.Sprintf("%s (round %d/%d)", d.Title, rd.Round, d.MaxRounds)); err != nil {
			return err
		}
		_, err = tx.emit(message{
			From:      d.Owner,
			To:        d.Owner,
			Kind:      eventKind,
			Task:      j.ID,
			Execution: j.Execution,
			Text:      encodeDiscussionEvent(d, d.SummaryRef, ""),
		})
		return err
	}

	if err := tx.dashboardEvent(now, "", d.Owner, "discussion.round_done", fmt.Sprintf("%s round %d/%d", d.Title, rd.Round, d.MaxRounds)); err != nil {
		return err
	}
	return tx.queueDiscussionRound(d, rd.Round+1)
}

func (tx *transaction) onDiscussionTurnFailed(j *task, state, reason string) error {
	d := tx.discussion(j.Discussion)
	if d == nil {
		return nil
	}
	now := time.Now().Unix()
	d.UpdatedAt = now
	if rd := d.roundEntry(j.DiscussionRound); rd != nil {
		for i := range rd.Turns {
			if rd.Turns[i].Task == j.ID {
				rd.Turns[i].State = state
				break
			}
		}
	}
	if (d.State != discussionStateRunning && d.State != discussionStateBlocked) || j.DiscussionRound != d.CurrentRound {
		return nil
	}
	tx.syncDiscussionState(d)
	turnReason := short(fmt.Sprintf("participant %s (%s) %s: %s", j.ParticipantKey, j.ID, state, reason), 640)
	if err := tx.dashboardEvent(now, j.ID, j.Worker, "discussion.blocked", turnReason); err != nil {
		return err
	}
	// Replace any prior still-queued discussion.blocked notice for this exact
	// (task, execution) so successive failures never leave stale recovery
	// instructions queued alongside the latest failure.
	if err := tx.updateQueuedNotice(j, d.Owner, "discussion.blocked", "", "cancelled"); err != nil {
		return err
	}
	_, err := tx.emit(message{
		From:      j.Worker,
		To:        d.Owner,
		Task:      j.ID,
		Execution: j.Execution,
		Kind:      "discussion.blocked",
		Text:      encodeDiscussionEvent(d, d.TopicRef, turnReason),
	})
	return err
}

func (tx *transaction) onDiscussionTurnRetried(j *task) {
	tx.syncDiscussionState(tx.discussion(j.Discussion))
}

func (t *team) discussionRequiredRefs(j *task) []string {
	d := t.discussion(j.Discussion)
	if d == nil {
		return nil
	}
	var refs []string
	add := func(ref string) {
		if ref != "" && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	if j.PlanRef != "" {
		if v := t.PlanVersions[j.PlanRef]; v != nil {
			add(j.PlanRef)
			for _, sRef := range v.Sources {
				key := t.Documents[sRef].Key
				if v.Files[markdown.GlobalSources+"/"+key+".md"] == sRef {
					add(sRef)
				}
			}
		}
	}
	add(d.TopicRef)
	for _, g := range d.Guidance {
		if g.BeforeRound <= j.DiscussionRound {
			add(g.Ref)
		}
	}
	for _, rd := range d.Rounds {
		if rd.Round < j.DiscussionRound {
			add(rd.DocRef)
		}
	}
	if d.roundIsSequential(j.DiscussionRound) {
		if rd := d.roundEntry(j.DiscussionRound); rd != nil {
			for _, turn := range rd.Turns {
				if turn.Task == j.ID {
					break
				}
				if turn.State == "done" {
					add(turn.ResultRef)
				}
			}
		}
	}
	return refs
}

func (t *team) discussionReferences(j *task) map[string]string {
	d := t.discussion(j.Discussion)
	if d == nil {
		return nil
	}
	refs := make(map[string]string)
	if j.PlanRef != "" {
		if v := t.PlanVersions[j.PlanRef]; v != nil {
			names := make([]string, 0, len(v.Files))
			keyCounts := make(map[string]int, len(v.Files))
			for name, ref := range v.Files {
				if ref == j.PlanRef {
					continue
				}
				doc := t.Documents[ref]
				if doc.Kind == "source" && v.Files[markdown.GlobalSources+"/"+doc.Key+".md"] == ref {
					continue
				}
				names = append(names, name)
				if doc.Key != "" {
					keyCounts[doc.Key]++
				}
			}
			slices.Sort(names)
			for _, name := range names {
				refs[name] = v.Files[name]
			}
			for _, name := range names {
				ref := v.Files[name]
				key := t.Documents[ref].Key
				if key != "" && keyCounts[key] == 1 && refs[key] == "" && !strings.HasPrefix(key, "turn/") {
					refs[key] = ref
				}
			}
		}
	}
	for _, rd := range d.Rounds {
		if rd.Round >= j.DiscussionRound {
			continue
		}
		for _, turn := range rd.Turns {
			if turn.ResultRef != "" {
				refs[fmt.Sprintf("turn/r%d/%s", rd.Round, turn.Participant)] = turn.ResultRef
			}
		}
	}
	return refs
}

func (tx *transaction) discussionDeliveryMeta(j *task) *discussionDelivery {
	d := tx.discussion(j.Discussion)
	if d == nil {
		return nil
	}
	var focus string
	if p := d.participant(j.ParticipantKey); p != nil {
		focus = p.Focus
	}
	return &discussionDelivery{
		ID:             d.ID,
		Title:          d.Title,
		Round:          j.DiscussionRound,
		MaxRounds:      d.MaxRounds,
		Mode:           d.Mode,
		Participant:    j.ParticipantKey,
		Focus:          focus,
		AllowedStances: allowedStances(j.DiscussionRound),
		Peers:          d.peerContext(j.ParticipantKey),
	}
}

func (tx *transaction) stageDiscussionDoc(d document, body string) error {
	if err := markdown.ValidateString(body); err != nil {
		return err
	}
	tx.stage(d, body)
	return nil
}

func (tx *transaction) readDocBody(ref string) (string, error) {
	doc, ok := tx.Documents[ref]
	if !ok {
		return "", errors.New("unknown document")
	}
	if staged, ok := tx.files[doc.Path]; ok {
		return staged, nil
	}
	root, err := os.OpenRoot(tx.home)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	return markdown.Read(root, doc.Path, doc.Digest)
}

func (tx *transaction) formatDiscussionTopic(d *discussion, topic string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", d.Title)
	fmt.Fprintf(&b, "- Discussion ID: `%s`\n", d.ID)
	fmt.Fprintf(&b, "- Mode: `%s`\n", d.Mode)
	fmt.Fprintf(&b, "- Max rounds: `%d`\n", d.MaxRounds)
	if d.PlanRef != "" {
		fmt.Fprintf(&b, "- Plan reference: `%s`\n", d.PlanRef)
	}
	b.WriteString("\n## Participants\n\n")
	for _, p := range d.Participants {
		m := tx.member(p.Member)
		line := fmt.Sprintf("- **%s** (`%s`", p.Key, m.Provider)
		if m.Role != "" {
			line += ", role `" + m.Role + "`"
		}
		if m.Model != "" {
			line += ", model `" + m.Model + "`"
		}
		line += ")"
		if p.Focus != "" {
			line += " — " + p.Focus
		}
		b.WriteString(line + "\n")
	}
	if topic != "" {
		b.WriteString("\n## Topic\n\n")
		b.WriteString(topic + "\n")
	}
	return b.String()
}

func (tx *transaction) formatDiscussionGuidance(d *discussion, beforeRound int, guidance, planRef string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Steering Guidance before Round %d\n\n", beforeRound)
	fmt.Fprintf(&b, "- Discussion: `%s` (%s)\n", d.ID, d.Title)
	if planRef != "" {
		fmt.Fprintf(&b, "- Updated plan reference: `%s`\n", planRef)
	}
	b.WriteString("\n## Guidance\n\n")
	b.WriteString(guidance + "\n")
	return b.String()
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func (tx *transaction) stageDiscussionRoundDoc(d *discussion, rd *discussionRound) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s — Round %d\n\n", d.Title, rd.Round)
	fmt.Fprintf(&b, "- Discussion ID: `%s`\n", d.ID)
	fmt.Fprintf(&b, "- Round: `%d/%d`\n\n", rd.Round, d.MaxRounds)
	b.WriteString("## Stances\n\n")
	var openIssues []discussionTurn
	for _, turn := range rd.Turns {
		fmt.Fprintf(&b, "- **%s**: `%s` — %s (ref `%s`)\n", turn.Participant, turn.Stance, turn.Summary, turn.ResultRef)
		if turn.Stance != "agree" {
			openIssues = append(openIssues, turn)
		}
	}
	b.WriteString("\n## Debate Status\n\n")
	if d.isRoundConverged(rd.Round) {
		b.WriteString("- Unanimous agreement reached with zero remaining objections or unreviewed revisions.\n")
	} else if len(openIssues) == 0 {
		b.WriteString("- Round complete; awaiting cross-examination in the next round.\n")
	} else {
		b.WriteString("Active revisions, concerns, or objections to cross-examine next:\n")
		for _, turn := range openIssues {
			fmt.Fprintf(&b, "- **%s** (`%s`): %s\n", turn.Participant, turn.Stance, turn.Summary)
		}
	}
	for _, turn := range rd.Turns {
		fmt.Fprintf(&b, "\n## %s (`%s`)\n\n", turn.Participant, turn.Stance)
		body, err := tx.readDocBody(turn.ResultRef)
		if err != nil {
			return "", err
		}
		if len(body) > maxCompiledTurnBodyBytes {
			body = truncateUTF8(body, maxCompiledTurnBodyBytes) + fmt.Sprintf("\n\n… (truncated; read full response via ref `%s`)", turn.ResultRef)
		}
		b.WriteString(strings.TrimRight(body, "\n") + "\n")
	}
	ref := id("f")
	if err := tx.stageDiscussionDoc(document{
		Ref:        ref,
		Kind:       "discussion_round",
		Key:        fmt.Sprintf("round-%d", rd.Round),
		Title:      fmt.Sprintf("%s — Round %d", d.Title, rd.Round),
		Discussion: d.ID,
		Path:       filepath.Join("discussions", tx.ID, d.ID, ref, fmt.Sprintf("round-%d.md", rd.Round)),
	}, b.String()); err != nil {
		return "", err
	}
	return ref, nil
}

func (tx *transaction) stageDiscussionSummary(d *discussion, filename string) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s — Discussion Summary\n\n", d.Title)
	fmt.Fprintf(&b, "- Discussion ID: `%s`\n", d.ID)
	fmt.Fprintf(&b, "- Final state: `%s`\n", d.State)
	fmt.Fprintf(&b, "- Mode: `%s`\n", d.Mode)
	completedRounds := 0
	partialTurns := 0
	partialRound := 0
	for _, rd := range d.Rounds {
		if rd.FinishedAt != 0 {
			completedRounds++
		} else {
			for _, turn := range rd.Turns {
				if turn.State == "done" {
					partialTurns++
					partialRound = rd.Round
				}
			}
		}
	}
	fmt.Fprintf(&b, "- Rounds completed: `%d/%d`\n", completedRounds, d.MaxRounds)
	if partialTurns > 0 {
		fmt.Fprintf(&b, "- Partial progress: `%d/%d` turns completed in round `%d`\n", partialTurns, len(d.Participants), partialRound)
	}
	if d.PlanRef != "" {
		fmt.Fprintf(&b, "- Plan reference: `%s`\n", d.PlanRef)
	}
	if d.Reason != "" {
		fmt.Fprintf(&b, "- Reason: %s\n", d.Reason)
	}
	fmt.Fprintf(&b, "- Topic ref: `%s`\n", d.TopicRef)

	b.WriteString("\n## Stance Matrix\n\n")
	b.WriteString("| Participant |")
	for _, rd := range d.Rounds {
		fmt.Fprintf(&b, " R%d |", rd.Round)
	}
	b.WriteString("\n| --- |")
	for range d.Rounds {
		b.WriteString(" --- |")
	}
	b.WriteString("\n")
	for _, p := range d.Participants {
		fmt.Fprintf(&b, "| %s |", p.Key)
		for _, rd := range d.Rounds {
			cell := "—"
			for _, turn := range rd.Turns {
				if turn.Participant == p.Key {
					cell = cmp.Or(turn.Stance, turn.State)
					break
				}
			}
			fmt.Fprintf(&b, " %s |", cell)
		}
		b.WriteString("\n")
	}

	b.WriteString("\n## Evolution Across Rounds\n\n")
	for _, p := range d.Participants {
		var steps []string
		for _, rd := range d.Rounds {
			for _, turn := range rd.Turns {
				if turn.Participant == p.Key && turn.Stance != "" {
					steps = append(steps, fmt.Sprintf("R%d `%s`", rd.Round, turn.Stance))
					break
				}
			}
		}
		if len(steps) == 0 {
			fmt.Fprintf(&b, "- **%s**: no completed turns\n", p.Key)
		} else {
			fmt.Fprintf(&b, "- **%s**: %s\n", p.Key, strings.Join(steps, " -> "))
		}
	}

	b.WriteString("\n## Latest Positions\n\n")
	var unresolved []discussionTurn
	for _, p := range d.Participants {
		latest := d.latestCompletedTurn(p.Key)
		if latest == nil {
			fmt.Fprintf(&b, "- **%s**: no completed turn\n", p.Key)
			continue
		}
		fmt.Fprintf(&b, "- **%s** (`%s`, ref `%s`): %s\n", p.Key, latest.Stance, latest.ResultRef, latest.Summary)
		if latest.Stance != "agree" {
			unresolved = append(unresolved, *latest)
		}
	}

	if len(unresolved) > 0 {
		b.WriteString("\n## Unresolved Objections & Revisions\n\n")
		for _, turn := range unresolved {
			fmt.Fprintf(&b, "- **%s** (`%s`, ref `%s`): %s\n", turn.Participant, turn.Stance, turn.ResultRef, turn.Summary)
		}
	}

	if len(d.Rounds) > 0 {
		b.WriteString("\n## Round Transcripts\n\n")
		for _, rd := range d.Rounds {
			if rd.DocRef != "" {
				fmt.Fprintf(&b, "- Round %d: `%s` (`%s`)\n", rd.Round, rd.DocRef, tx.describe(rd.DocRef).Path)
			}
		}
	}

	ref := id("f")
	if err := tx.stageDiscussionDoc(document{
		Ref:        ref,
		Kind:       "discussion_summary",
		State:      d.State,
		Key:        strings.TrimSuffix(filename, ".md"),
		Title:      d.Title + " — Summary",
		Discussion: d.ID,
		Path:       filepath.Join("discussions", tx.ID, d.ID, ref, filename),
	}, b.String()); err != nil {
		return "", err
	}
	return ref, nil
}

func (tx *transaction) readDiscussion(d *discussion, view string, after int64) (object, error) {
	if view == "full" {
		ref := d.SummaryRef
		if ref == "" && d.State == discussionStateAwaitingReply {
			if rd := d.roundEntry(d.CurrentRound); rd != nil && rd.DocRef != "" {
				ref = rd.DocRef
			}
		}
		ref = cmp.Or(ref, d.TopicRef)
		out := object{
			"id": d.ID, "title": d.Title, "state": d.State, "mode": d.Mode,
			"round": d.CurrentRound, "max_rounds": d.MaxRounds, "ref": ref,
			"document": tx.describe(ref),
		}
		if _, err := tx.readPage(ref, view, after, out); err != nil {
			return nil, err
		}
		return out, nil
	}
	participants := make([]object, 0, len(d.Participants))
	for _, p := range d.Participants {
		item := object{
			"key": p.Key, "agent": p.Member, "queue": p.Queue,
			"latest_stance": d.latestStance(p.Key),
		}
		if p.Focus != "" {
			item["focus"] = p.Focus
		}
		if m := tx.member(p.Member); m != nil {
			m.describeWorker(item)
		}
		participants = append(participants, item)
	}
	rounds := make([]object, 0, len(d.Rounds))
	for _, rd := range d.Rounds {
		turns := make([]object, 0, len(rd.Turns))
		for _, turn := range rd.Turns {
			state, reason := tx.liveTurnState(turn)
			tItem := object{"participant": turn.Participant, "task": turn.Task, "state": state}
			if reason != "" {
				tItem["reason"] = reason
			}
			if turn.Stance != "" {
				tItem["stance"] = turn.Stance
			}
			if turn.Summary != "" {
				tItem["summary"] = turn.Summary
			}
			if turn.ResultRef != "" {
				tItem["result_ref"] = turn.ResultRef
				tItem["result_path"] = tx.describe(turn.ResultRef).Path
			}
			if turn.CompletedOrder != 0 {
				tItem["completed_order"] = turn.CompletedOrder
			}
			turns = append(turns, tItem)
		}
		rItem := object{"round": rd.Round, "turns": turns}
		if rd.PlanRef != "" {
			rItem["plan_ref"] = rd.PlanRef
		}
		if rd.DocRef != "" {
			rItem["doc_ref"] = rd.DocRef
			rItem["doc_path"] = tx.describe(rd.DocRef).Path
		}
		rounds = append(rounds, rItem)
	}
	out := tx.discussionSummaryItem(d)
	out["topic_path"] = tx.describe(d.TopicRef).Path
	if d.SummaryRef != "" {
		out["summary_path"] = tx.describe(d.SummaryRef).Path
	}
	if len(d.SummaryHistory) > 0 {
		out["summary_history"] = d.SummaryHistory
	}
	out["participants"] = participants
	out["rounds"] = rounds
	if len(d.Guidance) > 0 {
		guidance := make([]object, 0, len(d.Guidance))
		for _, g := range d.Guidance {
			gItem := object{"before_round": g.BeforeRound, "ref": g.Ref, "path": tx.describe(g.Ref).Path}
			if g.PlanRef != "" {
				gItem["plan_ref"] = g.PlanRef
			}
			guidance = append(guidance, gItem)
		}
		out["guidance"] = guidance
	}
	return out, nil
}
