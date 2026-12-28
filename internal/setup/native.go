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

func installPlugin(ctx context.Context, root, host string, run runPlugin) error {
	command := func(args ...string) ([]byte, error) { return run(ctx, root, host, args...) }
	plugin := func(args ...string) error {
		_, err := command(append([]string{"plugin"}, args...)...)
		return err
	}
	switch host {
	case "codex", "claude", "omp":
		registered, err := marketplaceRegistered(command, host, root)
		if err != nil {
			return err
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
			return plugin("install", pluginSelector, "--force")
		default:
			raw, err := command("plugin", "list", "--json")
			if err != nil {
				return err
			}
			var installed []struct{ ID, Scope string }
			if err = json.Unmarshal(raw, &installed); err != nil {
				return fmt.Errorf("read Claude plugins: %w", err)
			}
			if slices.ContainsFunc(installed, func(p struct{ ID, Scope string }) bool { return p.ID == pluginSelector && p.Scope == "user" }) {
				return plugin("update", pluginSelector, "--scope", "user")
			}
			return plugin("install", pluginSelector)
		}
	case "agy":
		return plugin("install", filepath.Join(root, agyPackageDir))
	case "pi":
		path := filepath.Join(root, packageDir)
		_, err := command("install", path)
		return err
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
