package setup

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tenfyzhong/agenta"
	"github.com/tenfyzhong/agenta/internal/paths"
)

const (
	pluginName     = "agenta"
	githubRepo     = "tenfyzhong/agenta"
	GitHubURL      = "https://github.com/" + githubRepo
	piSource       = "git:github.com/" + githubRepo + "@main"
	openCodeSource = "github:" + githubRepo + "#main::path:" + packageDir
)
const pluginSelector = "agenta@agenta"
const skillFile = "skills/agenta/SKILL.md"
const packageDir = paths.PluginPackage

// Stamp the embedded checkout with a content version so native clients
// invalidate their caches after a local build, even on the same branch.
func pluginFiles() (map[string][]byte, error) {
	files := make(map[string][]byte)
	hash := sha256.New()
	err := fs.WalkDir(agenta.PluginFiles, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := agenta.PluginFiles.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = data
		fmt.Fprintf(hash, "%s\x00", path)
		hash.Write(data)
		return nil
	})
	if err != nil {
		return nil, err
	}
	version := fmt.Sprintf("0.0.0-dev.%x", hash.Sum(nil)[:8])
	for path, body := range files {
		if strings.HasSuffix(path, "/plugin.json") || filepath.Base(path) == "package.json" {
			files[path] = bytes.Replace(body, []byte(`"0.0.0-dev"`), []byte(strconv.Quote(version)), 1)
		}
	}
	return files, nil
}

func jsonAsset(v any) []byte {
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(body, '\n')
}

func planPlugin(root string, checkout, worker bool) (map[string]fileEdit, error) {
	assets := make(map[string][]byte)
	if checkout {
		var err error
		assets, err = pluginFiles()
		if err != nil {
			return nil, err
		}
	} else if worker {
		// Managed workers invoke the wrapper from the matching CLI build.
		assets[packageDir+"/hooks/worker.sh"] = []byte(agenta.WorkerHook)
	}
	files := make(map[string]fileEdit, len(assets))
	for rel, body := range assets {
		path := filepath.Join(root, filepath.FromSlash(rel))
		before, info, err := readConfig(path)
		if err != nil {
			return nil, fmt.Errorf("read plugin asset %s: %w", path, err)
		}
		files[path] = fileEdit{before: before, info: info, after: body}
	}
	return files, nil
}
