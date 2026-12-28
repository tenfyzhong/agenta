package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

type runPlugin func(context.Context, string, string, ...string) ([]byte, error)

func runPluginCommand(ctx context.Context, dir, host string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, host, args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return nil, fmt.Errorf("%s %s: %w: %s", host, strings.Join(args, " "), err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("%s %s: %w", host, strings.Join(args, " "), err)
	}
	return output, nil
}

// Preview a fresh install without probing or modifying any host. On real
// installs, report only the actions selected after checking host state.
func (r *Result) installPlugin(ctx context.Context, root string, dry bool, run runPlugin) error {
	host := r.Name
	command := func(args ...string) ([]byte, error) { return run(ctx, root, host, args...) }
	apply := func(args ...string) error {
		if !dry {
			if _, err := command(args...); err != nil {
				return err
			}
		}
		r.Commands = append(r.Commands, append([]string{host}, args...))
		return nil
	}
	plugin := func(args ...string) error {
		return apply(append([]string{"plugin"}, args...)...)
	}
	switch host {
	case "codex", "claude", "omp":
		var registered bool
		if !dry {
			var err error
			registered, err = marketplaceRegistered(command, host, root)
			if err != nil {
				return err
			}
		}
		if !registered {
			if err := plugin("marketplace", "add", root); err != nil {
				return err
			}
		}
		switch host {
		case "codex":
			return plugin("add", pluginSelector)
		case "omp":
			if registered {
				if err := plugin("marketplace", "update", pluginName); err != nil {
					return err
				}
			}
			return plugin("install", pluginSelector, "--force")
		case "claude":
			if !dry {
				raw, err := command("plugin", "list", "--json")
				if err != nil {
					return err
				}
				installed, err := userPluginInstalled(raw, host)
				if err != nil {
					return err
				}
				if installed {
					return plugin("update", pluginSelector, "--scope", "user")
				}
			}
		}
		return plugin("install", pluginSelector)
	case "agy":
		return plugin("install", r.ExtensionPath)
	case "pi":
		if !dry {
			listed, err := command("list")
			if err != nil || hasPiPackage(listed, r.ExtensionPath) {
				return err
			}
		}
		return apply("install", r.ExtensionPath)
	case "opencode":
		// OpenCode's config loads the package's TUI export from a local path.
		return nil
	default:
		return fmt.Errorf("unsupported host %q", host)
	}
}

func marketplaceRegistered(command func(...string) ([]byte, error), host, root string) (bool, error) {
	args := []string{"plugin", "marketplace", "list"}
	if host != "omp" {
		args = append(args, "--json")
	}
	raw, err := command(args...)
	if err != nil {
		return false, err
	}
	var location string
	switch host {
	case "codex":
		var doc struct {
			Marketplaces []struct {
				Name              string
				MarketplaceSource struct{ SourceType, Source string }
			}
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return false, fmt.Errorf("read Codex marketplaces: %w", err)
		}
		for _, entry := range doc.Marketplaces {
			if entry.Name == pluginName {
				location = entry.MarketplaceSource.Source
				break
			}
		}
	case "claude":
		var entries []struct {
			Name, Source, Path, InstallLocation string
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			return false, fmt.Errorf("read Claude marketplaces: %w", err)
		}
		for _, entry := range entries {
			if entry.Name == pluginName {
				location = entry.Path
				if location == "" {
					location = entry.InstallLocation
				}
				break
			}
		}
	case "omp":
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 1 && fields[0] == pluginName {
				location = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), pluginName))
				break
			}
		}
	}
	if location == "" {
		return false, nil
	}
	if sameDirectory(location, root) {
		return true, nil
	}
	return false, fmt.Errorf("%s already has an %s marketplace from %q. Remove that marketplace or use its existing plugin manager", host, pluginName, location)
}

func sameDirectory(first, second string) bool {
	if filepath.Clean(first) == filepath.Clean(second) {
		return true
	}
	a, err := os.Stat(first)
	if err != nil {
		return false
	}
	b, err := os.Stat(second)
	return err == nil && os.SameFile(a, b)
}

type installedPlugin struct{ ID, Scope string }

func userPluginInstalled(raw []byte, host string) (bool, error) {
	var installed []installedPlugin
	if host == "omp" {
		var report struct{ Marketplace []installedPlugin }
		if err := json.Unmarshal(raw, &report); err != nil {
			return false, fmt.Errorf("read OMP plugins: %w", err)
		}
		installed = report.Marketplace
	} else if err := json.Unmarshal(raw, &installed); err != nil {
		return false, fmt.Errorf("read Claude plugins: %w", err)
	}
	return slices.ContainsFunc(installed, func(p installedPlugin) bool { return p.ID == pluginSelector && p.Scope == "user" }), nil
}

func hasPiPackage(raw []byte, path string) bool {
	for _, line := range strings.Split(string(raw), "\n") {
		location := strings.TrimSpace(line)
		if filepath.IsAbs(location) && sameDirectory(location, path) {
			return true
		}
	}
	return false
}
