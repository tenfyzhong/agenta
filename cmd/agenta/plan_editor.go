package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	planReadMaxBytes   = 65536
	editorProbeMarker  = "__AGENTA_EDITOR_ENV__"
	editorProbeTimeout = 2 * time.Second
)

// prepareReadOnlyPlanCommand copies a saved plan inside home/plans into a
// 0400 temporary file and returns a command that opens it read-only in the
// user's default editor. Operating on a read-only copy prevents any editor
// from altering Agenta's canonical plan snapshot and breaking its digest check.
func prepareReadOnlyPlanCommand(home, planPath string) (*exec.Cmd, func(), error) {
	if home == "" || !filepath.IsAbs(home) || planPath == "" || !filepath.IsAbs(planPath) {
		return nil, nil, errors.New("plan path must be an absolute path inside the Agenta plans directory")
	}
	plansDir := filepath.Join(home, "plans")
	rel, err := filepath.Rel(plansDir, planPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return nil, nil, errors.New("plan path must stay inside the Agenta plans directory")
	}
	root, err := os.OpenRoot(plansDir)
	if err != nil {
		return nil, nil, fmt.Errorf("open plans directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Size() > planReadMaxBytes {
		return nil, nil, errors.New("plan file is unavailable or invalid")
	}
	data, err := root.ReadFile(rel)
	if err != nil {
		return nil, nil, fmt.Errorf("read plan file: %w", err)
	}

	argv, env, err := resolveDefaultEditor()
	if err != nil {
		return nil, nil, err
	}

	tmpDir, err := os.MkdirTemp("", "agenta-plan-*")
	if err != nil {
		return nil, nil, fmt.Errorf("create temporary plan directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }

	name := readonlyPlanFilename(rel)
	copyPath := filepath.Join(tmpDir, name)
	if err := os.WriteFile(copyPath, data, 0o400); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("write read-only plan copy: %w", err)
	}
	// Ensure exact 0400 regardless of umask.
	if err := os.Chmod(copyPath, 0o400); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("protect read-only plan copy: %w", err)
	}

	args := appendReadOnlyEditorArgs(argv[0], argv[1:], copyPath)
	cmd := exec.Command(argv[0], args...)
	cmd.Env = env
	return cmd, cleanup, nil
}

func readonlyPlanFilename(rel string) string {
	base := filepath.Base(rel)
	parent := filepath.Base(filepath.Dir(rel))
	if parent != "" && parent != "." && parent != string(filepath.Separator) && !strings.ContainsAny(parent, "/\\") {
		return parent + "-" + base
	}
	return base
}

func resolveDefaultEditor() ([]string, []string, error) {
	env := os.Environ()
	pathEnv := os.Getenv("PATH")
	spec := strings.TrimSpace(os.Getenv("VISUAL"))
	if spec == "" {
		spec = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if spec == "" {
		if probedVisual, probedEditor, probedPath, ok := probeLoginShellEditor(); ok {
			if probedPath != "" {
				pathEnv = probedPath
				env = setEnvValue(env, "PATH", probedPath)
			}
			spec = strings.TrimSpace(probedVisual)
			if spec == "" {
				spec = strings.TrimSpace(probedEditor)
			}
		}
	}
	if spec != "" {
		argv, err := splitEditorCommand(spec)
		if err != nil {
			return nil, nil, err
		}
		bin, err := resolveExecutableInPath(argv[0], pathEnv)
		if err != nil {
			return nil, nil, fmt.Errorf("default editor %q not found: %w", argv[0], err)
		}
		argv[0] = bin
		return argv, env, nil
	}
	for _, candidate := range []string{"nvim", "vim", "vi", "nano", "less"} {
		if bin, err := resolveExecutableInPath(candidate, pathEnv); err == nil {
			return []string{bin}, env, nil
		}
	}
	return nil, nil, errors.New("no default editor found; set VISUAL or EDITOR")
}

func probeLoginShellEditor() (visual, editor, pathEnv string, ok bool) {
	shell, err := loginShell()
	if err != nil {
		return "", "", "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), editorProbeTimeout)
	defer cancel()

	var cmd *exec.Cmd
	switch filepath.Base(shell) {
	case "fish":
		script := fmt.Sprintf(`printf '%s\0%%s\0%%s\0%%s\0%s' "$VISUAL" "$EDITOR" (string join : -- $PATH)`, editorProbeMarker, editorProbeMarker)
		cmd = exec.CommandContext(ctx, shell, "-ilc", script)
	case "bash", "zsh":
		script := fmt.Sprintf(`printf '%s\0%%s\0%%s\0%%s\0%s' "${VISUAL-}" "${EDITOR-}" "${PATH-}"`, editorProbeMarker, editorProbeMarker)
		cmd = exec.CommandContext(ctx, shell, "-ilc", script)
	case "sh", "dash", "ksh":
		script := fmt.Sprintf(`printf '%s\0%%s\0%%s\0%%s\0%s' "${VISUAL-}" "${EDITOR-}" "${PATH-}"`, editorProbeMarker, editorProbeMarker)
		cmd = exec.CommandContext(ctx, shell, "-lc", script)
	default:
		return "", "", "", false
	}
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		return "", "", "", false
	}
	marker := []byte(editorProbeMarker)
	start := bytes.Index(out, marker)
	if start < 0 {
		return "", "", "", false
	}
	rest := out[start+len(marker):]
	end := bytes.Index(rest, marker)
	if end < 0 {
		return "", "", "", false
	}
	payload := rest[:end]
	payload = bytes.TrimPrefix(payload, []byte{0})
	payload = bytes.TrimSuffix(payload, []byte{0})
	parts := bytes.Split(payload, []byte{0})
	if len(parts) != 3 {
		return "", "", "", false
	}
	return string(parts[0]), string(parts[1]), string(parts[2]), true
}

func appendReadOnlyEditorArgs(bin string, existing []string, file string) []string {
	args := slices.Clone(existing)
	addFlag := func(flag string) {
		if !slices.Contains(args, flag) {
			args = append(args, flag)
		}
	}
	switch strings.ToLower(filepath.Base(bin)) {
	case "nvim", "vim", "gvim", "mvim", "rvim", "rview", "view":
		addFlag("-R")
		addFlag("-M")
		args = append(args, "--", file)
	case "vi":
		addFlag("-R")
		args = append(args, "--", file)
	case "nano":
		addFlag("-v")
		args = append(args, "--", file)
	case "less", "more", "bat", "batcat":
		args = append(args, "--", file)
	case "code", "code-insiders", "cursor", "zed", "subl", "mate":
		if !slices.Contains(args, "-w") && !slices.Contains(args, "--wait") {
			args = append(args, "--wait")
		}
		args = append(args, file)
	default:
		args = append(args, file)
	}
	return args
}

func splitEditorCommand(spec string) ([]string, error) {
	if strings.ContainsRune(spec, 0) {
		return nil, errors.New("editor command must not contain NUL bytes")
	}
	var argv []string
	var cur strings.Builder
	var quote rune
	inToken, escaped := false, false
	for _, r := range spec {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			inToken = true
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			if r == '"' {
				quote = 0
			} else if r == '\\' {
				escaped = true
			} else {
				cur.WriteRune(r)
			}
		case r == '\\':
			escaped = true
			inToken = true
		case r == '\'' || r == '"':
			quote = r
			inToken = true
		case unicode.IsSpace(r):
			if inToken {
				argv = append(argv, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if escaped || quote != 0 {
		return nil, errors.New("editor command has an unclosed quote or trailing escape")
	}
	if inToken {
		argv = append(argv, cur.String())
	}
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("editor command is empty")
	}
	return argv, nil
}

func resolveExecutableInPath(name, pathEnv string) (string, error) {
	if strings.ContainsRune(name, filepath.Separator) {
		info, err := os.Stat(name)
		if err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
			return "", errors.New("not executable")
		}
		return name, nil
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func setEnvValue(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, entry)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}
