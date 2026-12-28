// Package setup installs the Agenta skill and client lifecycle plugins.
package setup

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/tenfyzhong/agenta/internal/paths"
)

//go:embed agenta/SKILL.md
var skill []byte

type Result struct {
	Name          string `json:"agent"`
	Path          string `json:"path"`
	ExtensionPath string `json:"extension_path,omitempty"`
	Changed       bool   `json:"changed"`
}

type fileEdit struct {
	before, after []byte
	info          os.FileInfo
}

func Configure(ctx context.Context, names []string, dryRun bool) ([]Result, error) {
	return configure(ctx, names, dryRun, runPluginCommand)
}

// Preflight every destination before materializing the host packages.
func configure(ctx context.Context, names []string, dryRun bool, run runPlugin) ([]Result, error) {
	clients, err := selectClients(names)
	if err != nil {
		return nil, err
	}
	config, err := paths.ConfigDir()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(config, "plugins")
	files, err := planPlugin(root)
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	var results []Result
	var postInstallHooks fileEdit
	var oldHooksPath string
	oldRoots := make(map[string]fileEdit)
	oldRootPaths := make(map[string]string)
	for _, host := range clients {
		dir := filepath.Join(root, packageDir)
		switch host {
		case "agy":
			dir = filepath.Join(root, agyPackageDir)
			oldHooksPath = filepath.Join(home, ".gemini", "config", "hooks.json")
			postInstallHooks, err = oldAgyHooks(oldHooksPath)
			if err != nil {
				return nil, err
			}
		case "pi", "omp":
			path, edit, err := oldRootEntry(home, host)
			if err != nil {
				return nil, err
			}
			oldRootPaths[host], oldRoots[host] = path, edit
		case "opencode":
			dir = filepath.Join(dir, "opencode")
			base := openCodeDir(home)
			if !filepath.IsAbs(base) {
				return nil, errors.New("OpenCode config directory must be absolute")
			}
			if err := planOpenCode(files, base, dir); err != nil {
				return nil, err
			}
		}
		skillPath := filepath.Join(dir, skillFile)
		if host == "opencode" {
			skillPath = filepath.Join(openCodeDir(home), skillFile)
		}
		results = append(results, Result{Name: host, Path: skillPath, ExtensionPath: dir})
	}
	changed, err := saveFiles(files, dryRun)
	if err != nil {
		return nil, err
	}
	for i := range results {
		result := &results[i]
		result.Changed = changed
		if dryRun {
			continue
		}
		if err := installPlugin(ctx, root, result.Name, run); err != nil {
			return nil, err
		}
		if edit := oldRoots[result.Name]; edit.info != nil {
			if err := removeOldRootEntry(oldRootPaths[result.Name], edit); err != nil {
				return nil, err
			}
			result.Changed = true
		}
		if result.Name == "agy" && !bytes.Equal(postInstallHooks.before, postInstallHooks.after) {
			if err := postInstallHooks.save(oldHooksPath); err != nil {
				return nil, err
			}
			result.Changed = true
		}
	}
	return results, nil
}

func saveFiles(files map[string]fileEdit, dryRun bool) (bool, error) {
	changed := false
	for _, path := range slices.Sorted(maps.Keys(files)) {
		edit := files[path]
		if !edit.changed() {
			continue
		}
		changed = true
		if dryRun {
			continue
		}
		if err := edit.save(path); err != nil {
			return false, err
		}
	}
	return changed, nil
}

// Clients returns the canonical client names in setup order.
func Clients() []string {
	return []string{"codex", "claude", "agy", "opencode", "pi", "omp"}
}

func selectClients(names []string) ([]string, error) {
	clients := Clients()
	if len(names) == 1 && names[0] == "all" {
		return clients, nil
	}
	selected := map[string]bool{}
	for _, name := range names {
		switch name {
		case "claude-code":
			name = "claude"
		case "antigravity":
			name = "agy"
		}
		if !slices.Contains(clients, name) {
			return nil, fmt.Errorf("unknown client %q", name)
		}
		selected[name] = true
	}
	var result []string
	for _, name := range clients {
		if len(names) == 0 {
			if _, err := exec.LookPath(name); err != nil {
				continue
			}
		} else if !selected[name] {
			continue
		}
		result = append(result, name)
	}
	if len(result) == 0 {
		return nil, errors.New("no supported clients detected on PATH. Specify client names or run agenta setup --dry-run all")
	}
	return result, nil
}

func openCodeDir(home string) string {
	if dir := os.Getenv("OPENCODE_CONFIG_DIR"); dir != "" {
		return dir
	}
	if config := os.Getenv("OPENCODE_CONFIG"); config != "" {
		return filepath.Dir(config)
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(base) {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "opencode")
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
