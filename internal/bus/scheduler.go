package bus

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/delivery"
	"github.com/tenfyzhong/agenta/internal/markdown"
)

type spec struct {
	Key, Task, Title string
	Depends          []string        `json:"depends_on"`
	ArtifactInputs   []artifactInput `json:"artifact_inputs"`
	WritePaths       []string        `json:"write_paths"`
	Priority         int
}

func sessionTitle(title string) string {
	if strings.IndexFunc(title, unicode.IsControl) >= 0 || utf8.RuneCountInString(title) > 120 {
		return ""
	}
	return strings.TrimSpace(title)
}

// Older clients did not supply a public summary. Never put task bodies in
// process arguments, terminal labels or Git paths.
func (j *task) displayTitle(a *member) string {
	if j.Title != "" {
		return j.Title
	}
	if delivery.ValidTitle(a.Role) {
		return a.Role
	}
	if j.Key != "task" && delivery.ValidTitle(j.Key) {
		return j.Key
	}
	if j.Mode == "write" {
		return "Implement Changes"
	}
	return "Review Project"
}

func (tx *transaction) delegate(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		workerRequest
		Reviewer           *workerRequest
		Reviewers          []workerRequest
		ReviewLoop         *reviewPolicy `json:"review_loop"`
		Task, Queue, Title string
		TeamTitle          string  `json:"team_title"`
		SessionTitle       string  `json:"session_title"`
		TaskKey            string  `json:"task_key"`
		PlanRef            *string `json:"plan_ref"`
		Count              int
		Review             bool
		Tasks              []spec
	}
	if e := decode(raw, &p); e != nil {
		return nil, e
	}
	if tx.me.Depth >= 2 {
		return nil, errors.New("delegation depth exceeded")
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
	var workers []string
	if p.Queue != "" {
		for _, a := range tx.Members {
			if a.Parent == tx.me.ID && a.Queue == p.Queue && a.ReviewsQueue == "" {
				if !p.matches(a) {
					return nil, workerSelectionError(errors.New("queue settings do not match"))
				}
				workers = append(workers, a.ID)
				p.Mode = a.Mode
			}
		}
		if len(workers) == 0 || p.Count != 0 {
			return nil, errors.New("specify an existing owned queue without count")
		}
	} else {
		resolved, err := p.resolve(tx.Root)
		if err != nil {
			return nil, workerSelectionError(err)
		}
		p.Mode = resolved.Mode
		if p.Count == 0 {
			p.Count = 1
		}
		if p.Mode == "write" && tx.me.Mode == "read" {
			return nil, errors.New("read-only workers cannot delegate writes")
		}
		if p.Mode != "read" && p.Mode != "write" {
			return nil, errors.New("mode must be read or write")
		}
		if p.Count < 1 || p.Count > 6 || tx.capacityUsed()+p.Count > 6 {
			return nil, errors.New("team limit is six workers. Reuse a queue")
		}
		p.Queue = id("q")
		for i := 0; i < p.Count; i++ {
			a := resolved
			a.ID, a.Parent, a.Depth = id("a"), tx.me.ID, tx.me.Depth+1
			a.Queue, a.Index = p.Queue, len(tx.Members)-1
			workers = append(workers, a.ID)
			tx.Members = append(tx.Members, &a)
		}
	}
	if p.Task != "" || p.TaskKey != "" {
		if p.TaskKey != "" && p.Task != "" {
			return nil, errors.New("choose task or task_key")
		}
		if p.TaskKey == "" {
			p.TaskKey = "task"
		}
		if len(p.Tasks) != 0 {
			return nil, errors.New("specify task or tasks, not both")
		}
		p.Tasks = []spec{{Task: p.Task, Key: p.TaskKey, Title: p.Title}}
	} else if p.Title != "" {
		return nil, errors.New("supply a title for each entry in tasks")
	}
	if len(p.Tasks) == 0 || len(p.Tasks) > 128 {
		return nil, errors.New("provide a task or 1 to 128 tasks")
	}
	keys := map[string]string{}
	for _, s := range p.Tasks {
		if s.Key == "" || keys[s.Key] != "" || s.Task != "" && strings.TrimSpace(s.Task) == "" || len(s.Task) > 4096 || len(s.Key) > 128 {
			return nil, errors.New("use unique task keys and short instructions (up to 4096 bytes) or a task file")
		}
		keys[s.Key] = id("t")
	}
	ref, err := tx.preparePlan(p.Mode, p.PlanRef)
	if err != nil {
		return nil, err
	}
	if p.Reviewer != nil && len(p.Reviewers) > 0 || len(p.Reviewers) > 5 {
		return nil, errors.New("choose reviewer or up to five reviewers")
	}
	if p.Reviewer != nil {
		p.Reviewers = []workerRequest{*p.Reviewer}
	}
	if len(p.Reviewers) > 0 || p.ReviewLoop != nil {
		if p.Mode != "write" || len(tx.PlanVersions[ref].Sources) == 0 {
			return nil, errors.New("reviewer and review_loop require a write plan with sources and checks")
		}
		if p.ReviewLoop != nil && (p.ReviewLoop.Mode != "until_pass" || p.ReviewLoop.MaxRounds != nil && *p.ReviewLoop.MaxRounds <= 0) {
			return nil, errors.New("use review_loop mode until_pass and an optional positive max_rounds")
		}
	}
	var branch, base, parent, run string
	if p.Mode == "write" {
		if tx.me.Parent == "" {
			branch, base, err = tx.host.Target(ctx, tx.Root)
			if err != nil {
				return nil, err
			}
		} else {
			j := tx.task(tx.me.Active)
			if j == nil || j.State != "running" || j.Worker != tx.me.ID || j.Hold || j.Mode != "write" || j.TargetBase == "" {
				return nil, errors.New("a nested write requires an active parent write assignment")
			}
			branch, base, parent, run = j.TargetBranch, j.TargetBase, j.ID, j.Execution
		}
	}
	batch := id("b")
	previousOverlaps := tx.writeOverlaps()
	for _, s := range p.Tasks {
		j := &task{Title: s.Title, ID: keys[s.Key], Key: s.Key, Description: s.Task, PlanRef: ref, Queue: p.Queue, Mode: p.Mode, Owner: tx.me.ID, State: "waiting", Priority: s.Priority, Review: p.Review}
		j.Batch = batch
		j.FileTask = s.Task == ""
		if p.ReviewLoop != nil {
			j.Loop = &reviewLoop{Policy: *p.ReviewLoop}
		}
		if err := tx.bindTask(j, p.Reviewers); err != nil {
			return nil, err
		}

		j.TargetBranch, j.TargetBase, j.ParentTask, j.ParentRun = branch, base, parent, run
		resolve := func(key string) string {
			if id := keys[key]; id != "" {
				return id
			}
			return key
		}
		for _, dep := range s.Depends {
			j.Dependencies = append(j.Dependencies, resolve(dep))
		}
		for _, input := range s.ArtifactInputs {
			j.ArtifactInputs = append(j.ArtifactInputs, artifactInput{Task: resolve(input.Task), Key: input.Key})
		}
		if err := validateTaskInputs(j.Dependencies, j.ArtifactInputs); err != nil {
			return nil, err
		}
		if err := validateWritePaths(j.Mode, s.WritePaths); err != nil {
			return nil, err
		}
		j.WritePaths = s.WritePaths
		tx.Tasks = append(tx.Tasks, j)
	}
	if tx.capacityUsed() > 6 {
		return nil, errors.New("queue would exceed the six-worker team limit. Each independent reviewer needs a worker slot")
	}
	if err := tx.validateDependencies(); err != nil {
		return nil, err
	}
	tx.dirty = true
	reply := object{"batch": batch, "team": tx.ID, "queue": p.Queue, "status": "queued"}
	tx.member(workers[0]).describeWorker(reply)
	cursor := tx.latestActorSeq(tx.me.ID)
	overlaps, err := tx.announceWriteOverlaps(previousOverlaps)
	if err != nil {
		return nil, err
	}
	if len(overlaps) > 0 {
		reply["overlaps"] = overlaps
	}
	reply["cursor"] = cursor
	if tx.me.Parent == "" {
		mode := tx.rootWakeMode()
		reply["wake_mode"] = mode
		reply["watch_command"] = fmt.Sprintf("agenta wait --team %s --after %d", tx.ID, cursor)
		reply["next"] = rootDelegateNext(mode, tx.MainAgent, p.Mode == "write")
	} else {
		reply["watch_command"] = fmt.Sprintf("agenta wait --after %d", cursor)
		reply["next"] = "Run watch_command, then agenta call receive. If you use the CLI bridge, call receive with wait_ms. Collect by batch and acknowledge processed results."
	}
	if p.Mode == "write" {
		reply["target_branch"] = branch
		reply["integration"] = "automatic"
		if tx.VerifyIntegration {
			reply["integration"] = "verification_required"
			reply["next"] = reply["next"].(string) + " Test the combined checkout on task.integration_blocked and report with integration.verify."
		}
		reply["strategy"] = "rebase"
		if len(tx.PlanVersions[ref].Sources) > 0 {
			reply["independent_review"] = true
			if p.ReviewLoop != nil {
				reply["review_loop"] = p.ReviewLoop
			}
			var panel []object
			for _, a := range tx.Members {
				if a.ReviewsQueue == p.Queue {
					info := object{"agent": a.ID}
					a.describeWorker(info)
					panel = append(panel, info)
				}
			}
			if len(panel) > 0 {
				reply["reviewer"] = panel[0]
				if len(panel) > 1 {
					reply["reviewers"] = panel
				}
			}
			if p.ReviewLoop != nil {
				reply["next"] = reply["next"].(string) + " Corrections run automatically. Inspect review_history on task.review before resuming a paused loop or accepting a pass."
			} else {
				reply["next"] = reply["next"].(string) + " Collect the independent review in this batch. Resolve gaps before integration."
			}
		}
	}
	if len(keys) == 1 && len(workers) == 1 {
		reply["task"], reply["agent"] = keys[p.Tasks[0].Key], workers[0]
	} else {
		reply["tasks"], reply["agents"] = keys, workers
	}
	if ref != "" {
		reply["plan_ref"] = ref
		reply["plan_id"] = tx.PlanVersions[ref].ID
		reply["plan_version"] = tx.PlanVersions[ref].Version
	}
	return reply, nil
}
func (t *team) inputs(j *task) ([]version, bool) {
	var versions []version
	for _, k := range j.Dependencies {
		dep := t.task(k)
		if !dependencyReady(j, dep) {
			return nil, false
		}
		v := dep.Result
		v.Commit = dep.effectiveCommit()
		versions = append(versions, v)
	}
	for _, input := range j.ArtifactInputs {
		v, ok := t.artifactVersion(input)
		if !ok {
			return nil, false
		}
		versions = append(versions, v)
	}
	return versions, true
}
func dependencyReady(j, dep *task) bool {
	return dep != nil && !dep.Hold && (dep.State == "done" ||
		dep.State == "pending_integration" && j.ParentRun != "" && j.ParentRun == dep.ParentRun)
}

func commits(v []version) []string {
	var ids []string
	for _, in := range v {
		if in.Commit != "" {
			ids = append(ids, in.Commit)
		}
	}
	return ids
}

func (b *Broker) update(ctx context.Context, key string, fn func(*transaction) error) error {
	db, e := b.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer func() { _ = db.Rollback() }()
	tx := &transaction{db: db, host: b.host, home: b.home}
	if e := tx.loadTeam(key); e != nil {
		return e
	}
	if e = fn(tx); e != nil {
		return e
	}
	return tx.commit(b)
}

// Count only online workers and workers reserved by a live queue.
func (t *team) capacityUsed() int {
	queues := map[string]bool{}
	for _, j := range t.Tasks {
		if j.Loop != nil && !j.finished() && j.State != "pending_integration" {
			queues[j.Queue] = true
			for _, queue := range j.reviewerQueueIDs() {
				queues[queue] = true
			}
			continue
		}
		switch j.State {
		case "waiting", "paused", "preparing", "assigned", "running", awaitingPeerReply:
			queues[j.Queue] = true
			for _, queue := range j.reviewerQueueIDs() {
				queues[queue] = true
			}
		}
	}
	for _, d := range t.Discussions {
		if d.live() {
			for _, p := range d.Participants {
				queues[p.Queue] = true
			}
		}
	}
	n := 0
	for _, a := range t.Members {
		if a.Parent != "" && (a.Online || queues[a.Queue]) {
			n++
		}
	}
	return n
}
func (t *team) nextTask() (*task, *member) {
	var pick *task
	var worker *member
	// Do not build on an unreviewed result or a worker whose previous tip
	// belongs to an already frozen rebase (including a queued retry).
	reserved := map[string]bool{}
	pinned := map[string]string{}
	pending := map[string]*task{}
	for _, j := range t.Tasks {
		if writer := j.pinnedWriter(); writer != "" {
			pinned[writer] = j.ID
		}
		if worker := j.retainedReplyWorker(); worker != "" {
			pinned[worker] = j.ID
		}
		if j.Mode == "write" && (j.State == "review" || j.inFrozenBatch()) {
			reserved[j.Worker] = true
		} else if j.State == "pending_integration" {
			pending[j.Worker] = j
		}
	}
	live := 0
	for _, a := range t.Members {
		if a.Online && a.Parent != "" {
			live++
		}
	}
	for _, j := range t.Tasks {
		if j.State != "waiting" || j.Hold || pick != nil && j.Priority <= pick.Priority {
			continue
		}
		if _, ok := t.inputs(j); !ok {
			continue
		}
		if j.ParentTask != "" {
			p := t.task(j.ParentTask)
			if p == nil || p.Execution != j.ParentRun || (p.State != "running" && p.State != "awaiting_children") || p.Hold {
				continue
			}
		}
		for _, a := range t.Members {
			if owner := pinned[a.ID]; owner != "" && owner != j.ID {
				continue
			}
			if writer := j.pinnedWriter(); writer != "" && writer != a.ID {
				continue
			}
			if worker := j.retainedReplyWorker(); worker != "" && worker != a.ID {
				continue
			}
			// A pending parent commit must travel in the same rebase as any
			// new descendant. Other targets would inherit an unapproved SHA.
			if prev := pending[a.ID]; prev != nil && (prev.TargetBranch != j.TargetBranch ||
				prev.TargetBase != j.TargetBase || prev.ParentRun != j.ParentRun || prev.Hold) {
				continue
			}
			if a.Queue == j.Queue && !reserved[a.ID] && (a.Online || live < 6) && a.Active == "" && !a.Busy && !a.Held && !a.Starting && a.Current == "" {
				pick = j
				worker = a
				break
			}
		}
	}
	return pick, worker
}

// Tick reserves work inside SQLite, but never holds a transaction while
// creating a checkout or waiting for the terminal server.
func (b *Broker) Tick(ctx context.Context) error {
	b.tick.Lock()
	defer b.tick.Unlock()
	keys, e := b.keys(ctx)
	if e != nil {
		return e
	}
	for _, k := range keys {
		if err := b.flushPendingCloses(ctx, k); err != nil {
			return err
		}
		if err := b.integrateReady(ctx, k); err != nil {
			return err
		}
		for i := 0; i < 6; i++ {
			var l Launch
			var run, renameBlock string
			var deps []string
			e = b.update(ctx, k, func(tx *transaction) error {
				if i == 0 {
					if err := tx.settleNativeEnds(b); err != nil {
						return err
					}
					if err := tx.reconcileQuestions(time.Now().Unix()); err != nil {
						return err
					}
				}
				j, a := tx.nextTask()
				if j == nil {
					return nil
				}
				if allowed, err := tx.dispatchAllowed(); err != nil || !allowed {
					return err
				}
				if err := tx.checkTaskPlan(j); err != nil {
					return tx.failTask(j, a, "blocked", err.Error())
				}
				if err := tx.checkQueuedBranchReview(ctx, j); err != nil {
					return tx.failTask(j, a, "blocked", err.Error())
				}
				if !a.Online {
					a.Index = 0
					for _, m := range tx.Members {
						if m.Online && m.Block != "" {
							a.Index++
						}
					}
				}
				run = id("x")
				retainedReply := j.retainedReplyWorker() != ""
				if j.pinnedWriter() != "" || retainedReply {
					run = j.Execution
				}
				inputs, _ := tx.inputs(j)
				if retainedReply && !slices.Equal(inputs, j.Snapshot) {
					return tx.failTask(j, a, "blocked", "Dependency changed while resuming a question. Retry with the new inputs.")
				}
				if j.queuedHandoff() && !slices.Equal(inputs, tx.handoffInputs(j)) {
					return tx.holdForStaleInputs(j, j.Owner, "")
				}
				j.State = "preparing"
				j.Execution = run
				j.Worker = a.ID
				a.Active = j.ID
				j.Snapshot = inputs
				deps = commits(j.Snapshot)
				teamTitle := tx.publicTitle()
				j.Title = j.displayTitle(a)
				l = Launch{
					Team: k, Member: a.ID, Provider: a.Provider, Mode: a.Mode, Task: j.ID, Root: tx.Root, Anchor: tx.Anchor, Index: a.Index,
					TeamTitle: teamTitle, SessionTitle: tx.SessionTitle, Title: j.Title, RexSession: tx.RexSession,
					Model: a.Model, Effort: a.Effort, Profile: a.Profile,
					Transfer: tx.transferGit(j),
				}
				if !a.Online {
					if resume := a.eligibleResumeSession(); resume != "" {
						l.ResumeSession = resume
					} else if a.ResumeSession != "" || a.ResumeBlock != "" {
						// Never resume while an unclosed/moved previous pane still
						// owns the session, or if the candidate ID is invalid.
						a.clearResume(true)
					}
				}
				if a.SyncTo != "" {
					l.SyncBranch, l.SyncFrom, l.SyncTo = a.SyncBranch, a.SyncFrom, a.SyncTo
				}
				if l.SessionTitle == "" {
					l.SessionTitle = filepath.Base(tx.Root)
				}
				tx.dirty = true
				return nil
			})
			if e != nil {
				return e
			}
			if l.Task == "" {
				break
			}
			dir, head, prepErr := b.host.Prepare(ctx, l, deps)
			e = b.update(ctx, k, func(tx *transaction) error {
				j, a := tx.task(l.Task), tx.member(l.Member)
				if j.Execution != run || j.State != "preparing" {
					return nil
				}
				if now, ok := tx.inputs(j); !ok || !slices.Equal(now, j.Snapshot) {
					if j.retainedReplyWorker() != "" {
						return tx.failTask(j, a, "blocked", "Dependency changed while preparing a question continuation. Retry with the new inputs.")
					}
					j.State = "waiting"
					j.Worker = ""
					a.Active = ""
					tx.dirty = true
					if j.queuedHandoff() {
						return tx.holdForStaleInputs(j, j.Owner, "")
					}
					j.Snapshot = nil
					j.Hold = false
					return nil
				}
				if prepErr != nil {
					return tx.failTask(j, a, "blocked", prepErr.Error())
				}
				allowed, err := tx.dispatchAllowed()
				if err != nil {
					return err
				}
				if !allowed || j.Hold || a.Held || a.Busy || a.Current != "" {
					j.State = "waiting"
					a.Active = ""
					tx.dirty = true
					return nil
				}
				retainedReply := j.retainedReplyWorker() != ""
				j.State = "assigned"
				// Keep the previous idle exit until a worker that cannot auto-wake
				// actually picks up this assignment. Automatic providers wake in place.
				if !a.needsFreshLaunchForFollowUp() || !a.Online {
					a.cancelExit()
				}
				reuse := j.pinnedWriter() != "" || retainedReply
				base, err := tx.preparedBase(ctx, j, a, dir, head, deps)
				if err != nil {
					return tx.failTask(j, a, "blocked", err.Error())
				}
				if retainedReply && (j.Base != base || a.Dir != dir) {
					return tx.failTask(j, a, "blocked", "Checkout changed while resuming a question. Retry against the new revision.")
				}
				j.Base = base
				a.Dir = dir
				// Until integration supplies SyncTo, SyncFrom identifies the
				// tip to synchronize if this assignment is never claimed.
				if l.SyncTo != "" {
					a.SyncBranch, a.SyncFrom, a.SyncTo = "", "", ""
				}
				l.Dir = dir
				snapshot, err := json.Marshal(j.Snapshot)
				if err != nil {
					return err
				}
				if reuse {
					_, err = tx.db.Exec("UPDATE runs SET snapshot=?,base=? WHERE id=? AND team=?", snapshot, base, run, k)
				} else {
					_, err = tx.db.Exec("INSERT INTO runs VALUES(?,?,?,?,?,?,unixepoch())", run, k, j.ID, a.ID, snapshot, base)
				}
				if err != nil {
					return err
				}
				msg, err := tx.emit(message{Kind: "task.assign", Task: j.ID, Execution: run, From: j.Owner, To: a.ID, Text: j.Description})
				if err != nil {
					return err
				}
				j.recordAssignmentRef(msg.ID)
				j.Message = msg.ID
				a.Title = l.Title
				if a.Online {
					renameBlock = a.Block
					return nil
				}
				// Revalidate resume eligibility in the credential-issuing
				// transaction so any concurrent discuss.conclude, discuss.cancel,
				// or close failure during Prepare clears both Launch.ResumeSession
				// and the read ledger before Start runs.
				if resume := a.eligibleResumeSession(); resume != "" {
					l.ResumeSession = resume
				} else {
					l.ResumeSession = ""
					a.clearResume(true)
				}
				// This credential belongs to a new process. A restart before
				// Start returns must never probe its predecessor's pane.
				a.Block = ""
				a.LaunchUncertain = false
				a.SessionClosed = false
				a.Starting = true
				a.Online = true
				a.Current = msg.ID
				a.FirstDelivery = msg.ID
				a.UnclaimedLaunch = true
				l.Token = id(workerPrefix) + id("")
				l.PaneProof = id("") + id("")
				a.PaneProofHash = hash(l.PaneProof)
				l.Prompt = tx.prompt(msg)
				if _, err = tx.db.Exec("INSERT OR REPLACE INTO identities VALUES(?,?,?)", workerKey(l.Token), k, a.ID); err != nil {
					return err
				}
				return tx.setState(msg.ID, "delivering")
			})
			if e != nil {
				return e
			}
			if renameBlock != "" {
				bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
				if err := b.host.Rename(bounded, renameBlock, l.Title); err != nil {
					log.Printf("refresh worker label: %v", err)
				}
				cancel()
			}
			if l.Token == "" {
				continue
			}
			// A launch starts a new dashboard lifecycle, even if the worker
			// exits before Start returns. Discard any previous empty-session check.
			delete(b.cleanupRetry, k)
			block, session, startErr := b.host.Start(ctx, l)
			if e = b.update(ctx, k, func(tx *transaction) error {
				a := tx.member(l.Member)
				if startErr != nil {
					return tx.failLaunch(a, startErr.Error())
				}
				a.Starting = false
				tx.dirty = true
				if tx.RexSession != session {
					tx.Anchor = ""
				}
				tx.RexSession = session
				// Record the pane ID even if the worker exited before Start
				// returned (e.g. a quick failure), but never use it as an anchor.
				a.Block = block
				if a.Online {
					tx.SessionCleanupAt = 0
					tx.Anchor = block
					return tx.retireIfIdle(b, a)
				}
				return nil
			}); e != nil {
				return e
			}
		}
		if e = b.wake(ctx, k); e != nil {
			return e
		}
	}
	return nil
}

func (t *team) prompt(m message) string {
	receive := "Run agenta call receive."
	a := t.member(m.To)
	if a != nil {
		switch a.Provider {
		case "pi", "omp", "opencode":
			receive += " If shell access is restricted, use the agenta tool as a CLI bridge."
		case "codex":
			receive += " If the Codex sandbox blocks the Agenta Unix socket, request approval for the exact agenta call command. Report a blocker if approval is unavailable."
		}
	}
	instructions := "Agenta delivery " + m.ID + ". " + receive + " For truncated text use read with ref and view full, following each cursor."
	reports := "complete"
	if m.Kind == "task.assign" {
		reports = "complete, block, or fail"
		if a != nil && a.RoleInstructions != "" {
			instructions += " Follow role_instructions from receive within the assigned mode and plan."
		}
		j := t.task(m.Task)
		if j != nil && j.ReplyWait != "" {
			instructions += " If receive returns a reply_ref, read that reply in full, then continue the existing assignment."
		}
		if j != nil && j.Title != "" {
			instructions = j.Title + "\n" + instructions + " Use the first line verbatim as your English session title."
		}
		if j != nil && j.Mode == "write" {
			instructions += " Wait for delegated writes and accept reviewed child results before completing. Agenta rebases verified commits onto the root working branch."
		}
		if j != nil && j.activeHandoff() {
			instructions += " This is a replacement execution. Read the handoff checkpoint in required and verify the recorded progress against the current assigned inputs."
			if t.transferGit(j) != nil {
				instructions += " Your worktree includes the checkpoint. Amend the checkpoint commit with git commit --amend --reset-author -s, or create one signed-off commit if the checkpoint is the original base."
			}
		}
		if j != nil && (j.PlanRef != "" || j.Discussion != "" || j.BranchReview != "" || j.activeHandoff()) {
			if a == nil || !t.hasReadAssignment(a, j) {
				instructions += " Before starting, read every required file (topic, plan_ref, sections, sources, prior rounds and reports) via read with view full following each cursor, or open each path locally and call plan.confirm with ref and digest after reading."
			} else if j.PlanRef != "" {
				instructions += " Follow the plan_ref already read in this session."
			}
			if len(t.references(j)) > 0 {
				instructions += " Use references (key to ref) with read on demand for supporting details or unclear excerpts."
			}
		}
		if j != nil && j.Discussion != "" {
			instructions += " Proposal discussion turn (read-only). Engage directly with peers' arguments and include \"stance\" (" + strings.Join(allowedStances(j.DiscussionRound), "|") + ") in agenta call complete."
		}
		if j != nil && j.BranchReview != "" {
			instructions += " Review the existing branch read-only. Inspect the complete diff between review_base and review_commit, check changes since previous_commit if present, and account for every prior review_findings key. Call complete with reviewed_commit and a verdict of pass or gaps. Include open defects as findings and evidence for closed defects as resolved_findings. Do not change the branch."
		}
		if j != nil && j.ReviewerQueue != "" {
			if j.Feedback != "" {
				instructions += " Read feedback_ref in full. Correct the reviewed commit with git commit --amend -s, preserving the original base."
			}
			if j.Loop != nil && j.Feedback != "" {
				instructions += " Resolve each blocker or provide new counterevidence keyed by check ID. Use block for disputed requirements. Do not make empty amendments."
			}
			instructions += " Before coding, compare original sources, checks, callers and edge cases. If anything is missing or conflicting, block with details for the parent. Otherwise run agenta call plan.check with delivery and assessment. Include evidence keyed by every check ID in complete."
		} else if j != nil && j.ReviewOf != "" {
			if t.task(j.ReviewOf).requiresReviewCommit() {
				instructions += " Return reviewed_commit equal to review_commit."
			}
			if j.Round > 0 {
				instructions += " Verify previous feedback_ref against this candidate, inspect changes since previous_commit when available, then recheck the full diff for regressions. Use gaps only for actionable blocking defects with check IDs. Put optional suggestions under pass. Use block for ambiguous requirements. The parent can apply a newer approved plan to the blocked review’s write task."
			}
			instructions += " Independent read-only review. Check all sources including full audits for omissions across tasks. The task file is a specification only. Inspect the exact commit in receive. Include evidence keyed by every check ID and verdict pass or gaps in complete."
		}
		instructions += " Follow assignment instructions and check dependency result_path files. Respect read mode. For write tasks make one signed-off commit after verification. Report with agenta call complete using summary and verification before ending the turn. For long reports see agenta help result.prepare. Report an obstacle with block or fail."
	}
	instructions += ` Include "delivery":"` + m.ID + `" in the JSON for ` + reports + "."
	return instructions
}

const (
	uncertainWakeReason     = "Codex did not confirm queue delivery. Inspect the worker and retry only if the prompt was not received."
	uncertainDeliveryReason = "Worker did not confirm prompt delivery before daemon restart. Inspect the worker and retry only if the prompt was not received."
	uncertainSubmitPrefix   = "Worker failed to submit delivery: "
)

func isUncertainDeliveryReason(reason string) bool {
	return reason == uncertainWakeReason || reason == uncertainDeliveryReason || strings.HasPrefix(reason, uncertainSubmitPrefix)
}

func (tx *transaction) confirmDelivery(j *task) error {
	if j.State != "awaiting_result" || !isUncertainDeliveryReason(j.Reason) {
		return tx.confirmLaunch(j)
	}
	reason := j.Reason
	j.State, j.Reason = "assigned", ""
	tx.dirty = true
	if err := tx.updateQueuedNotice(j, j.Owner, "task.blocked", reason, "cancelled"); err != nil {
		return err
	}
	if j.Discussion != "" {
		if err := tx.updateQueuedNotice(j, j.Owner, "discussion.blocked", "", "cancelled"); err != nil {
			return err
		}
		tx.syncDiscussionState(tx.discussion(j.Discussion))
	}
	return nil
}

func (b *Broker) wake(ctx context.Context, k string) error {
	type delivery struct{ provider, session, id, prompt string }
	var pending []delivery
	var closing []workerClose
	var cleanup string
	var workers []string
	err := b.update(ctx, k, func(tx *transaction) error {
		for _, a := range tx.Members {
			if err := tx.retireIfIdle(b, a); err != nil {
				return err
			}
			if a.Provider != "codex" || a.Session == "" || a.TakenOver {
				continue
			}
			m, e := tx.pending(a)
			if errors.Is(e, sql.ErrNoRows) {
				continue
			}
			if e != nil {
				return e
			}
			if e = tx.setState(m.ID, "delivering"); e != nil {
				return e
			}
			a.Current = m.ID
			pending = append(pending, delivery{a.Provider, a.Session, m.ID, tx.prompt(m)})
		}
		for _, pane := range tx.PendingCloses {
			if pane.RetryAfter <= time.Now().Unix() {
				closing = append(closing, pane)
			}
		}
		cleanup, workers = b.sessionToClean(tx.team)
		return nil
	})
	if err != nil {
		return err
	}
	for _, pane := range closing {
		if err := b.closeRetired(ctx, k, pane); err != nil {
			return err
		}
	}
	if cleanup != "" {
		if err := b.cleanupSession(ctx, k, cleanup, workers); err != nil {
			return err
		}
	}
	for _, w := range pending {
		if err = b.host.Wake(ctx, w.provider, w.session, w.prompt); err != nil {
			if e := b.update(ctx, k, func(tx *transaction) error {
				m, e := tx.message(w.id)
				if e != nil {
					return e
				}
				if m.State != "delivering" {
					return nil
				}
				if e := tx.setState(m.ID, "uncertain"); e != nil {
					return e
				}
				// Never replay an ambiguous queue operation. The original
				// receipt can still arrive until the owner retries.
				if j := tx.task(m.Task); m.Kind == "task.assign" && j != nil && j.Message == m.ID && j.State == "assigned" {
					_, e = tx.awaitResult(j, uncertainWakeReason)
				}
				return e
			}); e != nil {
				return e
			}
		}
	}
	return b.wakeRoot(ctx, k)
}

func (b *Broker) Run(ctx context.Context, report func(error)) {
	probe := time.NewTicker(15 * time.Second)
	defer probe.Stop()
	for ctx.Err() == nil {
		ch := b.watch()
		if err := b.Tick(ctx); err != nil {
			report(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ch:
		case <-probe.C:
			if err := b.Probe(ctx); err != nil && ctx.Err() == nil {
				report(err)
			}
		}
	}
}

func (tx *transaction) bindTask(j *task, reviewers []workerRequest) error {
	if err := tx.reserveReviewers(j, reviewers); err != nil {
		return err
	}
	if j.FileTask {
		v := tx.PlanVersions[j.PlanRef]
		if v == nil || !markdown.ValidKey(j.Key) {
			return errors.New("provide a valid task key and plan_ref")
		}
		ref := v.Files["tasks/"+j.Key+".md"]
		if ref == "" {
			return fmt.Errorf("missing task file for %q", j.Key)
		}
		d := tx.Documents[ref]
		if j.Title == "" || j.Title == tx.Documents[j.Assignment].Title {
			j.Title = d.Title
		}
		j.Assignment = ref
		j.Description = "Read tasks/" + j.Key + ".md and follow its instructions."
	} else {
		j.Assignment = id("f")
		tx.stage(document{Kind: "assignment", Key: j.Key, Title: j.Title, Ref: j.Assignment, Task: j.ID, Path: filepath.Join("assignments", tx.ID, j.ID, "task.md")}, j.Description)
	}
	if (tx.requireTitle || j.Title != "") && !delivery.ValidTitle(j.Title) {
		return errors.New("supply title (or tasks[].title) as a short public English summary of the work, 1-72 ASCII characters starting with a letter or digit")
	}
	return nil
}
