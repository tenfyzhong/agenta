package bus

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/tenfyzhong/agenta/internal/adapter/options"
	"github.com/tenfyzhong/agenta/internal/config"
)

// Worker names select templates. They are distinct from runtime member IDs,
// which delegate has always returned under agent or agents.
type workerRequest struct {
	Agent, Role, Worker, Mode, Model, Effort string
}

func workerSelectionError(err error) error {
	return callError("worker_selection", short(err.Error(), 500),
		"Check the workspace's roles.list and workers.list. Correct invalid settings before delegating. To change a queue's settings, create a new queue.")
}

func (tx *transaction) listTemplates(method string, raw json.RawMessage) (any, error) {
	var p struct{ After int }
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.After < 0 {
		return nil, errors.New("invalid cursor")
	}
	catalog, err := config.LoadCatalog(tx.Root)
	if err != nil {
		return nil, workerSelectionError(err)
	}
	if method == "roles.list" {
		return templatePage("roles", catalog.Roles, p.After, func(name string, r config.Role) object {
			return object{
				"name": name, "description": r.Description, "workers": r.Workers, "mode": r.Mode,
				"has_instructions": r.Instructions != "",
			}
		}), nil
	}
	return templatePage("workers", catalog.Workers, p.After, func(name string, w config.Worker) object {
		return object{
			"name": name, "agent": w.Agent, "description": w.Description,
			"model": w.Model, "effort": w.Effort, "profile": w.Profile,
			"supports_model": options.SupportsModel(w.Agent), "supports_profile": options.SupportsProfile(w.Agent),
			"efforts": options.Efforts(w.Agent),
		}
	}), nil
}

func templatePage[T any](key string, catalog map[string]T, after int, describe func(string, T) object) object {
	names := slices.Sorted(maps.Keys(catalog))
	start := min(after, len(names))
	end := min(start+20, len(names))
	entries := make([]object, 0, end-start)
	for _, name := range names[start:end] {
		entries = append(entries, describe(name, catalog[name]))
	}
	page := object{key: entries}
	if end < len(names) {
		page["cursor"] = end
	}
	return page
}

// Resolve only when creating a queue. Retries and follow-ups use the original
// settings and Markdown even if the user has edited or removed the templates.
func (p workerRequest) resolve(root string) (member, error) {
	var catalog config.Catalog
	if p.Worker != "" || p.Role != "" {
		var err error
		catalog, err = config.LoadCatalog(root)
		if err != nil {
			return member{}, err
		}
	}
	role, known := catalog.Roles[p.Role]
	if known {
		if p.Worker == "" {
			p.Worker = role.Workers[0]
		}
		if !slices.Contains(role.Workers, p.Worker) {
			return member{}, fmt.Errorf("worker %q is not a candidate for role %q", p.Worker, p.Role)
		}
		if role.Mode == "read" && p.Mode == "write" {
			return member{}, fmt.Errorf("role %q is read-only", p.Role)
		}
	} else if p.Role != "" && (p.Agent == "" || p.Worker != "") {
		return member{}, fmt.Errorf("unknown role %q. See roles.list", p.Role)
	}
	var w config.Worker
	if p.Worker != "" {
		var ok bool
		w, ok = catalog.Workers[p.Worker]
		if !ok {
			return member{}, fmt.Errorf("unknown worker %q. See workers.list", p.Worker)
		}
		if p.Agent != "" && p.Agent != w.Agent {
			return member{}, fmt.Errorf("worker %q requires agent %q", p.Worker, w.Agent)
		}
		p.Agent = w.Agent
	}
	if p.Agent == "" {
		return member{}, errors.New("choose an agent, worker or role. See workers.list and roles.list")
	}
	m := member{
		Provider: p.Agent, Role: p.Role, Worker: p.Worker, Mode: cmp.Or(p.Mode, "read"),
		Model: cmp.Or(p.Model, w.Model), Effort: cmp.Or(p.Effort, w.Effort), Profile: w.Profile,
	}
	if _, err := options.Args(m.Provider, m.Model, m.Effort, m.Profile); err != nil {
		return member{}, err
	}
	instructions, err := role.ReadInstructions()
	if err != nil {
		return member{}, err
	}
	m.RoleInstructions = instructions
	return m, nil
}

func (p workerRequest) matches(a *member) bool {
	return (p.Agent == "" || p.Agent == a.Provider) &&
		(p.Mode == "" || p.Mode == a.Mode) &&
		(p.Worker == "" || p.Worker == a.Worker) &&
		(p.Role == "" || p.Role == a.Role) &&
		(p.Model == "" || p.Model == a.Model) &&
		(p.Effort == "" || p.Effort == a.Effort)
}

func (a *member) describeWorker(out object) {
	out["provider"], out["role"], out["worker"], out["mode"] = a.Provider, a.Role, a.Worker, a.Mode
	out["model"], out["effort"], out["profile"] = a.Model, a.Effort, a.Profile
}
