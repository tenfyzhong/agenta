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

	"github.com/pelletier/go-toml/v2"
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
func (r *Result) installPlugin(ctx context.Context, home, root string, dry bool, run runPlugin) error {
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
		target := r.marketplace(root)
		var current marketplace
		if !dry {
			var err error
			current, err = registeredMarketplace(command, host, root)
			if err != nil {
				return err
			}
		}
		if current != target {
			if err := target.replace(host, current, command, apply); err != nil {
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
			if current == target {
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
			return plugin("install", GitHubURL+"/tree/"+r.Branch+"/"+packageDir)
		}
		return plugin("install", r.ExtensionPath)
	case "pi":
		source := r.ExtensionPath
		if remote {
			source = piPrefix + r.Branch
		}
		if dry {
			return apply("install", source)
		}
		listed, err := command("list")
		if err != nil {
			return err
		}
		if !hasPiPackage(listed, source) {
			// Pi replaces a Git package's previous ref on install.
			err = apply("install", source)
		} else if remote {
			err = apply("update", source)
		}
		if err != nil {
			return err
		}
		if local := filepath.Join(root, packageDir); remote && hasPiPackage(listed, local) {
			return apply("remove", local)
		}
		return nil
	case "opencode":
		// OpenCode reads its TUI registration from cli.json.
		return nil
	default:
		return fmt.Errorf("unsupported host %q", host)
	}
}

type marketplace struct {
	source, ref string
}

func (r Result) marketplace(root string) marketplace {
	if r.Name == "omp" && r.Source == GitHubURL && r.Branch != "main" {
		return marketplace{source: ompMarketplace(root)}
	}
	return marketplace{source: r.Source, ref: r.Branch}
}

func (m marketplace) add(host string) []string {
	args := []string{"plugin", "marketplace", "add"}
	if m.source != GitHubURL {
		return append(args, m.source)
	}
	switch host {
	case "codex":
		return append(args, githubRepo, "--ref", m.ref)
	case "claude":
		return append(args, githubRepo+"@"+m.ref)
	default:
		return append(args, githubRepo)
	}
}

func (m marketplace) replace(host string, old marketplace, list func(...string) ([]byte, error), apply func(...string) error) error {
	if old.source == "" {
		return apply(m.add(host)...)
	}
	plan, err := planMarketplaceRemoval(host, list, false)
	if err != nil {
		return err
	}
	if plan.uninstall != nil {
		if err := apply(plan.uninstall...); err != nil {
			return err
		}
	}
	err = apply(plan.remove...)
	if err == nil {
		err = apply(m.add(host)...)
		if err == nil {
			return nil
		}
		if restore := apply(old.add(host)...); restore != nil {
			return errors.Join(err, fmt.Errorf("restore marketplace: %w", restore))
		}
	}
	if plan.uninstall != nil {
		if restore := apply("plugin", "install", pluginSelector); restore != nil {
			return errors.Join(err, fmt.Errorf("restore plugin: %w", restore))
		}
	}
	return err
}

// Codex marketplace list omits the configured Git ref.
func codexRef() (string, error) {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".codex")
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var config struct {
		Marketplaces map[string]struct{ Ref string }
	}
	if err := toml.Unmarshal(data, &config); err != nil {
		return "", fmt.Errorf("read Codex marketplace ref: %w", err)
	}
	return config.Marketplaces[pluginName].Ref, nil
}

func registeredMarketplace(command func(...string) ([]byte, error), host, root string) (marketplace, error) {
	args := []string{"plugin", "marketplace", "list"}
	if host != "omp" {
		args = append(args, "--json")
	}
	raw, err := command(args...)
	if err != nil {
		return marketplace{}, err
	}
	var location, ref string
	switch host {
	case "codex":
		var doc struct {
			Marketplaces []struct {
				Name              string
				MarketplaceSource struct{ SourceType, Source string }
			}
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return marketplace{}, fmt.Errorf("read Codex marketplaces: %w", err)
		}
		for _, entry := range doc.Marketplaces {
			if entry.Name == pluginName {
				location = entry.MarketplaceSource.Source
				break
			}
		}
	case "claude":
		var entries []struct {
			Name, Source, Repo, URL, Path, InstallLocation, Ref string
		}
		if err := json.Unmarshal(raw, &entries); err != nil {
			return marketplace{}, fmt.Errorf("read Claude marketplaces: %w", err)
		}
		for _, entry := range entries {
			if entry.Name == pluginName {
				ref = entry.Ref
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
	switch location {
	case "":
		return marketplace{}, nil
	case githubRepo, GitHubURL, GitHubURL + ".git", "git@github.com:" + githubRepo + ".git", "github:" + githubRepo:
		if host == "codex" {
			ref, err = codexRef()
			if err != nil {
				return marketplace{}, err
			}
		}
		if ref == "" {
			ref = "main"
		}
		return marketplace{GitHubURL, ref}, nil
	}
	if filepath.IsAbs(location) {
		if sameDirectory(location, root) {
			return marketplace{source: root}, nil
		}
		if host == "omp" && sameDirectory(location, ompMarketplace(root)) {
			return marketplace{source: ompMarketplace(root)}, nil
		}
	}
	return marketplace{}, fmt.Errorf("%s already has an %s marketplace from %q. Remove that marketplace or use its existing plugin manager", host, pluginName, location)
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
