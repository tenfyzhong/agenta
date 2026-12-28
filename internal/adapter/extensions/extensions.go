// Package extensions prepares native agent commands and their bundled extensions.
package extensions

import (
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/tenfyzhong/agenta/internal/delivery"
	"github.com/tenfyzhong/agenta/internal/paths"
)

//go:embed files
var assets embed.FS

// Command returns the executable and arguments for a worker. The bootstrap must
// contain the delivery ID and may include fixed instructions.
func Command(provider, binary, prompt, mode string) ([]string, error) {
	switch provider {
	case "pi", "omp", "opencode":
	default:
		return nil, fmt.Errorf("unsupported agent extension %q", provider)
	}
	id, _ := delivery.Parse(prompt)
	if strings.TrimSpace(binary) == "" || id == "" {
		return nil, errors.New("agent executable and a valid Agenta bootstrap prompt are required")
	}
	if mode == "" {
		mode = "read"
	}
	if mode != "read" && mode != "write" {
		return nil, fmt.Errorf("unsupported agent access mode %q", mode)
	}
	if provider == "opencode" {
		return []string{binary, "--standalone", "--prompt", prompt}, nil
	}
	dir, err := installAssets()
	if err != nil {
		return nil, err
	}
	if provider == "pi" {
		argv := []string{binary, "-e", filepath.Join(dir, "pi.ts")}
		if mode == "read" {
			argv = append(argv, "--no-mcp", "--tools", "read,grep,find,ls,agenta")
		} else {
			// This extension owns the worker's bus identity. Keep the desktop
			// Agenta server out of Pi's tool list without removing other servers.
			argv = append(argv, "--exclude-tools", "mcp__agenta__*")
		}
		return append(argv, prompt), nil
	}
	argv := []string{binary, "--trusted-extension", filepath.Join(dir, "omp.ts")}
	if mode == "read" {
		argv = append(argv, "--tools", "read,grep,glob,agenta")
	}
	return append(argv, prompt), nil
}

// OpenCodeConfig merges the user's exported settings after login. Return
// compact JSON values so the shell can read them without evaluating code.
func OpenCodeConfig(mode string) (string, string, error) {
	if mode != "read" && mode != "write" {
		return "", "", errors.New("invalid OpenCode mode")
	}
	dir, err := installAssets()
	if err != nil {
		return "", "", err
	}
	plugin := filepath.Join(dir, "opencode")
	mcpURL := os.Getenv("AGENTA_MCP_URL")
	if mcpURL == "" {
		return "", "", errors.New("missing Agenta MCP endpoint")
	}
	cli, err := mergeConfig("OPENCODE_CLI_CONFIG_CONTENT", "plugins", func(config map[string]any) error {
		plugins, ok := config["plugins"].([]any)
		if !ok && config["plugins"] != nil {
			return errors.New("plugins must be an array")
		}
		config["plugins"] = append(plugins, map[string]any{"package": plugin})
		return nil
	})
	if err != nil {
		return "", "", err
	}
	server, err := mergeConfig("OPENCODE_CONFIG_CONTENT", "mcp", func(config map[string]any) error {
		mcp, ok := config["mcp"].(map[string]any)
		if !ok {
			if config["mcp"] != nil {
				return errors.New("mcp must be an object")
			}
			mcp = make(map[string]any)
			config["mcp"] = mcp
		}
		servers, ok := mcp["servers"].(map[string]any)
		if !ok {
			if mcp["servers"] != nil {
				return errors.New("mcp.servers must be an object")
			}
			servers = make(map[string]any)
			mcp["servers"] = servers
		}
		servers["agenta"] = map[string]any{
			"type": "remote", "url": mcpURL, "oauth": false, "codemode": false,
			"headers": map[string]string{"Authorization": "Bearer {env:AGENTA_TOKEN}"},
		}
		if mode != "read" {
			return nil
		}
		rules, ok := config["permissions"].([]any)
		if !ok && config["permissions"] != nil {
			return errors.New("permissions must be an array")
		}
		for _, action := range []string{"edit", "shell", "subagent", "execute"} {
			rules = append(rules, map[string]any{"action": action, "resource": "*", "effect": "deny"})
		}
		config["permissions"] = rules
		return nil
	})
	if err != nil {
		return "", "", err
	}
	return cli, server, nil
}

func mergeConfig(name, field string, update func(map[string]any) error) (string, error) {
	config := make(map[string]any)
	if content := os.Getenv(name); content != "" {
		if err := json.Unmarshal([]byte(content), &config); err != nil || config == nil {
			return "", fmt.Errorf("%s must contain a JSON object to add %s", name, field)
		}
	}
	if err := update(config); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	body, err := json.Marshal(config)
	return string(body), err
}

// RootFiles returns the bundled root-session wake extension files for client,
// or nil when the client does not use an installed extension.
func RootFiles(client string) (map[string][]byte, error) {
	switch client {
	case "pi", "omp":
		entry, err := assets.ReadFile("files/root-" + client + ".ts")
		if err != nil {
			return nil, err
		}
		native, err := assets.ReadFile("files/native.mjs")
		if err != nil {
			return nil, err
		}
		proc, err := assets.ReadFile("files/process.mjs")
		if err != nil {
			return nil, err
		}
		return map[string][]byte{
			"index.ts":    entry,
			"native.mjs":  native,
			"process.mjs": proc,
		}, nil
	case "opencode":
		index, err := assets.ReadFile("files/opencode/root.mjs")
		if err != nil {
			return nil, err
		}
		pkg, err := assets.ReadFile("files/opencode/package.json")
		if err != nil {
			return nil, err
		}
		proc, err := assets.ReadFile("files/process.mjs")
		if err != nil {
			return nil, err
		}
		rewritten := strings.ReplaceAll(string(index), "'../process.mjs'", "'./process.mjs'")
		rewrittenPkg := strings.ReplaceAll(string(pkg), `"agenta-opencode"`, `"agenta-opencode-root"`)
		return map[string][]byte{
			"index.mjs":    []byte(rewritten),
			"package.json": []byte(rewrittenPkg),
			"process.mjs":  proc,
		}, nil
	default:
		return nil, nil
	}
}

func installAssets() (string, error) {
	dataDir, err := paths.DataDir()
	if err != nil {
		return "", err
	}
	var files []string
	digest := sha256.New()
	err = fs.WalkDir(assets, "files", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := assets.ReadFile(name)
		if err != nil {
			return err
		}
		digest.Write([]byte(name + "\x00"))
		digest.Write(body)
		files = append(files, name)
		return nil
	})
	if err != nil {
		return "", err
	}
	dir := filepath.Join(dataDir, "extensions", fmt.Sprintf("%x", digest.Sum(nil)[:12]))
	for _, name := range files {
		body, err := assets.ReadFile(name)
		if err != nil {
			return "", err
		}
		path := filepath.Join(dir, strings.TrimPrefix(name, "files/"))
		if err := writeAsset(path, body); err != nil {
			return "", fmt.Errorf("install Agenta extension: %w", err)
		}
	}
	return dir, nil
}

func writeAsset(path string, body []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".asset-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.Write(body)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
