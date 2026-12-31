// Package board defines the local, read-only progress protocol.
package board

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
	Task         string `json:"task,omitempty"`
	Batch        string `json:"batch,omitempty"`
	Verification string `json:"verification,omitempty"`
	ApprovedBy   string `json:"approved_by,omitempty"`
	Acknowledged bool   `json:"acknowledged,omitempty"`
}
type Snapshot struct {
	Documents []Document `json:"documents,omitempty"`
	Team      Summary    `json:"team"`
	Tasks     []Task     `json:"tasks"`
	Workers   []Worker   `json:"workers"`
	Events    []Event    `json:"events"`
}

// Times in the protocol are Unix seconds. Zero means unknown.
type Summary struct {
	Plans       int    `json:"plans,omitempty"`
	ID          string `json:"id"`
	Title       string `json:"title"` // Original conversation title.
	TeamTitle   string `json:"team_title"`
	MainAgent   string `json:"main_agent"`
	MainSession string `json:"main_session"`
	Directory   string `json:"directory"`
	Session     string `json:"session"`
	Origin      string `json:"origin"`
	Version     int64  `json:"version"`
	Created     int64  `json:"created"`
	Updated     int64  `json:"updated"`
	Finished    int64  `json:"finished"`
	Total       int    `json:"total"`
	Done        int    `json:"done"`
	Running     int    `json:"running"`
	Blocked     int    `json:"blocked"`
	Waiting     int    `json:"waiting"`
	Cancelled   int    `json:"cancelled"`
	Failed      int    `json:"failed"`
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
	ReviewRound   int           `json:"review_round,omitempty"`
	ReviewPaused  bool          `json:"review_paused,omitempty"`
	ReviewHistory []ReviewRound `json:"review_history,omitempty"`
	Reviewer      string        `json:"reviewer,omitempty"`
	ID            string        `json:"id"`
	Key           string        `json:"key"`
	Title         string        `json:"title"`
	State         string        `json:"state"`
	Worker        string        `json:"worker"`
	Reason        string        `json:"reason"`
	Parent        string        `json:"parent"`
	Execution     string        `json:"execution"`
	Branch        string        `json:"branch"`
	Commit        string        `json:"commit"`
	Result        string        `json:"result"`
	PlanRef       string        `json:"plan_ref,omitempty"`
	PlanVersion   int           `json:"plan_version,omitempty"`
	PlanPath      string        `json:"plan_path,omitempty"`
	Hold          bool          `json:"hold"`
	Dependencies  []string      `json:"dependencies"`
	WaitingFor    []string      `json:"waiting_for"`
	Created       int64         `json:"created"`
	Assigned      int64         `json:"assigned"`
	Started       int64         `json:"started"`
	Finished      int64         `json:"finished"`
}

type Worker struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Provider  string `json:"provider"`
	Role      string `json:"role"`
	Model     string `json:"model"`
	Effort    string `json:"effort"`
	Mode      string `json:"mode"`
	Directory string `json:"directory"`
	Block     string `json:"block"`
	Active    string `json:"active"`
	Terminal  string `json:"terminal"`
	Name      string `json:"name"`
	Online    bool   `json:"online"`
	Starting  bool   `json:"starting"`
	Busy      bool   `json:"busy"`
	Held      bool   `json:"held"`
	Completed int    `json:"completed"`
	Updated   int64  `json:"updated"`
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

// Active reports whether any task still needs execution or attention.
func (s Summary) Active() bool {
	return s.Running+s.Waiting+s.Blocked > 0 || s.Total == 0 && s.Plans > 0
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
