package bus

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/tenfyzhong/agenta/internal/markdown"
	"go.yaml.in/yaml/v3"
)

type document struct {
	ArtifactVersion int               `json:"artifact_version,omitempty"`
	Checkpoint      *taskCheckpoint   `json:"checkpoint,omitempty"`
	Evidence        map[string]string `json:"evidence,omitempty"`
	Execution       string            `json:"execution,omitempty"`
	Ref             string            `json:"ref"`
	Path            string            `json:"path"`
	Digest          string            `json:"digest"`
	Kind            string            `json:"kind"`
	State           string            `json:"state,omitempty"`
	Key             string            `json:"key,omitempty"`
	Title           string            `json:"title,omitempty"`
	SourceKeys      []string          `json:"source_keys,omitempty"`
	CheckIDs        []string          `json:"check_ids,omitempty"`
	Requires        []string          `json:"requires,omitempty"`
	PlanRef         string            `json:"plan_ref,omitempty"`
	Discussion      string            `json:"discussion,omitempty"`
	Task            string            `json:"task,omitempty"`
	Verification    string            `json:"verification,omitempty"`
}

type draft struct {
	Author, Title, Task, Execution, Delivery string
	InputRevision                            int
	DiscussionSummary, DiscussionDigest      string
}

func (tx *transaction) describe(ref string) document {
	d := tx.Documents[ref]
	d.Checkpoint = nil
	d.SourceKeys = nil // The delivery already separates required files and optional references.
	d.Evidence = nil   // Report evidence is served by reference, never copied into assignment metadata.
	if d.Path != "" {
		d.Path = filepath.Join(tx.home, d.Path)
	}
	return d
}

func (tx *transaction) stage(d document, body string) {
	if tx.Documents == nil {
		tx.Documents = map[string]document{}
	}
	if tx.files == nil {
		tx.files = map[string]string{}
	}
	d.Digest = hash(body)
	tx.files[d.Path] = body
	tx.Documents[d.Ref] = d
	tx.dirty = true
}

func (tx *transaction) draftDir(ref string) string { return filepath.Join("drafts", tx.ID, ref) }

func (tx *transaction) prepareDraft(result bool, raw json.RawMessage) (object, error) {
	d := draft{Author: tx.me.ID}
	ref, name := id("d"), "plan.md"
	var source, sourceBody string
	if result {
		if err := decode(raw, &struct{}{}); err != nil {
			return nil, err
		}
		j := tx.task(tx.me.Active)
		if j == nil || j.Worker != tx.me.ID || j.Message != tx.me.Current || j.Execution == "" || j.State == "assigned" {
			return nil, errors.New("receive an active task first")
		}
		d.Task, d.Execution, d.Delivery, d.InputRevision = j.ID, j.Execution, j.Message, j.InputRevision
		ref, name = id("r"), "result.md"
	} else {
		var p struct {
			Title          string
			FromDiscussion string `json:"from_discussion"`
		}
		if err := decode(raw, &p); err != nil {
			return nil, err
		}
		if len(p.Title) > 240 || strings.ContainsAny(p.Title, "\r\n") {
			return nil, errors.New("expected a short plan title")
		}
		d.Title = p.Title
		if p.FromDiscussion != "" {
			var err error
			source, sourceBody, err = tx.discussionPlanSource(p.FromDiscussion, &d)
			if err != nil {
				return nil, err
			}
		}
	}
	dir := tx.draftDir(ref)
	if !result {
		tx.stageDraft = dir
	}
	if tx.files == nil {
		tx.files = map[string]string{}
	}
	tx.files[filepath.Join(dir, name)] = ""
	if source != "" {
		tx.files[filepath.Join(dir, source)] = sourceBody
	}
	if tx.Drafts == nil {
		tx.Drafts = map[string]draft{}
	}
	tx.Drafts[ref] = d
	tx.dirty = true
	path := filepath.Join(tx.home, dir, name)
	if result {
		return object{"result_ref": ref, "path": path,
			"next": "Write the report at path. Run agenta call complete with summary, verification and result_ref. A valid result_ref binds the report to this delivery."}, nil
	}
	out := object{"draft_id": ref, "directory": filepath.Dir(path), "plan_file": path,
		"next": "Write shared constraints and decisions in plan_file. Put the verbatim request in sources/, task excerpts in sources/scoped/ and full audits in sources/reference/. Map requirements to tasks/*.md checks. See agenta help plan. Run agenta call plan.create with draft_id, or plan.revise with draft_id and plan_ref."}
	if source != "" {
		out["discussion_summary_ref"] = d.DiscussionSummary
		out["discussion_source"] = filepath.Join(tx.home, dir, source)
	}
	return out, nil
}

func parseAssignment(d *document, body string, mapped map[string]string) error {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	meta, rest, ok := strings.Cut(strings.TrimPrefix(normalized, "---\n"), "\n---\n")
	if !strings.HasPrefix(normalized, "---\n") || !ok || len(meta) > 8192 || strings.TrimSpace(rest) == "" {
		return errors.New("task needs YAML front matter and instructions")
	}
	var header struct {
		Key, Title     string
		Requires, Uses []string
		Checks         []struct{ ID, Source, Requirement, Acceptance string }
	}
	dec := yaml.NewDecoder(strings.NewReader(meta))
	dec.KnownFields(true)
	if err := dec.Decode(&header); err != nil {
		return err
	}
	if header.Key != d.Key || len(header.Title) > 240 || strings.ContainsAny(header.Title, "\r\n") {
		return errors.New("task key must match its filename and title must be short")
	}
	seen := map[string]bool{}
	for _, key := range header.Requires {
		if !markdown.ValidKey(key) || seen[key] {
			return errors.New("invalid or duplicate required section")
		}
		seen[key] = true
	}
	for _, key := range header.Uses {
		if !markdown.ValidKey(key) || slices.Contains(d.SourceKeys, key) {
			return errors.New("invalid or duplicate source in uses")
		}
		d.SourceKeys = append(d.SourceKeys, key)
	}
	for _, c := range header.Checks {
		if !markdown.ValidKey(c.ID) || mapped[c.ID] != "" || !markdown.ValidKey(c.Source) ||
			strings.TrimSpace(c.Requirement) == "" || strings.TrimSpace(c.Acceptance) == "" {
			return errors.New("checks need unique IDs, a source key, requirement and acceptance")
		}
		mapped[c.ID] = c.Source
		if !slices.Contains(d.SourceKeys, c.Source) {
			d.SourceKeys = append(d.SourceKeys, c.Source)
		}
		d.CheckIDs = append(d.CheckIDs, c.ID)
	}
	d.Title, d.Requires = header.Title, header.Requires
	return nil
}

func (tx *transaction) importPlan(v *planVersion, ref string) error {
	draft, ok := tx.Drafts[ref]
	if !ok || draft.Author != tx.me.ID || draft.Task != "" {
		return errors.New("unknown plan draft")
	}
	v.Title = draft.Title
	v.Files = map[string]string{}
	root, err := os.OpenRoot(tx.home)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dir := tx.draftDir(ref)
	mapped := map[string]string{}
	sources := map[string]string{}
	hasGlobal := false
	err = markdown.WalkPlan(root, dir, func(name, body string) error {
		key := strings.TrimSuffix(filepath.Base(name), ".md")
		doc := document{Ref: id("f"), Key: key, Path: filepath.Join(tx.planDir, name), PlanRef: v.Ref}
		parent := filepath.Dir(name)
		switch {
		case name == "plan.md":
			doc.Ref, doc.Kind, doc.Title = v.Ref, "plan", v.Title
		case parent == "tasks":
			doc.Kind = "task"
		case parent == "sections":
			doc.Kind = "section"
		case parent == markdown.GlobalSources, parent == markdown.ScopedSources, parent == markdown.ReferenceSources:
			if sources[key] != "" {
				return fmt.Errorf("duplicate source key %q", key)
			}
			sources[key] = parent
			hasGlobal = hasGlobal || parent == markdown.GlobalSources
			doc.Kind = "source"
			v.Sources = append(v.Sources, doc.Ref)
		default:
			return fmt.Errorf("unexpected plan file %q", name)
		}
		if doc.Kind == "task" {
			if err := parseAssignment(&doc, body, mapped); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		v.Files[name] = doc.Ref
		tx.stage(doc, body)
		return nil
	})
	if err != nil {
		return err
	}
	if draft.DiscussionSummary != "" {
		ref := v.Files[discussionSourcePath(draft.DiscussionSummary)]
		if ref == "" || tx.Documents[ref].Digest != draft.DiscussionDigest {
			return errors.New("the imported discussion source has been removed or modified")
		}
		v.DiscussionSummary = draft.DiscussionSummary
	}
	if len(sources) > 0 && !hasGlobal {
		return errors.New("include the original request in sources/<key>.md for all workers")
	}
	covered := map[string]bool{}
	for check, key := range mapped {
		if sources[key] == "" {
			return fmt.Errorf("check %s references missing source %q", check, key)
		}
		covered[key] = true
	}
	for _, id := range v.Files {
		doc := tx.Documents[id]
		if doc.Kind == "source" && sources[doc.Key] != markdown.ReferenceSources && !covered[doc.Key] {
			return fmt.Errorf("unmapped source %q: add a task check", doc.Key)
		}
		if len(v.Sources) > 0 && doc.Kind == "task" && len(doc.CheckIDs) == 0 {
			return fmt.Errorf("task %q needs checks for the original sources", doc.Key)
		}
		for _, key := range doc.SourceKeys {
			if sources[key] == "" {
				return fmt.Errorf("task %q references missing source %q", doc.Key, key)
			}
		}
		for _, key := range doc.Requires {
			if v.Files["sections/"+key+".md"] == "" {
				return fmt.Errorf("missing section %q", key)
			}
		}
	}
	delete(tx.Drafts, ref)
	tx.usedDraft = dir
	return nil
}

// Keep one verified document for sequential cursor reads. Final validation at
// approval, dispatch and completion always rehashes the assigned files.
type pageCache struct {
	sync.Mutex
	info   os.FileInfo
	digest string
	text   []rune
}

func (tx *transaction) readPage(ref, view string, after int64, out object) (int64, error) {
	doc, ok := tx.Documents[ref]
	if !ok {
		return 0, errors.New("unknown document")
	}
	root, err := os.OpenRoot(tx.home)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	f, info, err := markdown.Open(root, doc.Path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	cache := tx.pages
	cache.Lock()
	defer cache.Unlock()
	if after == 0 || cache.digest != doc.Digest || !os.SameFile(cache.info, info) || cache.info.Size() != info.Size() || !cache.info.ModTime().Equal(info.ModTime()) {
		body, err := markdown.Body(f, doc.Digest)
		if err != nil {
			return 0, err
		}
		cache.text, cache.digest, cache.info = []rune(body), doc.Digest, info
	}
	text, cursor := runePage(cache.text, view, after)
	out["text"] = text
	if cursor != 0 {
		out["cursor"] = cursor
	}
	return cursor, nil
}
