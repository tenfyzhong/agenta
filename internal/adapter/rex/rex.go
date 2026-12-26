// Package rex starts and inspects local Rex terminal workers.
package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const workersPerTab = 3

// Launch describes a single worker. Argv[0] and Dir must be absolute paths.
// Argv is saved in the Rex terminal configuration and must contain no secrets.
type Launch struct {
	Team, Member, Dir, Anchor, Session string
	Index                              int
	Argv                               []string
}

// ErrNotificationUnsupported indicates that Rex does not expose a safe
// terminal notification method for this adapter.
var ErrNotificationUnsupported = errors.New("the Rex adapter does not support out-of-band terminal notifications")

// Start launches a worker beside Anchor or in a new tab. A first worker with
// no explicit target starts in a dedicated Rex session.
func Start(ctx context.Context, l Launch) (string, error) {
	return (adapter{call: callRex}).start(ctx, l)
}

// Alive reports whether the process started in blockID has yet to exit.
func Alive(ctx context.Context, blockID string) (bool, error) {
	return (adapter{call: callRex}).alive(ctx, blockID)
}

// Notify reports that there is no supported out-of-band notification for
// the block. It never sends input to the terminal program.
func Notify(ctx context.Context, blockID, notice string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrNotificationUnsupported
}

type adapter struct {
	call func(context.Context, string, any, any) error
}

func (a adapter) start(ctx context.Context, l Launch) (string, error) {
	if err := validateLaunch(l); err != nil {
		return "", err
	}
	var anchor target
	if l.Anchor != "" {
		if !hasBlockID(l.Anchor) {
			return "", errors.New("the Rex anchor must be a full block ID")
		}
		resolved, err := a.resolve(ctx, "block", l.Anchor)
		if err != nil {
			return "", err
		}
		if resolved.BlockID != l.Anchor || resolved.SessionID == "" {
			return "", errors.New("the Rex anchor block was not found")
		}
		anchor = resolved
	}

	sessionID := anchor.SessionID
	if l.Session != "" {
		session, err := a.resolve(ctx, "session", l.Session)
		if err != nil {
			return "", err
		}
		if session.SessionID == "" {
			return "", errors.New("the Rex session was not found")
		}
		if sessionID != "" && sessionID != session.SessionID {
			return "", errors.New("the Rex anchor belongs to a different session")
		}
		sessionID = session.SessionID
	}

	label := rexLabel("Agenta · " + l.Team)
	tabLabel := label
	if group := l.Index / workersPerTab; group != 0 {
		tabLabel = rexLabel(fmt.Sprintf("Agenta %d · %s", group+1, l.Team))
	}
	layout := workerLayout(l)
	if sessionID == "" {
		if l.Index != 0 {
			return "", errors.New("additional Rex workers require a session or an anchor")
		}
		return a.createSession(ctx, label, tabLabel, layout)
	}

	req := map[string]any{"session_id": sessionID, "layout": layout, "focus": false}
	method := "session.new_window"
	if l.Index%workersPerTab == 0 && (l.Index != 0 || l.Anchor == "") {
		req["window_label"] = tabLabel
	} else {
		if anchor.WindowID == "" {
			return "", errors.New("the Rex split requires an anchor placed in a window")
		}
		method = "session.new_split"
		req["anchor_id"] = anchor.BlockID
		req["direction"] = "horizontal"
		req["side"] = "after"
	}
	var result windowBlocks
	if err := a.call(ctx, method, req, &result); err != nil {
		return "", err
	}
	return result.singleBlock()
}

func validateLaunch(l Launch) error {
	if l.Index < 0 {
		return errors.New("the Rex worker index must be non-negative")
	}
	if l.Session != "" && strings.TrimSpace(l.Session) == "" {
		return errors.New("the Rex session must not be blank")
	}
	if !filepath.IsAbs(l.Dir) {
		return errors.New("the Rex working directory must be absolute")
	}
	if info, err := os.Stat(l.Dir); err != nil || !info.IsDir() {
		return errors.New("the Rex working directory is unavailable")
	}
	if len(l.Argv) == 0 || !filepath.IsAbs(l.Argv[0]) {
		return errors.New("the Rex executable must be absolute")
	}
	if info, err := os.Stat(l.Argv[0]); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("the Rex executable is unavailable or not executable")
	}
	for _, arg := range l.Argv {
		if strings.ContainsRune(arg, 0) {
			return errors.New("the Rex arguments must not contain NUL bytes")
		}
	}
	return nil
}

func workerLayout(l Launch) map[string]any {
	return map[string]any{
		"block": map[string]any{
			"flavor": "com.superlogical.terminal.shell",
			"label":  rexLabel(l.Member),
			"options": map[string]any{
				// Let Rex initialize the user's normal prompt environment before
				// launching the worker, including tools used by provider hooks.
				"login":       true,
				"interactive": true,
				"command":     l.Argv,
				"cwd":         l.Dir,
				"exit":        map[string]any{"on_completion": false},
			},
		},
	}
}

func rexLabel(label string) string {
	label = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, label)
	for len(label) > 128 {
		_, n := utf8.DecodeLastRuneInString(label)
		label = label[:len(label)-n]
	}
	return strings.TrimSpace(label)
}

type windowBlocks struct {
	BlockIDs []string `json:"block_ids"`
}

func (w windowBlocks) singleBlock() (string, error) {
	if len(w.BlockIDs) != 1 || !hasBlockID(w.BlockIDs[0]) {
		return "", errors.New("the Rex server did not return the created block ID")
	}
	return w.BlockIDs[0], nil
}

func (a adapter) createSession(ctx context.Context, label, tabLabel string, layout map[string]any) (string, error) {
	req := map[string]any{
		"label": label,
		"initial_windows": []map[string]any{
			{"window_label": tabLabel, "layout": layout},
		},
	}
	var result struct {
		InitialWindows []windowBlocks `json:"initial_windows"`
	}
	if err := a.call(ctx, "session.create", req, &result); err != nil {
		return "", err
	}
	if len(result.InitialWindows) != 1 {
		return "", errors.New("the Rex server did not return the initial window")
	}
	return result.InitialWindows[0].singleBlock()
}

type target struct {
	BlockID   string `json:"block_id"`
	SessionID string `json:"session_id"`
	WindowID  string `json:"window_id"`
}

func (a adapter) resolve(ctx context.Context, kind, query string) (target, error) {
	req := map[string][]string{"kinds": {kind}, "queries": {query}}
	var result struct {
		Results []struct {
			Status string `json:"status"`
			Target target `json:"target"`
		} `json:"results"`
	}
	if err := a.call(ctx, "target.resolve", req, &result); err != nil {
		return target{}, err
	}
	if len(result.Results) != 1 {
		return target{}, errors.New("the Rex server returned an invalid target resolution")
	}
	match := result.Results[0]
	switch match.Status {
	case "resolved":
		return match.Target, nil
	case "not_found":
		return target{}, nil
	case "ambiguous":
		return target{}, fmt.Errorf("the Rex %s target is ambiguous", kind)
	default:
		return target{}, errors.New("the Rex server returned an unknown target resolution")
	}
}

func hasBlockID(id string) bool {
	return strings.HasPrefix(id, "block:") && len(id) > len("block:") &&
		strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) == -1
}

func (a adapter) alive(ctx context.Context, blockID string) (bool, error) {
	if !hasBlockID(blockID) {
		return false, errors.New("the Rex liveness check requires a full block ID")
	}
	block, err := a.resolve(ctx, "block", blockID)
	if err != nil || block.BlockID == "" {
		return false, err
	}
	if block.BlockID != blockID || block.SessionID == "" {
		return false, errors.New("the Rex server returned an invalid block target")
	}
	req := map[string]string{"session_id": block.SessionID, "block_id": block.BlockID}
	var result struct {
		LastExit json.RawMessage `json:"last_exit"`
	}
	if err := a.call(ctx, "com.superlogical.terminal.process", req, &result); err != nil {
		// A block can close after target resolution. Recheck before treating
		// the process lookup failure as an unavailable Rex server.
		if after, checkErr := a.resolve(ctx, "block", blockID); checkErr == nil && after.BlockID == "" {
			return false, nil
		}
		return false, err
	}
	if len(result.LastExit) == 0 {
		return false, errors.New("the Rex server did not return the process exit state")
	}
	return bytes.Equal(result.LastExit, []byte("null")), nil
}

func callRex(ctx context.Context, method string, req, out any) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode Rex request: %w", err)
	}
	bin, err := rexExecutable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, "--autostart=false", "api", "call", method, "-")
	cmd.Env = localEnvironment(os.Environ())
	cmd.Stdin = bytes.NewReader(payload)
	response, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("the Rex server %s failed: %w", method, err)
	}
	if err := json.Unmarshal(response, out); err != nil {
		return fmt.Errorf("decode Rex %s response: %w", method, err)
	}
	return nil
}

func rexExecutable() (string, error) {
	if bin := os.Getenv("AGENTA_REX_BIN"); bin != "" {
		if !filepath.IsAbs(bin) {
			return "", errors.New("AGENTA_REX_BIN must be an absolute path")
		}
		return bin, nil
	}
	if bin, err := configuredRexExecutable(); bin != "" || err != nil {
		return bin, err
	}
	if bin, err := exec.LookPath("rex"); err == nil {
		return bin, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		// A GUI agent may inherit a PATH that lacks Rex.app's CLI.
		bin := filepath.Join(home, "Library", "Application Support", "com.superlogical.rex", "RexServer", "Versions", "Current", "Rex Server.app", "Contents", "MacOS", "rex")
		if info, err := os.Stat(bin); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return bin, nil
		}
	}
	return "", errors.New("the Rex executable was not found")
}

func localEnvironment(env []string) []string {
	local := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "REX_SERVER", "REX_CLIENT", "REX_BLOCK":
			continue
		}
		local = append(local, entry)
	}
	return local
}
