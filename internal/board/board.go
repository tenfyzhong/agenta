// Package board defines the local Dashboard progress and control protocol.
package board

// Action is a confirmed operation on one target in one team. Revision is
// taken from the snapshot that the person used to select the target.
type Action struct {
	Team      string `json:"team"`
	Target    string `json:"target"`
	Kind      string `json:"kind"`
	Revision  string `json:"revision"`
	RequestID string `json:"request_id"`
	Text      string `json:"text,omitempty"`
	Confirmed bool   `json:"confirmed"`
}

type ActionResult struct {
	Event string `json:"event"`
}

type Document struct {
	Ref          string `json:"ref"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Path         string `json:"path"`
	Digest       string `json:"digest"`
	Title        string `json:"title,omitempty"`
	Version      int    `json:"version,omitempty"`
	State        string `json:"state,omitempty"`
	Plan         string `json:"plan,omitempty"`
	Discussion   string `json:"discussion,omitempty"`
	Task         string `json:"task,omitempty"`
	Batch        string `json:"batch,omitempty"`
	Verification string `json:"verification,omitempty"`
	ApprovedBy   string `json:"approved_by,omitempty"`
	Acknowledged bool   `json:"acknowledged,omitempty"`
}

// Usage aggregates observations for dispatched assignments. Missing fields count deliveries with no observation.
type Usage struct {
	Assignments      int64 `json:"assignments"`
	Input            int64 `json:"reported_input_tokens"`
	Output           int64 `json:"reported_output_tokens"`
	CacheRead        int64 `json:"reported_cache_read_tokens"`
	Cost             int64 `json:"reported_cost_micros"`
	MissingInput     int64 `json:"missing_input_tokens"`
	MissingOutput    int64 `json:"missing_output_tokens"`
	MissingCacheRead int64 `json:"missing_cache_read_tokens"`
	MissingCost      int64 `json:"missing_cost"`
}

type Snapshot struct {
	TaskID          string        `json:"task_id,omitempty"`
	Usage           Usage         `json:"usage"`
	BudgetStop      string        `json:"budget_stop,omitempty"`
	Documents       []Document    `json:"documents,omitempty"`
	Discussions     []Discussion  `json:"discussions,omitempty"`
	Chat            []ChatMessage `json:"chat,omitempty"`
	ChatTotal       int           `json:"chat_total,omitempty"`
	ChatStatusTotal int           `json:"chat_status_total,omitempty"`
	ChatTruncated   bool          `json:"chat_truncated,omitempty"`
	ChatCursor      string        `json:"chat_cursor,omitempty"`
	Team            Summary       `json:"team"`
	Tasks           []Task        `json:"tasks"`
	Workers         []Worker      `json:"workers"`
	Events          []Event       `json:"events"`
}

// ChatPage returns one chronological slice of historical team chat messages
// ordered oldest-to-newest before or after an optional cursor.
type ChatPage struct {
	TaskID     string        `json:"task_id,omitempty"`
	Messages   []ChatMessage `json:"messages"`
	Total      int           `json:"total"`
	Version    int64         `json:"version,omitempty"`
	HasMore    bool          `json:"has_more"`
	Cursor     string        `json:"cursor,omitempty"`
	HasNewer   bool          `json:"has_newer,omitempty"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// ChatMessage represents one chronological message or live activity bubble in
// the team's unified IM collaboration stream.
type ChatMessage struct {
	ReplyRevision  string `json:"reply_revision,omitempty"`
	DeliveryState  string `json:"delivery_state,omitempty"`
	ID             string `json:"id"`
	Seq            int64  `json:"seq,omitempty"`
	Time           int64  `json:"time,omitempty"`
	Kind           string `json:"kind"` // "topic", "guidance", "assign", "result", "message", "reply", "status"
	Sender         string `json:"sender"`
	SenderName     string `json:"sender_name,omitempty"`
	SenderProvider string `json:"sender_provider,omitempty"`
	SenderRole     string `json:"sender_role,omitempty"`
	Recipient      string `json:"recipient,omitempty"`
	RecipientName  string `json:"recipient_name,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	DiscussionID   string `json:"discussion_id,omitempty"`
	Round          int    `json:"round,omitempty"`
	Stance         string `json:"stance,omitempty"`
	State          string `json:"state,omitempty"`
	Commit         string `json:"commit,omitempty"`
	Title          string `json:"title,omitempty"`
	Summary        string `json:"summary,omitempty"`
	DocRef         string `json:"doc_ref,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
}

type Discussion struct {
	ActionRevision   string                  `json:"action_revision,omitempty"`
	ID               string                  `json:"id"`
	Title            string                  `json:"title"`
	State            string                  `json:"state"`
	Reason           string                  `json:"reason,omitempty"`
	Mode             string                  `json:"mode"`
	Round            int                     `json:"round"`
	MaxRounds        int                     `json:"max_rounds"`
	Stalled          bool                    `json:"stalled,omitempty"`
	StallReason      string                  `json:"stall_reason,omitempty"`
	PlanRef          string                  `json:"plan_ref,omitempty"`
	TopicRef         string                  `json:"topic_ref,omitempty"`
	SummaryRef       string                  `json:"summary_ref,omitempty"`
	Participants     []DiscussionParticipant `json:"participants,omitempty"`
	Synthesizer      *DiscussionParticipant  `json:"synthesizer,omitempty"`
	Synthesis        *DiscussionTurn         `json:"synthesis,omitempty"`
	SynthesisHistory []DiscussionTurn        `json:"synthesis_history,omitempty"`
	Guidance         []DiscussionGuidance    `json:"guidance,omitempty"`
	Rounds           []DiscussionRound       `json:"rounds,omitempty"`
	Created          int64                   `json:"created,omitempty"`
	Updated          int64                   `json:"updated,omitempty"`
	Finished         int64                   `json:"finished,omitempty"`
}

type DiscussionParticipant struct {
	Key          string `json:"key"`
	Member       string `json:"member"`
	Provider     string `json:"provider,omitempty"`
	Role         string `json:"role,omitempty"`
	Focus        string `json:"focus,omitempty"`
	LatestStance string `json:"latest_stance,omitempty"`
}

type DiscussionRound struct {
	Round      int              `json:"round"`
	DocRef     string           `json:"doc_ref,omitempty"`
	Turns      []DiscussionTurn `json:"turns,omitempty"`
	FinishedAt int64            `json:"finished_at,omitempty"`
}

type DiscussionGuidance struct {
	BeforeRound int    `json:"before_round"`
	Ref         string `json:"ref"`
	PlanRef     string `json:"plan_ref,omitempty"`
	CreatedAt   int64  `json:"created_at,omitempty"`
}

type DiscussionTurn struct {
	Participant    string `json:"participant"`
	Task           string `json:"task"`
	Round          int    `json:"round,omitempty"`
	State          string `json:"state"`
	Stance         string `json:"stance,omitempty"`
	Summary        string `json:"summary,omitempty"`
	Reason         string `json:"reason,omitempty"`
	ResultRef      string `json:"result_ref,omitempty"`
	CompletedAt    int64  `json:"completed_at,omitempty"`
	CompletedOrder int    `json:"completed_order,omitempty"`
}

// Times in the protocol are Unix seconds. Zero means unknown.
type Summary struct {
	SessionInbox      int    `json:"session_inbox,omitempty"`
	Plans             int    `json:"plans,omitempty"`
	Discussions       int    `json:"discussions,omitempty"`
	ActiveDiscussions int    `json:"active_discussions,omitempty"`
	ID                string `json:"id"`
	Title             string `json:"title"` // Original conversation title.
	TeamTitle         string `json:"team_title"`
	MainAgent         string `json:"main_agent"`
	MainSession       string `json:"main_session"`
	Directory         string `json:"directory"`
	Session           string `json:"session"`
	Origin            string `json:"origin"`
	Version           int64  `json:"version"`
	Created           int64  `json:"created"`
	Updated           int64  `json:"updated"`
	Finished          int64  `json:"finished"`
	Total             int    `json:"total"`
	Done              int    `json:"done"`
	Running           int    `json:"running"`
	Blocked           int    `json:"blocked"`
	Waiting           int    `json:"waiting"`
	Cancelled         int    `json:"cancelled"`
	Failed            int    `json:"failed"`
}

// ReviewRound links the immutable candidate and review documents.
type ReviewRound struct {
	InputRevision int    `json:"input_revision,omitempty"`
	Plan          string `json:"plan_ref,omitempty"`
	Base          string `json:"base,omitempty"`
	Commit        string `json:"commit,omitempty"`
	Tree          string `json:"tree,omitempty"`
	Writer        string `json:"writer,omitempty"`
	Result        string `json:"result_ref,omitempty"`
	Task          string `json:"review_task,omitempty"`
	Report        string `json:"review_ref,omitempty"`
	Verdict       string `json:"verdict,omitempty"`
}

type Task struct {
	DocumentRefs    []string        `json:"document_refs,omitempty"`
	CanAccept       bool            `json:"can_accept,omitempty"`
	AwaitingReply   string          `json:"awaiting_reply,omitempty"`
	ActionRevision  string          `json:"action_revision,omitempty"`
	ReviewRound     int             `json:"review_round,omitempty"`
	ReviewPaused    bool            `json:"review_paused,omitempty"`
	ReviewHistory   []ReviewRound   `json:"review_history,omitempty"`
	Reviewer        string          `json:"reviewer,omitempty"`
	ID              string          `json:"id"`
	Key             string          `json:"key"`
	Title           string          `json:"title"`
	State           string          `json:"state"`
	Worker          string          `json:"worker"`
	Reason          string          `json:"reason"`
	Parent          string          `json:"parent"`
	Execution       string          `json:"execution"`
	Branch          string          `json:"branch"`
	Commit          string          `json:"commit"`
	Result          string          `json:"result"`
	PlanRef         string          `json:"plan_ref,omitempty"`
	PlanVersion     int             `json:"plan_version,omitempty"`
	PlanPath        string          `json:"plan_path,omitempty"`
	Discussion      string          `json:"discussion,omitempty"`
	DiscussionRound int             `json:"discussion_round,omitempty"`
	Participant     string          `json:"participant,omitempty"`
	Stance          string          `json:"stance,omitempty"`
	Hold            bool            `json:"hold"`
	Dependencies    []string        `json:"dependencies"`
	WaitingFor      []string        `json:"waiting_for"`
	ArtifactInputs  []ArtifactInput `json:"artifact_inputs,omitempty"`
	Created         int64           `json:"created"`
	Assigned        int64           `json:"assigned"`
	Started         int64           `json:"started"`
	Finished        int64           `json:"finished"`
}

type ArtifactInput struct {
	Task  string `json:"task"`
	Key   string `json:"key"`
	Ready bool   `json:"ready"`
}

type Worker struct {
	Usage          Usage  `json:"usage"`
	TakenOver      bool   `json:"taken_over,omitempty"`
	NeedsInput     bool   `json:"needs_input,omitempty"`
	ActionRevision string `json:"action_revision,omitempty"`
	CanControl     bool   `json:"can_control,omitempty"`
	ID             string `json:"id"`
	Title          string `json:"title"`
	Provider       string `json:"provider"`
	Role           string `json:"role"`
	Model          string `json:"model"`
	Effort         string `json:"effort"`
	Mode           string `json:"mode"`
	Directory      string `json:"directory"`
	Block          string `json:"block"`
	Active         string `json:"active"`
	Terminal       string `json:"terminal"`
	Name           string `json:"name"`
	Online         bool   `json:"online"`
	Starting       bool   `json:"starting"`
	Busy           bool   `json:"busy"`
	Held           bool   `json:"held"`
	Completed      int    `json:"completed"`
	Updated        int64  `json:"updated"`
}

type Event struct {
	Time   int64  `json:"time"`
	Task   string `json:"task"`
	Worker string `json:"worker"`
	Kind   string `json:"kind"`
	Text   string `json:"text"`
}

// Progress counts only completed tasks. A fully cancelled team has no denominator.
func (s Summary) Progress() (percent, eligible int) {
	eligible = s.Total - s.Cancelled
	if eligible <= 0 {
		return 0, 0
	}
	return s.Done * 100 / eligible, eligible
}

// Active reports whether any task or discussion still needs execution or attention.
func (s Summary) Active() bool {
	return s.Running+s.Waiting+s.Blocked > 0 || s.ActiveDiscussions > 0 || s.SessionInbox > 0 || s.Total == 0 && s.Plans > 0
}

func (s Summary) DisplayTitle() string {
	if s.TeamTitle != "" {
		return s.TeamTitle
	}
	if s.Title != "" {
		return s.Title
	}
	return "—"
}

func (s Summary) HasDistinctSessionTitle() bool {
	return s.Title != "" && s.Title != s.DisplayTitle()
}

// Activity is the worker's lifecycle state. A terminal can separately
// report that a program needs attention during a running turn.
func (w Worker) Activity() string {
	switch {
	case w.Starting:
		return "Starting"
	case !w.Online:
		return "Offline"
	case w.NeedsInput:
		return "Needs Input"
	case w.TakenOver:
		return "Human Control"
	case w.Busy:
		return "Working"
	case w.Held:
		return "Held"
	case w.Active != "":
		return "Waiting"
	default:
		return "Idle"
	}
}

func NeedsAttention(state string) bool {
	switch state {
	case "blocked", "integration_blocked", "awaiting_result", "awaiting_plan", "awaiting_children", "failed", "stale":
		return true
	}
	return false
}
