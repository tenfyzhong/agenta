package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Resolve the published branch before writing any host files. A local commit,
// dirty checkout or differently named upstream must never select the plugin.
func publishedBranch(ctx context.Context, clients []string, run runPlugin) (string, []byte, error) {
	git := func(args ...string) ([]byte, error) {
		return run(ctx, "", "git", args...)
	}
	out, err := git("branch", "--show-current")
	if err != nil {
		return "", nil, err
	}
	branch := strings.TrimSpace(string(out))
	if branch == "" {
		return "", nil, fmt.Errorf("make plugin requires a branch (detached HEAD)")
	}
	if strings.ContainsAny(branch, "@#?%") {
		return "", nil, fmt.Errorf("branch %q contains a reserved plugin source delimiter", branch)
	}
	ref := "refs/heads/" + branch
	out, err = git("ls-remote", "--exit-code", "--heads", GitHubURL+".git", ref)
	if err != nil {
		return "", nil, fmt.Errorf("cannot resolve branch %q on %s. Check access and push the branch first: %w", branch, GitHubURL, err)
	}
	sha, name, ok := strings.Cut(strings.TrimSpace(string(out)), "\t")
	if !ok || name != ref || len(sha) != 40 && len(sha) != 64 {
		return "", nil, fmt.Errorf("expected a single remote branch %q", branch)
	}
	if !slices.Contains(clients, "opencode") {
		return branch, nil, nil
	}
	// OpenCode registers the remote TUI but reads the skill from a file.
	path := sha + ":" + packageDir + "/" + skillFile
	skill, err := git("show", path)
	if err != nil {
		if _, err := git("fetch", "--no-write-fetch-head", "--no-tags", GitHubURL+".git", sha); err != nil {
			return "", nil, err
		}
		skill, err = git("show", path)
	}
	return branch, skill, err
}

func ompMarketplace(root string) string {
	return filepath.Join(filepath.Dir(root), "omp-marketplace")
}

// OMP marketplace add only clones the default branch. Its git-subdir
// source supports a ref and fetches the plugin directly from GitHub.
func ompCatalog(branch string) []byte {
	return jsonAsset(map[string]any{
		"name":  pluginName,
		"owner": map[string]string{"name": "tenfyzhong"},
		"plugins": []any{map[string]any{
			"name":   pluginName,
			"source": map[string]string{"source": "git-subdir", "url": GitHubURL + ".git", "ref": branch, "path": packageDir},
		}},
	})
}

func planOMPCatalog(files map[string]fileEdit, root, branch string) error {
	path := filepath.Join(ompMarketplace(root), ".omp-plugin", "marketplace.json")
	before, info, err := readConfig(path)
	if err != nil {
		return err
	}
	if info != nil {
		var doc struct {
			Plugins []struct{ Source struct{ Ref string } }
		}
		if json.Unmarshal(before, &doc) != nil || len(doc.Plugins) != 1 || !bytes.Equal(before, ompCatalog(doc.Plugins[0].Source.Ref)) {
			return fmt.Errorf("refusing to replace customized OMP marketplace %s", path)
		}
	} else if branch == "" {
		return nil
	}
	edit := fileEdit{before: before, info: info}
	if branch != "" {
		edit.after = ompCatalog(branch)
	}
	files[path] = edit
	return nil
}
