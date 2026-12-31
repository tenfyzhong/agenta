package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/tenfyzhong/agenta/internal/paths"
)

type Removal struct {
	Clients     []Result
	SharedFiles int
}

type removalPlan struct {
	host     string
	commands [][]string
	files    map[string]fileEdit
}

// Uninstall removes only user-scope registrations owned by this marketplace.
// A targeted removal leaves the shared package for the other clients.
func Uninstall(ctx context.Context, names []string, dry bool) (Removal, error) {
	return uninstall(ctx, names, dry, runPluginCommand)
}

func uninstall(ctx context.Context, names []string, dry bool, run runPlugin) (Removal, error) {
	var result Removal
	config, err := paths.ConfigDir()
	if err != nil {
		return result, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return result, err
	}
	root := filepath.Join(config, "plugins")
	pkg := filepath.Join(root, packageDir)
	full := len(names) == 0 || slices.Equal(names, []string{"all"})
	hosts := Clients()
	if !full {
		hosts, err = selectClients(names)
		if err != nil {
			return result, err
		}
	}
	dir := home
	if info, err := os.Stat(root); err == nil && info.IsDir() {
		dir = root
	}
	var plans []removalPlan
	for _, host := range hosts {
		plan := removalPlan{host: host, files: make(map[string]fileEdit)}
		if host == "opencode" {
			if err := plan.openCode(openCodeDir(home), pkg); err != nil {
				return result, err
			}
		} else {
			if _, err := exec.LookPath(host); err != nil && len(names) == 0 {
				continue
			}
			list := func(args ...string) ([]byte, error) { return run(ctx, dir, host, args...) }
			if err := plan.native(list, root); err != nil {
				return result, fmt.Errorf("%s: %w", host, err)
			}
		}
		plans = append(plans, plan)
	}
	var shared map[string]fileEdit
	if full {
		shared, err = ownedAssets(root)
		if err != nil {
			return result, err
		}
	}
	for _, plan := range plans {
		if !dry {
			for _, args := range plan.commands {
				if _, err := run(ctx, dir, plan.host, args...); err != nil {
					return result, err
				}
			}
			for path, edit := range plan.files {
				if edit.after != nil {
					err = edit.save(path)
				} else {
					err = removeOwnedFile(path, edit)
				}
				if err != nil {
					return result, err
				}
			}
		}
		result.Clients = append(result.Clients, Result{Name: plan.host, Changed: len(plan.commands)+len(plan.files) > 0})
	}
	for path, edit := range shared {
		if !dry {
			if err := removeOwnedFile(path, edit); err != nil {
				return result, err
			}
			// Only empty directories inside the managed distribution may go.
			for dir := filepath.Dir(path); dir != config; dir = filepath.Dir(dir) {
				if err := os.Remove(dir); err != nil {
					if errors.Is(err, syscall.ENOTEMPTY) || os.IsNotExist(err) {
						break
					}
					return result, err
				}
			}
		}
		result.SharedFiles++
	}
	return result, nil
}

func ownedAssets(root string) (map[string]fileEdit, error) {
	expected, err := pluginFiles()
	if err != nil {
		return nil, err
	}
	owned := make(map[string]fileEdit)
	for rel, want := range expected {
		path := filepath.Join(root, rel)
		data, info, err := readConfig(path)
		if err != nil {
			return nil, err
		}
		if info != nil && bytes.Equal(data, want) {
			real, err := filepath.EvalSymlinks(path)
			if err != nil {
				return nil, err
			}
			base, err := filepath.EvalSymlinks(filepath.Dir(root))
			if err != nil {
				return nil, err
			}
			if real != filepath.Join(base, filepath.Base(root), rel) {
				return nil, fmt.Errorf("refusing to remove redirected plugin file %s", path)
			}
			owned[path] = fileEdit{before: data, info: info}
		}
	}
	return owned, nil
}

func (p *removalPlan) openCode(base, pkg string) error {
	if !filepath.IsAbs(base) {
		return errors.New("OpenCode config directory must be absolute")
	}
	path := filepath.Join(base, skillFile)
	data, info, err := readConfig(path)
	if err != nil {
		return err
	}
	if info != nil && ownedSkill(data) {
		p.files[path] = fileEdit{before: data, info: info}
	}
	path = filepath.Join(base, "cli.json")
	data, info, err = readConfig(path)
	if err != nil || info == nil {
		return err
	}
	after, err := patchOpenCodeCLI(data, "", pkg, "")
	if err != nil {
		return err
	}
	if !bytes.Equal(data, after) {
		p.files[path] = fileEdit{before: data, after: after, info: info}
	}
	return nil
}

func (p *removalPlan) native(list func(...string) ([]byte, error), root string) error {
	switch p.host {
	case "pi":
		path := filepath.Join(root, packageDir)
		data, err := list("list")
		if err != nil {
			return err
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			source := string(bytes.TrimSpace(line))
			if ref, ok := strings.CutPrefix(source, piPrefix); ok && ref != "" && !strings.ContainsAny(ref, " \t") {
				p.commands = append(p.commands, []string{"remove", source})
			}
		}
		if hasPiPackage(data, path) {
			p.commands = append(p.commands, []string{"remove", path})
		}
	case "agy":
		raw, err := list("plugin", "list", "--json")
		if err != nil {
			return err
		}
		var plugins []struct{ Name, Path string }
		if err := json.Unmarshal(raw, &plugins); err != nil {
			return err
		}
		for _, plugin := range plugins {
			if plugin.Name != pluginName {
				continue
			}
			if !filepath.IsAbs(plugin.Path) {
				return errors.New("unknown Antigravity plugin source")
			}
			for _, file := range []string{".antigravity-plugin/plugin.json", "plugin.json"} {
				data, info, err := readConfig(filepath.Join(plugin.Path, file))
				if err != nil {
					return err
				}
				if info == nil {
					continue
				}
				var manifest struct{ Name, Repository string }
				if json.Unmarshal(data, &manifest) == nil && manifest.Name == pluginName && manifest.Repository == GitHubURL {
					p.commands = append(p.commands, []string{"plugin", "uninstall", pluginName})
					return nil
				}
			}
			return errors.New("refusing to uninstall an unrelated Antigravity plugin")
		}
	case "codex", "claude", "omp":
		current, err := registeredMarketplace(list, p.host, root)
		if err != nil {
			return err
		}
		if p.host == "omp" {
			if err := planOMPCatalog(p.files, root, ""); err != nil {
				return err
			}
		}
		if current.source == "" {
			return nil
		}
		removal, err := planMarketplaceRemoval(p.host, list, true)
		if err != nil {
			return err
		}
		if removal.uninstall != nil {
			p.commands = append(p.commands, removal.uninstall)
		}
		p.commands = append(p.commands, removal.remove)
	}
	return nil
}

// Claude removes plugin data when dropping a marketplace with installed
// plugins. Uninstall with --keep-data first, even during a source change.
type marketplaceRemoval struct {
	uninstall, remove []string
}

func planMarketplaceRemoval(host string, list func(...string) ([]byte, error), uninstall bool) (marketplaceRemoval, error) {
	var plan marketplaceRemoval
	remove := []string{"plugin", "marketplace", "remove", pluginName}
	if host == "codex" && uninstall {
		raw, err := list("plugin", "list", "--marketplace", pluginName, "--json")
		if err != nil {
			return marketplaceRemoval{}, err
		}
		var doc struct{ Installed []struct{ PluginID string } }
		if err := json.Unmarshal(raw, &doc); err != nil {
			return marketplaceRemoval{}, err
		}
		for _, item := range doc.Installed {
			if item.PluginID == pluginSelector {
				plan.uninstall = []string{"plugin", "remove", pluginSelector}
				break
			}
		}
	} else if host == "claude" || uninstall {
		data, err := list("plugin", "list", "--json")
		if err != nil {
			return marketplaceRemoval{}, err
		}
		installed, err := userPluginInstalled(data, host)
		if err != nil {
			return marketplaceRemoval{}, err
		}
		args := []string{"plugin", "uninstall", pluginSelector, "--scope", "user"}
		if host == "claude" {
			args = append(args, "--keep-data")
			remove = append(remove, "--scope", "user")
		}
		if installed {
			plan.uninstall = args
		}
	}
	plan.remove = remove
	return plan, nil
}
