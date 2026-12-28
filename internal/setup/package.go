package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/tenfyzhong/agenta/internal/adapter/extensions"
	"github.com/tenfyzhong/agenta/internal/adapter/native"
	"github.com/tenfyzhong/agenta/internal/paths"
)

const pluginName = "agenta"
const pluginSelector = "agenta@agenta"
const skillFile = "skills/agenta/SKILL.md"
const packageDir = paths.PluginPackage
const agyPackageDir = "antigravity/agenta"
const description = "Delegate tasks and collect results with Agenta."

// pluginFiles assembles the local marketplace and host-native packages from
// the same embedded Skill and extensions used by the CLI.
func pluginFiles() (map[string][]byte, error) {
	files := map[string][]byte{
		packageDir + "/" + skillFile:             skill,
		agyPackageDir + "/" + skillFile:          skill,
		packageDir + "/hooks/worker.sh":          []byte(native.WorkerHook),
		packageDir + "/hooks/claude-session.mjs": []byte(claudeSessionHook),
	}
	for _, host := range []string{"pi", "omp", "opencode"} {
		assets, err := extensions.RootFiles(host)
		if err != nil {
			return nil, err
		}
		dir := packageDir + "/extensions/" + host
		if host == "opencode" {
			dir = packageDir + "/opencode"
		}
		for name, body := range assets {
			files[dir+"/"+name] = body
		}
	}
	specs := map[string]any{
		".agents/plugins/marketplace.json": map[string]any{
			"name":      pluginName,
			"interface": map[string]string{"displayName": "Agenta"},
			"plugins": []any{map[string]any{
				"name":     pluginName,
				"source":   map[string]string{"source": "local", "path": "./" + packageDir},
				"policy":   map[string]string{"installation": "AVAILABLE", "authentication": "ON_INSTALL"},
				"category": "Productivity",
			}},
		},
		".claude-plugin/marketplace.json": map[string]any{
			"name": pluginName, "owner": map[string]string{"name": "tenfyzhong"},
			"plugins": []map[string]string{{"name": pluginName, "source": "./" + packageDir, "description": description}},
		},
		packageDir + "/hooks/claude.json": map[string]any{"hooks": map[string]any{
			"SessionStart": []any{map[string]any{"hooks": []any{map[string]any{
				"type": "command", "command": "node \"$CLAUDE_PLUGIN_ROOT/hooks/claude-session.mjs\"", "timeout": 5,
			}}}},
		}},
		agyPackageDir + "/hooks.json": map[string]any{"agenta-worker": map[string]any{
			"PreInvocation": []any{map[string]string{"type": "command", "command": workerCommand}},
			"Stop":          []any{map[string]string{"type": "command", "command": workerCommand}},
		}},
	}
	for path, spec := range specs {
		files[path] = jsonAsset(spec)
	}
	hash := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(hash, "%s\x00", path)
		hash.Write(files[path])
	}
	version := "0.0.0-dev." + hex.EncodeToString(hash.Sum(nil)[:8])
	base := map[string]any{
		"name": pluginName, "version": version, "description": description,
		"repository": "https://github.com/tenfyzhong/agenta", "license": "MIT",
	}
	for _, host := range []string{"codex", "claude"} {
		spec := maps.Clone(base)
		spec["author"] = map[string]string{"name": "tenfyzhong"}
		spec["skills"] = "./skills/"
		switch host {
		case "codex":
			spec["interface"] = map[string]string{"displayName": "Agenta", "shortDescription": description}
		case "claude":
			spec["hooks"] = "./hooks/claude.json"
		}
		files[packageDir+"/."+host+"-plugin/plugin.json"] = jsonAsset(spec)
	}
	manifest := maps.Clone(base)
	manifest["type"] = "module"
	manifest["keywords"] = []string{"pi-package"}
	manifest["pi"] = map[string][]string{"extensions": {"./extensions/pi/index.ts"}, "skills": {"./skills"}}
	manifest["omp"] = map[string][]string{"extensions": {"./extensions/omp/index.ts"}}
	files[packageDir+"/package.json"] = jsonAsset(manifest)
	manifest = maps.Clone(base)
	manifest["$schema"] = "https://antigravity.google/schemas/v1/plugin.json"
	manifest["displayName"] = "Agenta"
	manifest["author"] = map[string]string{"name": "tenfyzhong"}
	files[agyPackageDir+"/plugin.json"] = jsonAsset(manifest)
	return files, nil
}

func jsonAsset(v any) []byte {
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(body, '\n')
}

func planPlugin(root string) (map[string]fileEdit, error) {
	assets, err := pluginFiles()
	if err != nil {
		return nil, err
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

// SessionStart runs only at conversation creation or resume and never handles
// a user's prompt. Read only the native session ID from the hook payload.
const claudeSessionHook = `
import { appendFileSync, readFileSync } from 'node:fs';
if (!process.env.AGENTA_TOKEN && process.env.CLAUDE_ENV_FILE) {
    const { session_id: id } = JSON.parse(readFileSync(0, 'utf8'));
    if (typeof id === 'string' && /^[0-9a-f-]{36}$/i.test(id)) {
        appendFileSync(process.env.CLAUDE_ENV_FILE,
            '\nexport AGENTA_MAIN_AGENT=claude\nexport AGENTA_MAIN_SESSION=' + id + '\n');
    }
}
`
