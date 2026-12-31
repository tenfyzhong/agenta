// Package bus owns team state, ordered mailboxes and the dispatch outbox.
// A team is a small scheduling aggregate. Bodies and historical deliveries
// live in append-only tables, outside the bounded active scheduling state.
package bus

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/origin"
	"github.com/tenfyzhong/agenta/internal/workspace"
	_ "modernc.org/sqlite"
)

type object = map[string]any

type Request struct {
	CodexThread, ClaudeSession                        string
	Token, Root, Directory, Anchor, Method, RequestID string
	MainAgent, MainSession                            string
	SessionTitle                                      string
	RequireTitle                                      bool
	Params                                            json.RawMessage
}

type Launch struct {
	Team, Member, Task, Root, Dir, Provider, Mode, Token, Prompt, Anchor string
	PaneProof, ResumeSession                                             string
	Model, Effort, Profile                                               string
	SyncBranch, SyncFrom, SyncTo                                         string
	TeamTitle, SessionTitle, Title, RexSession                           string
	Index                                                                int
}
type Host interface {
	Target(context.Context, string) (branch, head string, err error)
	Integrate(ctx context.Context, dir, branch, base string, commits []string) (workspace.Integration, error)
	Contains(ctx context.Context, dir, branch, base, commit string) error
	Prepare(context.Context, Launch, []string) (string, string, error)
	Start(context.Context, Launch) (string, string, error)
	CloseWorker(ctx context.Context, session, block string) error
	CleanupSession(ctx context.Context, session, team string, workers []string) (gone bool, err error)
	DestroyEmptySession(ctx context.Context, session string) (gone bool, err error)
	Rename(context.Context, string, string) error
	Verify(context.Context, string, string, string) (string, error)
	Wake(context.Context, string, string, string) error
}

type wakeWindow struct {
	seq     int64
	readyAt time.Time
}

type Broker struct {
	pages         pageCache
	origins       origin.Resolver
	db            *sql.DB
	home          string
	host          Host
	tick          sync.Mutex
	cleanupRetry  map[string]cleanupDelay // Protected by tick.
	mu            sync.Mutex
	signal        chan struct{}
	signalVersion int64
	waiting       map[string]string
	watchers      map[string]int
	watcherGrace  map[string]time.Time
	wakeDebounce  map[string]wakeWindow
	wakeTimers    map[string]*time.Timer
	closed        bool
	rootWakeDelay time.Duration
	lastActivity  time.Time
}

type team struct {
	ID, Root, Anchor, OriginBlock string
	TeamTitle                     string `json:",omitempty"`
	SessionTitle, RexSession      string
	PendingCloses                 map[string]workerClose `json:",omitempty"`
	SessionCleanupAt              int64                  `json:",omitempty"`
	MainAgent, MainSession        string
	RootWakeSeq                   int64 `json:",omitempty"`
	RootWakeAt                    int64 `json:",omitempty"`
	RootWakeFailedSeq             int64 `json:",omitempty"`
	RootWakeFailures              int   `json:",omitempty"`
	Members                       []*member
	Tasks                         []*task
	Discussions                   []*discussion `json:",omitempty"`
	Documents                     map[string]document
	Drafts                        map[string]draft
	PlanVersions                  map[string]*planVersion `json:",omitempty"`

	DashboardVersion, DashboardCreated, DashboardUpdated, DashboardFinished int64
	DiscussionSeq                                                           int64 `json:",omitempty"`
}
type member struct {
	ReviewsQueue                                             string          `json:",omitempty"`
	LaunchUncertain                                          bool            `json:",omitempty"`
	PaneProofHash                                            string          `json:",omitempty"`
	FirstDelivery                                            string          `json:",omitempty"`
	UnclaimedLaunch                                          bool            `json:",omitempty"`
	TurnEndAfter                                             int64           `json:",omitempty"`
	EndedTurns                                               map[string]bool `json:",omitempty"`
	RetryDelivery                                            string
	Worker, Model, Effort, Profile                           string `json:",omitempty"`
	RoleInstructions                                         string `json:",omitempty"`
	SyncBranch, SyncFrom, SyncTo                             string
	ID, Parent, Provider, Role, Mode, Queue                  string
	Title                                                    string
	Block, Session, Dir, Turn, Current, Active, TurnDelivery string
	ResumeSession, ResumeBlock                               string `json:",omitempty"`
	SessionClosed                                            bool   `json:",omitempty"`
	Online, Busy, Held, Starting                             bool
	TakenOver                                                bool   `json:",omitempty"`
	ExitTask                                                 string `json:",omitempty"`
	ExitInboxSeq                                             int64  `json:",omitempty"`
	ExitAfter                                                int64  `json:",omitempty"`
	Index, Depth                                             int
	DashboardUpdated                                         int64
	PlanReads                                                map[string]planRead `json:",omitempty"`
}
type task struct {
	Loop                                                            *reviewLoop `json:",omitempty"`
	Round                                                           int         `json:",omitempty"`
	Feedback                                                        string      `json:",omitempty"`
	Discussion, ParticipantKey, Stance                              string      `json:",omitempty"`
	DiscussionRound                                                 int         `json:",omitempty"`
	Synthesis                                                       bool        `json:",omitempty"`
	ReviewerQueue, ReviewOf, ReviewTask, ReviewRef                  string      `json:",omitempty"`
	Assessment, Verdict                                             string      `json:",omitempty"`
	InputRevision                                                   int
	ReadEvidence                                                    map[string]string `json:",omitempty"`
	AssignmentRefs                                                  map[string]string `json:",omitempty"`
	Batch, Assignment, AckedRef                                     string
	FileTask                                                        bool
	Changed                                                         int64
	TargetBranch, TargetBase, ParentTask, ParentRun                 string
	IntegrationHead, IntegrationBatch, AppliedCommit                string
	Conflict                                                        *workspace.Conflict `json:",omitempty"`
	ID, Key, Queue, Description, Owner, Worker, Mode, State, Reason string
	Title                                                           string
	PlanRef                                                         string `json:",omitempty"`
	Dependencies                                                    []string
	Snapshot                                                        []version
	Execution, Base, Message                                        string
	Result                                                          version
	Hold, Review                                                    bool
	Priority                                                        int

	DashboardCreated, DashboardAssigned, DashboardStarted, DashboardFinished int64
}
type version struct {
	ResultPath   string `json:"result_path,omitempty"`
	Verification string `json:"verification,omitempty"`
	Task         string `json:"task"`
	Ref          string `json:"ref"`
	Summary      string `json:"summary"`
	Commit       string `json:"commit,omitempty"`
}
type transaction struct {
	*team
	me                                         *member
	db                                         *sql.Tx
	host                                       Host
	dirty                                      bool
	home                                       string
	files                                      map[string]string
	resultFile, planDir, stageDraft, usedDraft string
	pages                                      *pageCache
	requireTitle                               bool
	mainConflict                               bool
	pushReady                                  bool
	previousTeam                               []byte
}

func id(prefix string) string {
	var buf [12]byte
	rand.Read(buf[:])
	return prefix + hex.EncodeToString(buf[:])
}
func hash(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

const workerPrefix = "credential"

func workerKey(token string) string         { return "member:" + hash(token) }
func rootKey(root, directory string) string { return "root:" + hash(root+"\x00"+directory) }

func Open(path string, host Host) (*Broker, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
 PRAGMA busy_timeout=5000;
 PRAGMA journal_mode=WAL;
 PRAGMA foreign_keys=ON;
 CREATE TABLE IF NOT EXISTS teams(id TEXT PRIMARY KEY,state BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS dashboard_events(
 seq INTEGER PRIMARY KEY,team TEXT NOT NULL,happened INTEGER NOT NULL,
 task TEXT NOT NULL,worker TEXT NOT NULL,kind TEXT NOT NULL,detail TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS dashboard_team_history ON dashboard_events(team,seq);
 CREATE TABLE IF NOT EXISTS identities(key TEXT PRIMARY KEY,team TEXT NOT NULL,actor TEXT NOT NULL UNIQUE);
 CREATE TABLE IF NOT EXISTS messages(
 seq INTEGER PRIMARY KEY,id TEXT UNIQUE,team TEXT,sender TEXT,recipient TEXT,
 thread TEXT,reply TEXT,task TEXT,execution TEXT,kind TEXT,body TEXT,
 depth INTEGER,created INTEGER);
 CREATE INDEX IF NOT EXISTS thread_messages ON messages(team,thread,seq);
 CREATE INDEX IF NOT EXISTS task_messages ON messages(team,task,seq);
 CREATE INDEX IF NOT EXISTS team_messages ON messages(team,seq);
 CREATE TABLE IF NOT EXISTS deliveries(
 seq INTEGER PRIMARY KEY REFERENCES messages(seq),actor TEXT,state TEXT,changed INTEGER);
 CREATE INDEX IF NOT EXISTS inbox ON deliveries(actor,state,seq);
 CREATE TABLE IF NOT EXISTS receipts(actor TEXT,key TEXT,digest TEXT,result BLOB,PRIMARY KEY(actor,key));
 CREATE TABLE IF NOT EXISTS results(ref TEXT PRIMARY KEY, team TEXT, task TEXT, execution TEXT, author TEXT, body TEXT, git_sha TEXT, created INTEGER);
 CREATE TABLE IF NOT EXISTS runs(id TEXT PRIMARY KEY,team TEXT,task TEXT,worker TEXT,snapshot BLOB,base TEXT,created INTEGER);
 UPDATE deliveries SET state='uncertain' WHERE state='delivering';`)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	b := &Broker{db: db, home: filepath.Dir(path), host: host, signal: make(chan struct{}), rootWakeDelay: 2 * time.Second, lastActivity: time.Now()}
	if err = b.recover(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return b, nil
}
func (b *Broker) Close() error {
	b.mu.Lock()
	b.closed = true
	for k, timer := range b.wakeTimers {
		timer.Stop()
		delete(b.wakeTimers, k)
	}
	b.mu.Unlock()
	return b.db.Close()
}
func (b *Broker) notify() {
	b.mu.Lock()
	b.lastActivity = time.Now()
	defer b.mu.Unlock()
	close(b.signal)
	b.signal = make(chan struct{})
	b.signalVersion++
}
func (b *Broker) watch() <-chan struct{} { b.mu.Lock(); defer b.mu.Unlock(); return b.signal }

// WatchTeam registers an active event watcher for teamID so server-side root
// push notifications are suppressed while the watcher is connected.
func (b *Broker) WatchTeam(teamID string) func() {
	if teamID == "" {
		return func() {}
	}
	b.mu.Lock()
	if b.watchers == nil {
		b.watchers = make(map[string]int)
	}
	b.watchers[teamID]++
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			if b.watchers[teamID] <= 1 {
				delete(b.watchers, teamID)
			} else {
				b.watchers[teamID]--
			}
			b.mu.Unlock()
		})
	}
}

func (b *Broker) hasWatcher(teamID string) bool {
	active, _ := b.watcherRemaining(teamID)
	return active
}

func (b *Broker) watcherRemaining(teamID string) (bool, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.watchers[teamID] > 0 {
		return true, 0
	}
	if until, ok := b.watcherGrace[teamID]; ok {
		if rem := time.Until(until); rem > 0 {
			return true, rem
		}
		delete(b.watcherGrace, teamID)
	}
	return false, 0
}

func (b *Broker) scheduleWake(teamID string, delay time.Duration) {
	if teamID == "" || delay <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if b.wakeTimers == nil {
		b.wakeTimers = make(map[string]*time.Timer)
	}
	if existing, ok := b.wakeTimers[teamID]; ok {
		existing.Stop()
	}
	b.wakeTimers[teamID] = time.AfterFunc(delay, func() {
		b.mu.Lock()
		closed := b.closed
		delete(b.wakeTimers, teamID)
		b.mu.Unlock()
		if !closed {
			b.notify()
		}
	})
}

func (b *Broker) deferWake(teamID string, seq int64) bool {
	if b.rootWakeDelay <= 0 {
		return false
	}
	b.mu.Lock()
	if b.wakeDebounce == nil {
		b.wakeDebounce = make(map[string]wakeWindow)
	}
	now := time.Now()
	w, ok := b.wakeDebounce[teamID]
	if !ok || seq > w.seq && now.Before(w.readyAt) {
		if !ok {
			w = wakeWindow{seq: seq, readyAt: now.Add(b.rootWakeDelay)}
		} else {
			w.seq = seq
		}
		b.wakeDebounce[teamID] = w
		rem := time.Until(w.readyAt)
		b.mu.Unlock()
		b.scheduleWake(teamID, max(rem, 10*time.Millisecond))
		return true
	}
	if now.Before(w.readyAt) {
		rem := time.Until(w.readyAt)
		b.mu.Unlock()
		b.scheduleWake(teamID, max(rem, 10*time.Millisecond))
		return true
	}
	delete(b.wakeDebounce, teamID)
	b.mu.Unlock()
	return false
}

func (b *Broker) clearWakeDebounce(teamID string) {
	b.mu.Lock()
	delete(b.wakeDebounce, teamID)
	b.mu.Unlock()
}

func (b *Broker) lookupRootTeam(ctx context.Context, root, directory string) string {
	if root == "" || directory == "" {
		return ""
	}
	var teamID string
	_ = b.db.QueryRowContext(ctx, "SELECT team FROM identities WHERE key=?", rootKey(root, directory)).Scan(&teamID)
	return teamID
}

// ExtendWatcher keeps push suppression active briefly between segmented wait
// polls or right as a one-shot watcher hands control back to the main agent.
func (b *Broker) ExtendWatcher(teamID string, d time.Duration) {
	if teamID == "" || d <= 0 {
		return
	}
	b.mu.Lock()
	if b.watcherGrace == nil {
		b.watcherGrace = make(map[string]time.Time)
	}
	until := time.Now().Add(d)
	if until.After(b.watcherGrace[teamID]) {
		b.watcherGrace[teamID] = until
	}
	b.mu.Unlock()
}

func (t *team) member(key string) *member {
	for _, m := range t.Members {
		if m.ID == key {
			return m
		}
	}
	return nil
}
func (t *team) task(key string) *task {
	for _, j := range t.Tasks {
		if j.ID == key {
			return j
		}
	}
	return nil
}

func (tx *transaction) loadTeam(key string) error {
	if err := tx.db.QueryRow("SELECT state FROM teams WHERE id=?", key).Scan(&tx.previousTeam); err != nil {
		return err
	}
	var t team
	if err := json.Unmarshal(tx.previousTeam, &t); err != nil {
		return err
	}

	tx.team = &t
	return nil
}
func (tx *transaction) identify(r Request) error {
	tx.requireTitle = r.RequireTitle
	var key, teamID, actor string
	if r.Token != "" {
		key = workerKey(r.Token)
	} else if r.Root != "" && r.Directory != "" {
		key = rootKey(r.Root, r.Directory)
	} else {
		return errors.New("missing session identity")
	}
	err := tx.db.QueryRow("SELECT team,actor FROM identities WHERE key=?", key).Scan(&teamID, &actor)
	if errors.Is(err, sql.ErrNoRows) && r.Token == "" {
		tx.me = &member{ID: id("a"), Online: true, Dir: r.Directory}
		tx.team = &team{ID: id("g"), Root: r.Directory, Anchor: r.Anchor, OriginBlock: r.Anchor, Members: []*member{tx.me}}
		tx.dirty = true
		tx.rememberMainIdentity(r)
		_, err = tx.db.Exec("INSERT INTO identities VALUES(?,?,?)", key, tx.ID, tx.me.ID)
		return err
	}
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("unknown worker identity")
	}
	if err != nil {
		return err
	}
	if err = tx.loadTeam(teamID); err != nil {
		return err
	}
	tx.me = tx.member(actor)
	if tx.me == nil {
		return errors.New("unknown member")
	}
	if r.Token == "" {
		tx.rememberMainIdentity(r)
		// A CLI thread may have resumed in a different pane after planning.
		if !tx.mainConflict && tx.RexSession == "" && r.Anchor != "" && r.Anchor != tx.Anchor {
			for _, a := range tx.Members {
				if a.Parent != "" && (a.Starting || a.Online) {
					return nil
				}
			}
			tx.Anchor, tx.OriginBlock = r.Anchor, r.Anchor
			tx.dirty = true
		}
	}
	return nil
}

// rememberMainIdentity is called only for the authenticated root. Requests
// from managed workers cannot alter the metadata of the team they join.
func (tx *transaction) rememberMainIdentity(r Request) {
	agent := mainIdentityLabel(r.MainAgent)
	session := mainIdentityLabel(r.MainSession)
	kind, value, _ := strings.Cut(r.Root, ":")
	var fallback string
	switch kind {
	case "thread":
		if session == "" {
			session = mainIdentityLabel(value)
		}
	case "session", "rex":
		// A shell call can arrive before the native extension in the same pane.
		// Prefer the native ID whenever it becomes available.
		fallback = mainIdentityLabel(value)
		if session == fallback {
			session = ""
		}
	}
	// Preserve the original agent/session pair and fill missing metadata on
	// subsequent calls only if the values we do know agree.
	if agent != "" && tx.MainAgent != "" && tx.MainAgent != agent ||
		session != "" && tx.MainSession != "" && tx.MainSession != fallback && tx.MainSession != session {
		tx.mainConflict = true
		return
	}
	if title := sessionTitle(r.SessionTitle); tx.SessionTitle == "" && title != "" {
		tx.SessionTitle = title
		tx.dirty = true
	}
	if tx.MainAgent == "" && agent != "" {
		tx.MainAgent = agent
		tx.dirty = true
	}
	if session == "" && tx.MainSession == "" {
		session = fallback
	}
	if session != "" && session != tx.MainSession {
		tx.MainSession = session
		tx.dirty = true
	}
}

func mainIdentityLabel(value string) string {
	return origin.DisplayText(value)
}

func (tx *transaction) commit(b *Broker) error {
	if tx.dirty {
		if err := tx.recordDashboardChanges(); err != nil {
			return err
		}
		raw, err := json.Marshal(tx.team)
		if err != nil {
			return err
		}
		if _, err = tx.db.Exec("INSERT INTO teams VALUES(?,?) ON CONFLICT(id) DO UPDATE SET state=excluded.state", tx.ID, raw); err != nil {
			return err
		}
	}
	if err := tx.commitFiles(); err != nil {
		return err
	}
	if tx.dirty {
		b.notify()
	}
	return nil
}
func decode(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if !utf8.Valid(raw) {
		return errors.New("params must be valid UTF-8 JSON")
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return errors.New("params must be an object")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("unexpected trailing input")
	}
	return nil
}

func (b *Broker) Handle(ctx context.Context, r Request) (any, error) {
	if r.Method == "help" {
		return Help(r.Params)
	}
	if r.Method == "worker.pane" {
		return b.registerWorkerPane(ctx, r)
	}
	var p receiveParams
	if r.Method == "receive" {
		if err := decode(r.Params, &p); err != nil {
			return nil, err
		}
		if p.Wait < 0 || p.Wait > 30000 {
			return nil, errors.New("wait_ms must be between 0 and 30000")
		}
		// Filtered readers cannot take responsibility for the whole inbox.
		if p.Wait > 0 && r.Token == "" && p.Reply == "" && p.Task == "" && p.Type == "" && p.From == "" && p.After == 0 {
			if teamID := b.lookupRootTeam(ctx, r.Root, r.Directory); teamID != "" {
				release := b.WatchTeam(teamID)
				defer func() {
					if ctx.Err() == nil {
						b.ExtendWatcher(teamID, watcherGraceWindow)
					}
					release()
				}()
			}
		}
	}
	pushReady := false
	if (r.Method == "delegate" || r.Method == "discuss.start" || r.Method == "discuss.continue") && r.Token == "" {
		pushReady = b.probeRootPush(ctx, r)
	}
	registered := false
	until := time.Now().Add(time.Duration(p.Wait) * time.Millisecond)
	for {
		changed := b.watch()
		v, empty, err := b.attempt(ctx, r, p, pushReady)
		if err != nil || !empty || p.Wait == 0 {
			return v, err
		}
		if p.Reply != "" && !registered {
			release, e := b.waitEdge(ctx, r, p.Reply)
			if e != nil {
				return nil, e
			}
			defer release()
			registered = true
		}
		remaining := time.Until(until)
		if remaining <= 0 {
			return v, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(remaining):
			return v, nil
		case <-changed:
		}
	}
}

func (b *Broker) attempt(ctx context.Context, r Request, p receiveParams, pushReady bool) (any, bool, error) {
	db, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{pages: &b.pages, db: db, host: b.host, home: b.home, pushReady: pushReady}
	if err := tx.identify(r); err != nil {
		return nil, false, err
	}
	digest := hash(r.Method + "\x00" + string(r.Params))
	if r.RequestID != "" {
		var prev string
		var result []byte
		err = db.QueryRow("SELECT digest,result FROM receipts WHERE actor=? AND key=?", tx.me.ID, r.RequestID).Scan(&prev, &result)
		if err == nil {
			if prev != digest {
				return nil, false, errors.New("request ID already used with different input")
			}
			return json.RawMessage(result), false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
	}
	var v any
	empty := false
	switch r.Method {
	case "roles.list", "workers.list":
		v, err = tx.listTemplates(r.Method, r.Params)
	case "delegate":
		v, err = tx.delegate(ctx, r.Params)
	case "discuss.start", "discuss.continue", "discuss.conclude", "discuss.cancel", "discuss.list":
		v, err = tx.manageDiscussion(ctx, r.Method, r.Params)
	case "plan.check":
		v, err = tx.checkCoverage(r.Params)
	case "plan.confirm":
		v, err = tx.confirm(r.Params)
	case "result.prepare":
		v, err = tx.prepareDraft(true, r.Params)
	case "collect", "ack":
		v, err = tx.collect(r.Method, r.Params)
	case "plan.prepare", "plan.create", "plan.revise", "plan.approve", "plan.list", "plan.history", "plan.apply":
		v, err = tx.managePlan(r.Method, r.Params)
	case "send":
		v, err = tx.send(r.Params)
	case "receive":
		v, empty, err = tx.receive(p, r.workerSession(tx.me.Provider))
	case "read":
		v, err = tx.read(r.Params)
	case "publish", "pause", "resume", "retry", "cancel", "accept", "refresh", "integrate":
		v, err = tx.control(ctx, r.Method, r.Params)
	case "next", "event", "complete", "block", "fail", "hold", "release", "offline":
		v, err = tx.worker(ctx, r.Method, r.Params)
	default:
		err = errors.New("unknown method. Call help for available operations")
	}
	if err != nil {
		return nil, false, err
	}
	// A read can advance a worker's plan cursor. Replaying it is safe and
	// must not copy the Markdown into the delivery receipt table.
	if r.RequestID != "" && tx.dirty && !empty && r.Method != "read" {
		result, e := json.Marshal(v)
		if e != nil {
			return nil, false, e
		}
		if _, e = db.Exec("INSERT INTO receipts VALUES(?,?,?,?)", tx.me.ID, r.RequestID, digest, result); e != nil {
			return nil, false, e
		}
	}
	return v, empty, tx.commit(b)
}

// Preparation does not start a process. A committed launch may already have
// reached Rex. Never replay it or probe a pane from a previous launch.
func (b *Broker) recover() error {
	ids, err := b.keys(context.Background())
	if err != nil {
		return err
	}
	for _, k := range ids {
		if err = b.update(context.Background(), k, func(tx *transaction) error {
			// A crash after the Git update but before SQLite commit is safe to
			// replay. The rebase receipt identifies any already applied commits.
			for _, j := range tx.Tasks {
				if j.State == "integrating" {
					j.State = "pending_integration"
					tx.dirty = true
				}
			}
			for _, a := range tx.Members {
				if j := tx.task(a.Active); j != nil && j.State == "preparing" {
					j.State = "waiting"
					j.Worker = ""
					j.Snapshot = nil
					a.Active = ""
					tx.dirty = true
				}
				if a.Parent == "" {
					continue
				}
				_, canRecover := b.host.(workerPaneHost)
				if a.Starting && a.Online && canRecover && a.PaneProofHash != "" {
					a.Starting = false
					tx.dirty = true
					// Older daemons could persist the previous pane with a
					// replacement credential before Start returned.
					a.Block = ""
					a.LaunchUncertain = true
					if j := tx.task(a.Active); j != nil && a.hasUnconfirmedLaunch(j) {
						j.Reason = launchUncertainReason
						if j.Discussion != "" {
							if e := tx.onDiscussionTurnFailed(j, j.State, launchUncertainReason); e != nil {
								return e
							}
						} else if _, e := tx.emit(message{From: a.ID, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: "task.blocked", Text: launchUncertainReason}); e != nil {
							return e
						}
					}
				} else if a.Starting || (a.Online && a.Block == "" && !a.LaunchUncertain) {
					// A legacy or unsupported launch cannot register a verified pane.
					if e := tx.failLaunch(a, launchUncertainReason); e != nil {
						return e
					}
				} else if !a.Online {
					// Older versions left credentials behind after Start failed.
					if e := tx.revokeWorker(a); e != nil {
						return e
					}
					// Any pending pane close interrupted by daemon shutdown or crash
					// made takeover during downtime unobservable. Revoke its resume
					// candidate and read ledger unconditionally on recovery.
					if a.ResumeBlock != "" {
						a.clearResume(true)
						tx.dirty = true
					}
				} else if a.Current != "" && !a.LaunchUncertain {
					// Open() marks in-flight 'delivering' rows as 'uncertain'. Move
					// any assigned task stuck on an uncertain delivery to
					// awaiting_result so late receipt or explicit retry can recover.
					if j := tx.task(a.Active); j != nil && j.State == "assigned" && j.Message == a.Current {
						if m, err := tx.message(j.Message); err == nil && m.Kind == "task.assign" && m.State == "uncertain" {
							reason := uncertainDeliveryReason
							if a.Provider == "codex" {
								reason = uncertainWakeReason
							}
							if _, e := tx.awaitResult(j, reason); e != nil {
								return e
							}
							tx.dirty = true
						}
					}
				}
			}
			for block, pane := range tx.PendingCloses {
				if !pane.CleanupOnly {
					pane.CleanupOnly = true
					tx.PendingCloses[block] = pane
					tx.dirty = true
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

type callProblem struct {
	Code         string   `json:"error"`
	Message      string   `json:"message"`
	Instructions []string `json:"instructions"`
}

// The socket transports errors as text. Keep the tool error machine-readable
// across the CLI and native extensions without a second schema.
func (p *callProblem) Error() string {
	data, _ := json.Marshal(p)
	return string(data)
}

func callError(code, message string, instructions ...string) error {
	return &callProblem{Code: code, Message: message, Instructions: instructions}
}
