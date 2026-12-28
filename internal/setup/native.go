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
func (r *Result) installPlugin(ctx context.Context, home string, dry bool, run runPlugin) error {
	host := r.Name
	remote := r.Source == GitHubURL
	dir := r.Source
	if remote {
		dir = home
	}
	command := func(args ...string) ([]byte, error) { return run(ctx, dir, host, args...) }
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
			registered, err = marketplaceRegistered(command, host, r.Source)
			if err != nil {
				return err
			}
		}
		if !registered {
			args := []string{"marketplace", "add"}
			if remote {
				switch host {
				case "codex":
					args = append(args, githubRepo, "--ref", "main")
				case "claude":
					args = append(args, githubRepo+"@main")
				case "omp":
					args = append(args, githubRepo)
				}
			} else {
				args = append(args, r.Source)
			}
			if err := plugin(args...); err != nil {
				return err
			}
		} else if remote || host == "omp" {
			action := "update"
			if host == "codex" {
				action = "upgrade"
			}
			if err := plugin("marketplace", action, pluginName); err != nil {
				return err
			}
		}
		switch host {
		case "codex":
			return plugin("add", pluginSelector)
		case "omp":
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
		if remote {
			return plugin("install", GitHubURL+"/tree/main/"+packageDir)
		}
		return plugin("install", r.ExtensionPath)
	case "pi":
		source := r.ExtensionPath
		if remote {
			source = piSource
		}
		if !dry {
			listed, err := command("list")
			if err != nil {
				return err
			}
			if hasPiPackage(listed, source) {
				if remote {
					return apply("update", source)
				}
				return nil
			}
		}
		return apply("install", source)
	case "opencode":
		// OpenCode reads its TUI registration from cli.json.
		return nil
	default:
		return fmt.Errorf("unsupported host %q", host)
	}
}

func marketplaceRegistered(command func(...string) ([]byte, error), host string, sources ...string) (bool, error) {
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
			Name, Source, Repo, URL, Path, InstallLocation string
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			return false, fmt.Errorf("read Claude marketplaces: %w", err)
		}
		for _, entry := range entries {
			if entry.Name == pluginName {
				if entry.Source == "github" {
					location = entry.Repo
				} else if entry.Source == "git" {
					location = entry.URL
				} else {
					location = entry.Path
				}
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
	for _, source := range sources {
		if source == GitHubURL {
			switch location {
			case githubRepo, GitHubURL, GitHubURL + ".git", "git@github.com:" + githubRepo + ".git", "github:" + githubRepo:
				return true, nil
			}
		} else if filepath.IsAbs(location) && sameDirectory(location, source) {
			return true, nil
		}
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
		if location == path || filepath.IsAbs(path) && filepath.IsAbs(location) && sameDirectory(location, path) {
			return true
		}
	}
	return false
}
