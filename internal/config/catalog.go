package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/tenfyzhong/agenta/internal/adapter/options"
	"github.com/tenfyzhong/agenta/internal/paths"
)

const (
	catalogFile          = "config.toml"
	maxInstructionsBytes = 16 << 10
	maxProjectConfigSize = 1 << 20
	maxDescriptionBytes  = 2048
	maxRoleWorkers       = 128
)

// Catalog holds the effective worker and role templates for a workspace.
type Catalog struct {
	Workers map[string]Worker
	Roles   map[string]Role
}

// Worker identifies a CLI and its optional launch settings.
type Worker struct {
	Agent, Model, Effort, Profile, Description string
}

// Role describes a responsibility and its ordered worker choices. Instructions
// names the configured Markdown file. Use ReadInstructions to read its text.
type Role struct {
	Workers                         []string
	Mode, Description, Instructions string
	name                            string
	source                          catalogSource
}

type catalogSource struct {
	path, workspace string
}

// LoadCatalog reads user templates and applies the workspace's .agenta/config.toml.
// A workspace entry replaces an entire user entry of the same name.
func LoadCatalog(root string) (Catalog, error) {
	catalog := Catalog{
		Workers: make(map[string]Worker),
		Roles:   make(map[string]Role),
	}
	dir, err := paths.ConfigDir()
	if err != nil {
		return Catalog{}, fmt.Errorf("locate the Agenta config directory: %w", err)
	}
	global := catalogSource{path: filepath.Join(dir, catalogFile)}
	if data, err := os.ReadFile(global.path); err == nil {
		if err := catalog.merge(data, global); err != nil {
			return Catalog{}, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Catalog{}, fmt.Errorf("read Agenta config %q: %w", global.path, err)
	}
	if root != "" {
		project := catalogSource{path: filepath.Join(root, ".agenta", catalogFile), workspace: root}
		projectDir, err := project.openProjectDirectory()
		if err != nil {
			return Catalog{}, err
		}
		if projectDir != nil {
			defer projectDir.Close()
			if data, err := readRegularFile(projectDir, catalogFile, maxProjectConfigSize); err == nil {
				if err := catalog.merge(data, project); err != nil {
					return Catalog{}, err
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				return Catalog{}, fmt.Errorf("read Agenta config %q: %w", project.path, err)
			}
		}
	}
	if err := catalog.validateReferences(); err != nil {
		return Catalog{}, err
	}
	return catalog, nil
}

func (source catalogSource) openProjectDirectory() (*os.Root, error) {
	root, err := os.OpenRoot(source.workspace)
	if err != nil {
		return nil, fmt.Errorf("open workspace for Agenta config %q: %w", source.path, err)
	}
	defer root.Close()
	// Resolve .agenta within the workspace first. Opening the combined path
	// directly would follow an out-of-workspace .agenta symlink.
	dir, err := root.OpenRoot(".agenta")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open Agenta project config directory for %q: %w", source.path, err)
	}
	return dir, nil
}

func (c Catalog) merge(data []byte, source catalogSource) error {
	fields, err := parseFields(data)
	if err != nil {
		return fmt.Errorf("parse Agenta config %q: %w", source.path, err)
	}
	if source.workspace == "" {
		if _, err := decodeSettings(fields); err != nil {
			return fmt.Errorf("parse Agenta config %q: %w", source.path, err)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		switch key {
		case "workers", "roles":
			entries, ok := fields[key].(map[string]any)
			if !ok {
				return fmt.Errorf("Agenta config %q: %s must be a table", source.path, key)
			}
			for _, name := range slices.Sorted(maps.Keys(entries)) {
				if err := c.mergeEntry(key, name, entries[name], source); err != nil {
					return fmt.Errorf("Agenta config %q: %s.%s: %w", source.path, key, name, err)
				}
			}
		default:
			if source.workspace != "" {
				return fmt.Errorf("Agenta project config %q: unexpected field %q", source.path, key)
			}
		}
	}
	return nil
}

var catalogName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func (c Catalog) mergeEntry(kind, name string, value any, source catalogSource) error {
	if !catalogName.MatchString(name) {
		return errors.New("names must start with a letter or digit and contain only letters, digits, underscores or hyphens (up to 64 bytes)")
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return errors.New("must be a table")
	}
	if kind == "workers" {
		worker, err := decodeWorker(fields, source.workspace != "")
		if err != nil {
			return err
		}
		c.Workers[name] = worker
		return nil
	}
	role, err := decodeRole(fields)
	if err != nil {
		return err
	}
	role.name, role.source = name, source
	c.Roles[name] = role
	return nil
}

func templateString(fields map[string]any, key string) (string, error) {
	value, ok := fields[key].(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", key)
	}
	if key == "description" && len(value) > maxDescriptionBytes {
		return "", fmt.Errorf("description must be at most %d bytes", maxDescriptionBytes)
	}
	return value, nil
}

func decodeWorker(fields map[string]any, project bool) (Worker, error) {
	var worker Worker
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		value, err := templateString(fields, key)
		if err != nil {
			return Worker{}, err
		}
		switch key {
		case "agent":
			worker.Agent = value
		case "model":
			worker.Model = value
		case "effort":
			worker.Effort = value
		case "profile":
			if project {
				return Worker{}, errors.New("profile can only be set in the user configuration")
			}
			worker.Profile = value
		case "description":
			worker.Description = value
		default:
			return Worker{}, fmt.Errorf("unknown field %q", key)
		}
	}
	if worker.Agent == "" {
		return Worker{}, errors.New("agent is required")
	}
	if _, err := options.Args(worker.Agent, worker.Model, worker.Effort, worker.Profile); err != nil {
		return Worker{}, err
	}
	return worker, nil
}

func decodeRole(fields map[string]any) (Role, error) {
	var role Role
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if key == "workers" {
			names, err := decodeWorkerNames(fields[key])
			if err != nil {
				return Role{}, err
			}
			role.Workers = names
			continue
		}
		value, err := templateString(fields, key)
		if err != nil {
			return Role{}, err
		}
		switch key {
		case "description":
			role.Description = value
		case "instructions":
			if strings.TrimSpace(value) == "" {
				return Role{}, errors.New("instructions must name a file")
			}
			role.Instructions = value
		case "mode":
			switch value {
			case "read", "write":
				role.Mode = value
			default:
				return Role{}, errors.New("mode must be read or write")
			}
		default:
			return Role{}, fmt.Errorf("unknown field %q", key)
		}
	}
	if len(role.Workers) == 0 {
		return Role{}, errors.New("workers must list at least one worker")
	}
	return role, nil
}

func decodeWorkerNames(value any) ([]string, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, errors.New("workers must be an array of names")
	}
	if len(list) > maxRoleWorkers {
		return nil, fmt.Errorf("workers can list up to %d names", maxRoleWorkers)
	}
	names := make([]string, 0, len(list))
	seen := make(map[string]bool, len(list))
	for _, raw := range list {
		name, ok := raw.(string)
		if !ok {
			return nil, errors.New("workers must be an array of names")
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate worker %q", name)
		}
		seen[name] = true
		names = append(names, name)
	}
	return names, nil
}

func (c Catalog) validateReferences() error {
	for _, name := range slices.Sorted(maps.Keys(c.Roles)) {
		role := c.Roles[name]
		for _, worker := range role.Workers {
			if _, ok := c.Workers[worker]; !ok {
				return fmt.Errorf("Agenta config %q: roles.%s: unknown worker %q", role.source.path, name, worker)
			}
		}
	}
	return nil
}

// ReadInstructions reads this role's Markdown when configured.
func (r Role) ReadInstructions() (string, error) {
	if r.Instructions == "" {
		return "", nil
	}
	if r.source.path == "" {
		return "", errors.New("role has no configuration source")
	}
	text, err := r.source.readInstructions(r.Instructions)
	if err != nil {
		return "", fmt.Errorf("Agenta config %q: roles.%s.instructions %q: %w", r.source.path, r.name, r.Instructions, err)
	}
	return text, nil
}

func (source catalogSource) readInstructions(path string) (string, error) {
	name, err := filepath.Localize(path)
	if err != nil || path == "." {
		return "", errors.New("expected a relative file path without . or .. components")
	}
	var root *os.Root
	if source.workspace == "" {
		root, err = os.OpenRoot(filepath.Dir(source.path))
	} else {
		root, err = source.openProjectDirectory()
	}
	if err != nil {
		return "", err
	}
	if root == nil {
		return "", fs.ErrNotExist
	}
	defer root.Close()
	data, err := readRegularFile(root, name, maxInstructionsBytes)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", errors.New("expected UTF-8 text without NUL bytes")
	}
	if text := string(data); strings.TrimSpace(text) != "" {
		return text, nil
	}
	return "", errors.New("instructions file is empty")
}

func readRegularFile(root *os.Root, name string, max int64) ([]byte, error) {
	// Opening a FIFO with ordinary read flags would block before Stat can
	// establish that the file is regular.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("file exceeds %d bytes", max)
	}
	return data, nil
}
