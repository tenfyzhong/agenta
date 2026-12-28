// Package setup installs the Agenta endpoint in user-owned MCP client settings.
package setup

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

type Credential struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

type Result struct {
	HookPath      string `json:"hook_path,omitempty"`
	Name          string `json:"agent"`
	Path          string `json:"path"`
	ExtensionPath string `json:"extension_path,omitempty"`
	Changed       bool   `json:"changed"`
}

type target struct {
	Result
	hooks    fileEdit
	config   fileEdit
	ext      *extensionPlan
	previous string
}

type fileEdit struct {
	before, after []byte
	info          os.FileInfo
}

// Configure validates all selected clients before requesting credentials.
// A nil issuer previews the selected files only when dryRun is set.
func Configure(names []string, dryRun bool, issue func(string) (Credential, error)) ([]Result, error) {
	files, err := selectClients(names)
	if err != nil {
		return nil, err
	}
	for i := range files {
		f := &files[i]
		f.config.before, f.config.info, err = readConfig(f.Path)
		if err != nil {
			return nil, err
		}
		// Validate the complete edit, including inline tables and nested objects.
		_, f.previous, err = patch(f.Name, f.config.before, Credential{URL: "http://127.0.0.1:1/mcp", Token: "client_preview"})
		if err != nil {
			return nil, fmt.Errorf("check %s: %w", f.Path, err)
		}
		if f.Name == "agy" {
			f.HookPath = filepath.Join(filepath.Dir(f.Path), "hooks.json")
			f.hooks, err = workerHooks(f.HookPath, false)
			if err != nil {
				return nil, err
			}
		}
		f.ext, err = prepareExtension(f.Name, f.Path)
		if err != nil {
			return nil, err
		}
		if f.ext != nil {
			f.ExtensionPath = f.ext.dir
		}
	}
	var results []Result
	for i := range files {
		f := &files[i]
		if !dryRun {
			c, err := issue(f.previous)
			if err != nil {
				return nil, err
			}
			if !localEndpoint(c.URL) || !strings.HasPrefix(c.Token, "client_") {
				return nil, errors.New("invalid MCP credentials from the local service")
			}
			f.config.after, _, err = patch(f.Name, f.config.before, c)
			if err != nil {
				return nil, fmt.Errorf("configure %s: %w", f.Path, err)
			}
			f.Changed = f.config.changed() || f.ext.changed() || f.HookPath != "" && f.hooks.changed()
		}
		results = append(results, f.Result)
	}
	for i := range files {
		if f := &files[i]; f.Changed {
			if f.config.changed() {
				if err := f.config.save(f.Path); err != nil {
					return nil, err
				}
			}
			if f.HookPath != "" && f.hooks.changed() {
				if err := f.hooks.save(f.HookPath); err != nil {
					return nil, err
				}
			}
			if err := f.ext.save(); err != nil {
				return nil, err
			}
		}
	}
	return results, nil
}

func patch(name string, data []byte, c Credential) ([]byte, string, error) {
	if name == "codex" {
		old, err := codexToken(data)
		if err != nil {
			return nil, "", err
		}
		next, err := patchCodex(data, c.URL, c.Token)
		return next, old, err
	}
	return patchJSON(name, data, c)
}

// Clients returns the canonical client names in setup order.
func Clients() []string {
	return []string{"codex", "claude", "agy", "opencode", "pi", "omp"}
}

func selectClients(names []string) ([]target, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil, errors.New("HOME must be an absolute path")
	}
	clients := Clients()
	selected := map[string]bool{}
	all := len(names) == 1 && names[0] == "all"
	if !all {
		for _, name := range names {
			switch name {
			case "claude-code":
				name = "claude"
			case "antigravity":
				name = "agy"
			}
			if !slices.Contains(clients, name) {
				return nil, fmt.Errorf("unknown MCP client %q", name)
			}
			selected[name] = true
		}
	}
	var files []target
	seen := map[string]string{}
	for _, name := range clients {
		if len(names) > 0 && !all && !selected[name] {
			continue
		}
		path := clientPath(home, name)
		if len(names) == 0 {
			_, cliErr := exec.LookPath(name)
			_, cfgErr := os.Lstat(path)
			if cliErr != nil && os.IsNotExist(cfgErr) && !hasDesktopApp(home, name) {
				continue
			}
		}
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("%s config path must be absolute", name)
		}
		if prior := seen[path]; prior != "" {
			return nil, fmt.Errorf("%s and %s share %s. Select a single client or use separate configuration directories", prior, name, path)
		}
		seen[path] = name
		files = append(files, target{Result: Result{Name: name, Path: path}})
	}
	if len(files) == 0 {
		return nil, errors.New("no supported clients detected. Specify client names or run agenta setup all")
	}
	return files, nil
}

func hasDesktopApp(home, name string) bool {
	app := map[string]string{"codex": "Codex.app", "agy": "Antigravity.app"}[name]
	if app == "" {
		return false
	}
	for _, path := range []string{
		filepath.Join(home, "Applications", app),
		filepath.Join(home, "Library", "Application Support", strings.TrimSuffix(app, ".app")),
	} {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

func clientPath(home, name string) string {
	dir := func(key, fallback string) string {
		if value := os.Getenv(key); value != "" {
			return value
		}
		return filepath.Join(home, fallback)
	}
	switch name {
	case "codex":
		return filepath.Join(dir("CODEX_HOME", ".codex"), "config.toml")
	case "claude":
		return filepath.Join(dir("CLAUDE_CONFIG_DIR", ""), ".claude.json")
	case "agy":
		return filepath.Join(home, ".gemini", "config", "mcp_config.json")
	case "pi":
		return filepath.Join(dir("PI_CODING_AGENT_DIR", ".pi/agent"), "mcp.json")
	case "omp":
		base := os.Getenv("PI_CONFIG_DIR")
		if base == "" {
			base = ".omp"
		}
		profile, ok := os.LookupEnv("OMP_PROFILE")
		if !ok {
			profile = os.Getenv("PI_PROFILE")
		}
		if profile != "" && profile != "default" {
			return filepath.Join(home, base, "profiles", profile, "agent", "mcp.json")
		}
		return filepath.Join(dir("PI_CODING_AGENT_DIR", filepath.Join(base, "agent")), "mcp.json")
	default:
		if override := os.Getenv("OPENCODE_CONFIG"); override != "" {
			return override
		}
		base := filepath.Join(dir("XDG_CONFIG_HOME", ".config"), "opencode")
		if override := os.Getenv("OPENCODE_CONFIG_DIR"); override != "" {
			base = override
		}
		jsonc := filepath.Join(base, "opencode.jsonc")
		if _, err := os.Lstat(jsonc); !os.IsNotExist(err) {
			return jsonc
		}
		return filepath.Join(base, "opencode.json")
	}
}

func readConfig(path string) ([]byte, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || int(stat.Uid) != os.Geteuid() || stat.Nlink != 1 {
		return nil, nil, fmt.Errorf("%s must be an individually owned regular file", path)
	}
	data, err := io.ReadAll(f)
	return data, info, err
}

func (f fileEdit) changed() bool {
	return f.info == nil || f.info.Mode().Perm() != 0600 || !bytes.Equal(f.before, f.after)
}

func (f fileEdit) save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".agenta-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(f.after)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	current, info, err := readConfig(path)
	if err != nil {
		return err
	}
	if (info == nil) != (f.info == nil) || info != nil && !os.SameFile(info, f.info) || !bytes.Equal(current, f.before) {
		return fmt.Errorf("%s changed during setup. Retry with the client closed", path)
	}
	return os.Rename(tmp.Name(), path)
}
