package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/tenfyzhong/agenta/internal/markdown"
)

type artifactInput struct {
	Task string `json:"task"`
	Key  string `json:"key"`
}

func init() {
	helpTopics["task.update"] = helpTopic{
		summary: "Update queued work owned by this parent. Use read for the current scheduling_revision.",
		fields: map[string]string{
			"task":              "Task in waiting or paused state.",
			"expected_revision": "Required current scheduling_revision from read.",
			"depends_on":        "Replace prerequisites with task IDs. An empty array clears them.",
			"artifact_inputs":   "Replace the required artifact inputs with {task,key} entries. An empty array clears them.",
			"priority":          "Higher integers give ready tasks priority.",
			"queue":             "Move unpinned work to an existing owned queue with matching access mode.",
			"write_paths":       "Replace declared repo-relative file or directory paths for a write.",
		},
	}
	helpTopics["artifact.publish"] = helpTopic{
		summary: "Publish a versioned Markdown artifact during the current task so other tasks can start using it.",
		fields: map[string]string{
			"delivery":       "ID of the current task assignment.",
			"input_revision": "Current input_revision from the assignment or task read after refresh.",
			"key":            "Artifact name such as api-contract.",
			"text":           "Artifact Markdown body, up to 64 KiB.",
		},
	}
	delegate := helpTopics["delegate"]
	delegate.fields["tasks.artifact_inputs"] = "Prerequisite artifacts as {task,key} entries. Task accepts a submission key or existing task ID."
	delegate.fields["tasks.write_paths"] = "Repo-relative files or directory subtrees this write expects to change. Overlap notices are advisory."
	team := helpTopics["team"]
	team.guidance = append(team.guidance, "Use task.update to adjust owned queued work, artifact.publish for intermediate Markdown, and tasks[].write_paths to surface overlapping writes.")
	helpTopics["team"] = team
}

// Both final results and intermediate artifacts are edges in the same graph.
// Only final-result edges order the producers and consumers in time.
func (t *team) validateDependencies() error {
	index := make(map[string]*task, len(t.Tasks))
	for _, j := range t.Tasks {
		index[j.ID] = j
	}
	type color byte
	const (
		active color = iota + 1
		finished
	)
	colors := make(map[string]color, len(index))
	var visit func(string) error
	visit = func(id string) error {
		switch colors[id] {
		case active:
			return errors.New("cyclic dependencies")
		case finished:
			return nil
		}
		j := index[id]
		if j == nil {
			return fmt.Errorf("unknown dependency %q", id)
		}
		colors[id] = active
		for _, dep := range j.Dependencies {
			if err := visit(dep); err != nil {
				return err
			}
		}
		for _, input := range j.ArtifactInputs {
			if err := visit(input.Task); err != nil {
				return err
			}
		}
		colors[id] = finished
		return nil
	}
	for _, j := range t.Tasks {
		if err := visit(j.ID); err != nil {
			return err
		}
	}
	return nil
}

func validateTaskInputs(deps []string, artifacts []artifactInput) error {
	if len(deps)+len(artifacts) > 128 {
		return errors.New("use at most 128 dependencies and artifact inputs")
	}
	seen := make(map[string]bool, len(deps))
	for _, dep := range deps {
		if seen[dep] {
			return fmt.Errorf("duplicate dependency %q", dep)
		}
		seen[dep] = true
	}
	inputs := make(map[artifactInput]bool, len(artifacts))
	for _, input := range artifacts {
		if !markdown.ValidKey(input.Key) || inputs[input] {
			return fmt.Errorf("invalid or duplicate artifact input %q", input.Key)
		}
		inputs[input] = true
	}
	return nil
}

func validateWritePaths(mode string, paths []string) error {
	if len(paths) > 32 || len(paths) > 0 && mode != "write" {
		return errors.New("declare up to 32 paths on write tasks")
	}
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		if p == "" || p == "." || p == ".." || p == ".git" || strings.HasPrefix(p, "../") ||
			strings.HasPrefix(p, ".git/") || strings.HasPrefix(p, "/") || len(p) > 256 || path.Clean(p) != p ||
			strings.ContainsAny(p, "\\:*?") || strings.IndexFunc(p, unicode.IsControl) != -1 || seen[p] {
			return fmt.Errorf("invalid or duplicate repo-relative write path %q", p)
		}
		seen[p] = true
	}
	return nil
}

func (tx *transaction) updateTask(raw json.RawMessage) (object, error) {
	var p struct {
		Task             string
		ExpectedRevision *int             `json:"expected_revision"`
		DependsOn        *[]string        `json:"depends_on"`
		ArtifactInputs   *[]artifactInput `json:"artifact_inputs"`
		Priority         *int
		Queue            *string
		WritePaths       *[]string `json:"write_paths"`
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	j := tx.task(p.Task)
	if j == nil || j.Owner != tx.me.ID {
		return nil, errors.New("operation requires the delegating parent")
	}
	if (j.State != "waiting" && j.State != "paused") || j.Discussion != "" || j.ReviewOf != "" || j.BranchReview != "" {
		return nil, errors.New("only queued work can be updated")
	}
	if p.ExpectedRevision == nil || *p.ExpectedRevision != j.SchedulingRevision {
		return nil, errors.New("read the task and supply its current scheduling_revision as expected_revision")
	}
	before := tx.writeOverlaps()
	deps, artifacts, paths := j.Dependencies, j.ArtifactInputs, j.WritePaths
	priority, queue := j.Priority, j.Queue
	if p.DependsOn != nil {
		deps = *p.DependsOn
	}
	if p.ArtifactInputs != nil {
		artifacts = *p.ArtifactInputs
	}
	if p.WritePaths != nil {
		paths = *p.WritePaths
	}
	if p.Priority != nil {
		priority = *p.Priority
	}
	if p.Queue != nil && *p.Queue != queue {
		if j.pinnedWriter() != "" || j.ReviewerQueue != "" || j.retainedReplyWorker() != "" || j.activeHandoff() {
			return nil, errors.New("a task with a pinned worker, reserved reviewer, or pending continuation cannot change queues")
		}
		queue = *p.Queue
		if !slices.ContainsFunc(tx.Members, func(a *member) bool {
			return a.Queue == queue && a.Parent == j.Owner && a.Mode == j.Mode && a.ReviewsQueue == ""
		}) {
			return nil, errors.New("choose an existing owned work queue with the task's access mode")
		}
	}
	if err := validateTaskInputs(deps, artifacts); err != nil {
		return nil, err
	}
	if err := validateWritePaths(j.Mode, paths); err != nil {
		return nil, err
	}
	inputsChanged := !slices.Equal(deps, j.Dependencies) || !slices.Equal(artifacts, j.ArtifactInputs)
	if inputsChanged && j.activeHandoff() {
		return nil, errors.New("a task with a handoff checkpoint retains its dependency versions")
	}
	if inputsChanged || !slices.Equal(paths, j.WritePaths) || priority != j.Priority || queue != j.Queue {
		j.Dependencies, j.ArtifactInputs, j.WritePaths, j.Priority, j.Queue = deps, artifacts, paths, priority, queue
		if err := tx.validateDependencies(); err != nil {
			return nil, err
		}
		if tx.capacityUsed() > 6 {
			return nil, errors.New("team limit is six workers")
		}
		if inputsChanged {
			if err := tx.invalidateArtifacts(j); err != nil {
				return nil, err
			}
			j.renewInputs()
		}
		j.SchedulingRevision++
		tx.dirty = true
	}
	overlaps, err := tx.announceWriteOverlaps(before)
	if err != nil {
		return nil, err
	}
	return object{"task": j.ID, "state": j.State, "queue": j.Queue, "revision": j.SchedulingRevision, "overlaps": overlaps}, nil
}

func (t *team) artifactVersion(input artifactInput) (version, bool) {
	if j := t.task(input.Task); j != nil && !j.Hold {
		v := j.Artifacts[input.Key]
		return v, v.Ref != "" && !v.Stale
	}
	return version{}, false
}

func (tx *transaction) publishArtifact(raw json.RawMessage) (object, error) {
	var p struct {
		Delivery, Key, Text string
		InputRevision       *int `json:"input_revision"`
	}
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	j := tx.task(tx.me.Active)
	if j == nil || j.Worker != tx.me.ID || j.State != "running" || j.Hold ||
		p.Delivery == "" || p.Delivery != j.Message || j.Message != tx.me.Current ||
		p.InputRevision == nil || *p.InputRevision != j.InputRevision ||
		j.Discussion != "" || j.ReviewOf != "" || j.BranchReview != "" {
		return nil, errors.New("publish from the current received assignment with the current input_revision")
	}
	m, err := tx.message(p.Delivery)
	if err != nil || m.State != "acknowledged" || m.Kind != "task.assign" || m.Execution != j.Execution {
		return nil, errors.New("read the current delivery before publishing")
	}
	if err := tx.requirePlanRead(j); err != nil {
		return nil, err
	}
	if err := tx.checkTaskPlan(j); err != nil {
		return nil, err
	}
	if !markdown.ValidKey(p.Key) || len(p.Text) > 65536 || markdown.ValidateString(p.Text) != nil {
		return nil, errors.New("use a valid artifact key and UTF-8 Markdown up to 64 KiB")
	}
	if j.Artifacts == nil {
		j.Artifacts = make(map[string]version)
	}
	old := j.Artifacts[p.Key]
	if old.Ref == "" && len(j.Artifacts) >= 32 {
		return nil, errors.New("publish at most 32 named artifacts per task")
	}
	if old.Ref != "" && !old.Stale && tx.Documents[old.Ref].Digest == hash(p.Text) {
		return artifactReceipt(old), nil
	}
	ref := id("f")
	next := version{Task: j.ID, Ref: ref, Summary: short(p.Text, 480), Artifact: p.Key, ArtifactVersion: old.ArtifactVersion + 1}
	tx.stage(document{
		Ref: ref, Kind: "artifact", Key: p.Key, Task: j.ID, Execution: j.Execution, Title: "Artifact " + p.Key, ArtifactVersion: next.ArtifactVersion,
		Path: filepath.Join("artifacts", tx.ID, j.ID, p.Key, ref+".md"),
	}, p.Text)
	j.Artifacts[p.Key] = next
	if old.Ref != "" {
		if err := tx.holdDependents(j.ID, ref, func(v version) bool {
			return v.Ref == old.Ref && v.Artifact == p.Key
		}); err != nil {
			return nil, err
		}
	}
	if _, err := tx.emit(message{From: j.Worker, To: j.Owner, Task: j.ID, Execution: j.Execution, Kind: "artifact.published", Text: ref}); err != nil {
		return nil, err
	}
	return artifactReceipt(next), nil
}

func artifactReceipt(v version) object {
	return object{"task": v.Task, "key": v.Artifact, "ref": v.Ref, "version": v.ArtifactVersion}
}

func referencesResult(kind string) bool {
	switch kind {
	case "task.result", "task.review", "context.updated", "artifact.published":
		return true
	default:
		return false
	}
}

func (tx *transaction) resultNoticeBody(ref string) (string, error) {
	if ref == "" {
		return "A dependency was invalidated. Ask the parent to refresh after a replacement is available.", nil
	}
	if d := tx.Documents[ref]; d.Kind == "artifact" {
		return d.Title, nil
	}
	var body string
	err := tx.db.QueryRow("SELECT body FROM results WHERE team=? AND ref=?", tx.ID, ref).Scan(&body)
	return body, err
}

func (j *task) markArtifactsStale() bool {
	var changed bool
	for key, v := range j.Artifacts {
		if !v.Stale {
			v.Stale = true
			j.Artifacts[key] = v
			changed = true
		}
	}
	return changed
}

func (tx *transaction) invalidateArtifacts(j *task) error {
	if !j.markArtifactsStale() {
		return nil
	}
	tx.dirty = true
	return tx.holdDependents(j.ID, "", func(v version) bool { return v.Artifact != "" })
}

// Hold pinned consumers without rewriting what they read. Once any one of a
// task's inputs is stale, all of its outputs can be stale, including artifacts
// published before the task completed.
func (tx *transaction) holdDependents(source, replacement string, changed func(version) bool) error {
	type edge struct {
		consumer *task
		input    version
	}
	bySource := make(map[string][]edge)
	for _, j := range tx.Tasks {
		if j.State == "cancelled" || !j.queuedHandoff() && (j.State == "waiting" || j.State == "preparing") {
			continue
		}
		for _, v := range tx.handoffInputs(j) {
			bySource[v.Task] = append(bySource[v.Task], edge{consumer: j, input: v})
		}
	}
	sender := tx.task(source).Owner
	if tx.me != nil {
		sender = tx.me.ID
	}
	seen := map[string]bool{source: true}
	queue := []string{source}
	for n := 0; n < len(queue); n++ {
		for _, edge := range bySource[queue[n]] {
			j := edge.consumer
			if seen[j.ID] || n == 0 && !changed(edge.input) {
				continue
			}
			if j.inFrozenBatch() {
				return errors.New("wait for dependent work to finish integrating before revising its input")
			}
			seen[j.ID] = true
			queue = append(queue, j.ID)
			if err := tx.holdForStaleInputs(j, sender, replacement); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *transaction) holdForStaleInputs(j *task, sender, replacement string) error {
	if j.Hold && j.queuedHandoff() {
		return nil
	}
	j.Hold = true
	j.Reason = staleDependencyReason
	j.markArtifactsStale()
	if j.Worker != "" && !j.queuedHandoff() {
		if _, err := tx.emit(message{From: sender, To: j.Worker, Task: j.ID, Execution: j.Execution, Kind: "context.updated", Text: replacement}); err != nil {
			return err
		}
	}
	_, err := tx.emit(message{From: j.Worker, To: j.Owner, Kind: "task.blocked", Task: j.ID, Execution: j.Execution, Text: j.Reason})
	return err
}

type writeOverlap struct {
	Task  string   `json:"task"`
	Other string   `json:"other"`
	Paths []string `json:"paths"`
}

func (t *team) writeOverlaps() []writeOverlap {
	var candidates []*task
	for _, j := range t.Tasks {
		if len(j.WritePaths) > 0 && !j.finished() {
			candidates = append(candidates, j)
		}
	}
	ancestors := make(map[string]map[string]bool)
	orderedAfter := func(j, earlier *task) bool {
		if ancestors[j.ID] == nil {
			reached := make(map[string]bool)
			stack := slices.Clone(j.Dependencies)
			for len(stack) > 0 {
				dep := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				if reached[dep] {
					continue
				}
				reached[dep] = true
				if target := t.task(dep); target != nil {
					stack = append(stack, target.Dependencies...)
				}
			}
			ancestors[j.ID] = reached
		}
		return ancestors[j.ID][earlier.ID]
	}
	var overlaps []writeOverlap
	for i, j := range candidates {
		for _, peer := range candidates[i+1:] {
			paths := intersectPaths(j.WritePaths, peer.WritePaths)
			if len(paths) > 0 && !orderedAfter(j, peer) && !orderedAfter(peer, j) {
				overlaps = append(overlaps, writeOverlap{Task: j.ID, Other: peer.ID, Paths: paths})
			}
		}
	}
	return overlaps
}

func intersectPaths(left, right []string) []string {
	var paths []string
	for _, a := range left {
		for _, b := range right {
			switch {
			case a == b || strings.HasPrefix(a, b+"/"):
				paths = append(paths, a)
			case strings.HasPrefix(b, a+"/"):
				paths = append(paths, b)
			}
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func (tx *transaction) announceWriteOverlaps(previous []writeOverlap) ([]writeOverlap, error) {
	before := make(map[[2]string][]string, len(previous))
	for _, overlap := range previous {
		before[[2]string{overlap.Task, overlap.Other}] = overlap.Paths
	}
	var newOverlaps []writeOverlap
	for _, overlap := range tx.writeOverlaps() {
		old := before[[2]string{overlap.Task, overlap.Other}]
		newPaths := slices.DeleteFunc(slices.Clone(overlap.Paths), func(p string) bool { return slices.Contains(old, p) })
		if len(newPaths) == 0 {
			continue
		}
		j, peer := tx.task(overlap.Task), tx.task(overlap.Other)
		for _, pair := range [][2]*task{{j, peer}, {peer, j}} {
			current, other := pair[0], pair[1]
			body := fmt.Sprintf("Declared write overlap with task %s at %s. Coordinate edits or order the tasks.",
				other.ID, strings.Join(newPaths[:min(len(newPaths), 8)], ", "))
			if _, err := tx.emit(message{From: tx.me.ID, To: current.Owner, Task: current.ID, Kind: "task.overlap", Text: body}); err != nil {
				return nil, err
			}
			if j.Owner == peer.Owner {
				break
			}
		}
		overlap.Paths = newPaths
		newOverlaps = append(newOverlaps, overlap)
	}
	return newOverlaps, nil
}
