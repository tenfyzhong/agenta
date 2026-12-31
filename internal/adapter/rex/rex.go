// Package rex starts and inspects local Rex terminal workers.
package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
)

// Launch describes a single worker. Team and Member are display titles.
// Argv[0] and Dir must be absolute paths.
// Argv is saved in the Rex terminal configuration and must contain no secrets.
type Launch struct {
	Team, Member, Dir, Anchor, Session string
	Index                              int
	Argv                               []string
	Dashboard                          *Dashboard
}

// ErrNotificationUnsupported indicates that Rex does not expose a safe
// terminal notification method for this adapter.
var ErrNotificationUnsupported = errors.New("the Rex adapter does not support out-of-band terminal notifications")

// ErrWorkerMoved means the exact pane now belongs to another session.
var ErrWorkerMoved = errors.New("the Rex worker moved to another session")

// Start launches a worker in Anchor's tab or a new tab and returns its
// block and session IDs. Without a saved session, the first worker gets a
// new session if the caller supplied no block or Rex confirms it is gone.
func Start(ctx context.Context, l Launch) (blockID, sessionID string, err error) {
	return (adapter{call: callRex}).start(ctx, l)
}

// Rename updates the visible label of a worker's block.
func Rename(ctx context.Context, blockID, title string) error {
	return (adapter{call: callRex}).rename(ctx, blockID, title)
}

// CloseWorker closes only the recorded worker pane, even on a shared tab.
func CloseWorker(ctx context.Context, session, block string) error {
	return (adapter{call: callRex}).closeWorker(ctx, session, block)
}

func (a adapter) closeWorker(ctx context.Context, session, block string) error {
	if !hasSessionID(session) || !hasBlockID(block) {
		return errors.New("closing a Rex worker requires full session and block IDs")
	}
	target, err := a.resolve(ctx, "block", block)
	if err != nil || target.BlockID == "" {
		return err
	}
	if target.SessionID != session {
		return ErrWorkerMoved
	}
	err = a.call(ctx, "block.close", map[string]string{"session_id": session, "block_id": block}, &struct{}{})
	if err == nil {
		return nil
	}
	if hasRexCode(err, "not_found") || hasRexCode(err, "session_not_found") {
		// Re-resolve the exact block ID before treating not_found or
		// session_not_found as confirmed closure: the pane may have been moved
		// to another session between target.resolve and block.close.
		recheck, checkErr := a.resolve(ctx, "block", block)
		if checkErr != nil {
			return checkErr
		}
		if recheck.BlockID == "" {
			return nil
		}
		if recheck.SessionID != session {
			return ErrWorkerMoved
		}
		return err
	}
	return err
}

func (a adapter) closeBlock(ctx context.Context, session, block string) error {
	err := a.call(ctx, "block.close", map[string]string{"session_id": session, "block_id": block}, &struct{}{})
	// The block may have exited between inspection and the exact-ID close.
	if hasRexCode(err, "not_found") {
		return nil
	}
	return err
}

// Alive reports whether the process started in blockID has yet to exit.
func Alive(ctx context.Context, blockID string) (bool, error) {
	return (adapter{call: callRex}).alive(ctx, blockID)
}

// WorkerPaneSession checks the wrapper's process and verifies that any
// different previously recorded session has disappeared.
func WorkerPaneSession(ctx context.Context, blockID string, pid int, previousSession string) (string, error) {
	return (adapter{call: callRex}).workerPaneSession(ctx, blockID, pid, previousSession)
}

// ErrWorkerPaneVerificationUnavailable indicates that Rex could not check the pane.
var ErrWorkerPaneVerificationUnavailable = errors.New("Rex worker pane verification unavailable")

func (a adapter) workerPaneSession(ctx context.Context, blockID string, pid int, previousSession string) (string, error) {
	if !hasBlockID(blockID) || pid <= 0 {
		return "", errors.New("worker pane recovery requires a full block ID and process ID")
	}
	block, err := a.resolve(ctx, "block", blockID)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrWorkerPaneVerificationUnavailable, err)
	}
	if block.BlockID != blockID {
		return "", errors.New("the Rex worker block was not found")
	}
	req := map[string]string{"session_id": block.SessionID, "block_id": block.BlockID}
	var process struct {
		Child    *struct{ PID int } `json:"child"`
		LastExit json.RawMessage    `json:"last_exit"`
	}
	if err := a.call(ctx, "com.superlogical.terminal.process", req, &process); err != nil {
		return "", fmt.Errorf("%w: %w", ErrWorkerPaneVerificationUnavailable, err)
	}
	if process.Child == nil || process.Child.PID != pid || !bytes.Equal(process.LastExit, []byte("null")) {
		return "", errors.New("the Rex worker block does not own the live wrapper process")
	}
	if previousSession != "" && previousSession != block.SessionID {
		if !hasSessionID(previousSession) {
			return "", errors.New("worker pane recovery requires a full previous session ID")
		}
		previous, err := a.resolve(ctx, "session", previousSession)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrWorkerPaneVerificationUnavailable, err)
		}
		if previous.SessionID != "" {
			return "", errors.New("worker pane is outside the expected Rex session")
		}
	}
	return block.SessionID, nil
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

func (a adapter) start(ctx context.Context, l Launch) (blockID, sessionID string, err error) {
	if err := validateLaunch(l); err != nil {
		return "", "", err
	}
	var anchor target
	if l.Anchor != "" {
		anchor, err = a.resolve(ctx, "block", l.Anchor)
		if err != nil {
			return "", "", err
		}
	}

	sessionID = anchor.SessionID
	if l.Session != "" {
		if sessionID != "" && sessionID != l.Session {
			return "", "", errors.New("the Rex anchor belongs to a different session")
		}
		session, err := a.resolve(ctx, "session", l.Session)
		if err != nil {
			return "", "", err
		}
		if session.SessionID != "" && session.SessionID != l.Session {
			return "", "", errors.New("the Rex server returned a different session")
		}
		sessionID = session.SessionID
	} else if l.Index > 0 && anchor.BlockID == "" {
		return "", "", errors.New("the Rex anchor block was not found")
	}

	tabLabel := rexLabel(l.Member)
	layout := workerLayout(l, tabLabel)
	if sessionID != "" {
		var created string
		if l.Dashboard != nil && (l.Index == 0 || l.Session != sessionID) {
			created, err = a.ensureDashboard(ctx, sessionID, l.Dashboard)
			if err != nil {
				log.Printf("open dashboard: %v", err)
			}
		}
		blockID, err = a.placeWorker(ctx, sessionID, anchor, tabLabel, layout)
		if err == nil {
			return blockID, sessionID, nil
		}
		if created != "" {
			if closeErr := a.closeBlock(ctx, sessionID, created); closeErr != nil && !hasRexCode(closeErr, "session_not_found") {
				log.Printf("close dashboard after failed worker launch: %v", closeErr)
			}
		}
		if !hasRexCode(err, "session_not_found") || (l.Index > 0 && l.Session == "") {
			return "", "", err
		}
	}
	return a.createSession(ctx, rexLabel("Agenta "+strings.TrimSpace(l.Team)), tabLabel, layout, l.Dashboard)
}

func (a adapter) placeWorker(ctx context.Context, session string, anchor target, tabLabel string, layout map[string]any) (string, error) {
	rejected := make(map[string]error)
	for {
		id, direction, err := a.workerSplit(ctx, anchor)
		if err != nil {
			return "", err
		}
		if previous := rejected[id]; previous != nil {
			return "", previous
		}
		// A split can start with at most three existing panes. Bound layout
		// churn even if other clients keep replacing panes under us.
		if len(rejected) >= 3 {
			id = ""
		}
		req := map[string]any{"session_id": session, "layout": layout, "focus": false}
		method := "session.new_window"
		if id != "" {
			method = "session.new_split"
			req["anchor_id"] = id
			req["direction"] = direction
			req["side"] = "after"
		} else if tabLabel != "" {
			req["window_label"] = tabLabel
		}
		var result windowBlocks
		err = a.call(ctx, method, req, &result)
		// Rex rejects a missing split target before placing any blocks. It
		// also uses not_found for unknown flavors. Never try the same target
		// twice or repeat a launch with an uncertain outcome.
		if id != "" && hasRexCode(err, "not_found") {
			rejected[id] = err
			continue
		}
		if err != nil {
			return "", err
		}
		return result.singleBlock()
	}
}

// The latest worker identifies the tab, but the next split may be in the
// opposite column. Use the live tiled layout so closed panes free their slots.
func (a adapter) workerSplit(ctx context.Context, anchor target) (id, direction string, err error) {
	if anchor.WindowID == "" {
		return "", "", nil
	}
	var view struct {
		Windows []struct {
			ID     string `json:"window_id"`
			Layers []struct{ Layout layoutNode }
		}
	}
	if err := a.call(ctx, "session.view", map[string]string{"session_id": anchor.SessionID}, &view); err != nil {
		return "", "", err
	}
	for _, w := range view.Windows {
		if w.ID == anchor.WindowID && len(w.Layers) > 0 {
			layout := w.Layers[0].Layout
			if layout.contains(anchor.BlockID) {
				id, direction = layout.nextSplit()
			}
			break
		}
	}
	return id, direction, nil
}

type layoutNode struct {
	BlockID string `json:"block_id"`
	Split   *struct {
		ID            string `json:"split_id"`
		Direction     string
		Before, After layoutNode
	}
}

func (n layoutNode) contains(block string) bool {
	if n.Split == nil {
		return n.BlockID == block
	}
	return n.Split.Before.contains(block) || n.Split.After.contains(block)
}

func (n layoutNode) stackedPair() bool {
	s := n.Split
	return s != nil && s.Direction == "vertical" && hasBlockID(s.Before.BlockID) && hasBlockID(s.After.BlockID)
}

// Create two columns, then fill the bottom row from left to right. Leave
// full grids and custom layouts intact by starting a new tab.
func (n layoutNode) nextSplit() (id, direction string) {
	if n.Split == nil {
		return n.BlockID, "horizontal"
	}
	if n.stackedPair() && hasRexID(n.Split.ID, "split:") {
		// The other column closed. Split beside the whole remaining pair.
		return n.Split.ID, "horizontal"
	}
	if n.Split.Direction == "horizontal" {
		left, right := n.Split.Before, n.Split.After
		if hasBlockID(left.BlockID) && (hasBlockID(right.BlockID) || right.stackedPair()) {
			return left.BlockID, "vertical"
		}
		if left.stackedPair() && hasBlockID(right.BlockID) {
			return right.BlockID, "vertical"
		}
	}
	return "", ""
}

func validateLaunch(l Launch) error {
	if l.Index < 0 {
		return errors.New("the Rex worker index must be non-negative")
	}
	if l.Session != "" && !hasSessionID(l.Session) {
		return errors.New("the Rex session must be a full session ID")
	}
	if l.Anchor != "" && !hasBlockID(l.Anchor) {
		return errors.New("the Rex anchor must be a full block ID")
	}
	if l.Index > 0 && l.Session == "" && l.Anchor == "" {
		return errors.New("additional Rex workers require a session or an anchor")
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

func workerLayout(l Launch, label string) map[string]any {
	return terminalLayout(l.Argv, l.Dir, label)
}

func terminalLayout(argv []string, dir, label string) map[string]any {
	return map[string]any{
		"block": map[string]any{
			"flavor": "com.superlogical.terminal.shell",
			"label":  label,
			"options": map[string]any{
				// The worker starts one interactive login shell to resolve
				// the provider. Disable Rex's shell and login wrappers so
				// the terminal foreground process reflects the worker.
				"shell":   "none",
				"login":   false,
				"command": argv,
				"cwd":     dir,
				"exit":    map[string]any{"on_completion": true},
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
	runes := []rune(label)
	return strings.TrimSpace(string(runes[:min(len(runes), 128)]))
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

func (a adapter) createSession(ctx context.Context, label, tabLabel string, layout map[string]any, dashboard *Dashboard) (blockID, sessionID string, err error) {
	window := map[string]any{"layout": layout}
	if tabLabel != "" {
		window["window_label"] = tabLabel
	}
	// Rex creates initial windows in order and focuses the last one.
	windows := []map[string]any{}
	if dashboard != nil {
		if board, err := dashboard.window(); err != nil {
			log.Printf("open dashboard: %v", err)
		} else {
			windows = append(windows, board)
		}
	}
	windows = append(windows, window)
	req := map[string]any{"label": label, "initial_windows": windows}
	var result struct {
		SessionID      string         `json:"session_id"`
		InitialWindows []windowBlocks `json:"initial_windows"`
	}
	if err := a.call(ctx, "session.create", req, &result); err != nil {
		return "", "", err
	}
	if !hasSessionID(result.SessionID) {
		return "", "", errors.New("the Rex server did not return the created session ID")
	}
	if len(result.InitialWindows) != len(windows) {
		return "", "", errors.New("the Rex server did not return the initial window")
	}
	blockID, err = result.InitialWindows[len(windows)-1].singleBlock()
	if err != nil {
		return "", "", err
	}
	return blockID, result.SessionID, nil
}

type target struct {
	BlockID   string `json:"block_id"`
	ClientID  string `json:"client_id"`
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
		if kind == "client" {
			if !hasRexID(match.Target.ClientID, "client:") {
				return target{}, errors.New("the Rex server returned an invalid client target")
			}
			return match.Target, nil
		}
		if !hasSessionID(match.Target.SessionID) || (kind == "block" && !hasBlockID(match.Target.BlockID)) {
			return target{}, errors.New("the Rex server returned an invalid target")
		}
		if kind == "block" && match.Target.BlockID != query {
			return target{}, errors.New("the Rex server returned a different block")
		}
		return match.Target, nil
	case "not_found":
		return target{}, nil
	case "ambiguous":
		return target{}, fmt.Errorf("the Rex %s target is ambiguous", kind)
	default:
		return target{}, errors.New("the Rex server returned an unknown target resolution")
	}
}

func hasRexID(id, prefix string) bool {
	return strings.HasPrefix(id, prefix) && len(id) > len(prefix) &&
		strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) == -1
}

func hasBlockID(id string) bool   { return hasRexID(id, "block:") }
func hasSessionID(id string) bool { return hasRexID(id, "session:") }

func (a adapter) rename(ctx context.Context, blockID, title string) error {
	title = rexLabel(title)
	if !hasBlockID(blockID) || title == "" {
		return errors.New("renaming a Rex worker requires a full block ID and a title")
	}
	block, err := a.resolve(ctx, "block", blockID)
	if err != nil {
		return err
	}
	if block.BlockID != blockID {
		return errors.New("the Rex worker block was not found")
	}
	req := map[string]string{"session_id": block.SessionID, "block_id": blockID, "label": title}
	if err := a.call(ctx, "session.set_block_label", req, &struct{}{}); err != nil {
		return err
	}
	if hasRexID(block.WindowID, "window:") {
		windowReq := map[string]string{"session_id": block.SessionID, "window_id": block.WindowID, "label": title}
		return a.call(ctx, "session.set_window_label", windowReq, &struct{}{})
	}
	return nil
}

func (a adapter) alive(ctx context.Context, blockID string) (bool, error) {
	if !hasBlockID(blockID) {
		return false, errors.New("the Rex liveness check requires a full block ID")
	}
	block, err := a.resolve(ctx, "block", blockID)
	if err != nil || block.BlockID == "" {
		return false, err
	}
	return a.processAlive(ctx, block)
}

func (a adapter) processAlive(ctx context.Context, block target) (bool, error) {
	req := map[string]string{"session_id": block.SessionID, "block_id": block.BlockID}
	var result struct {
		LastExit json.RawMessage `json:"last_exit"`
	}
	if err := a.call(ctx, "com.superlogical.terminal.process", req, &result); err != nil {
		// A block can close after target resolution. Recheck before treating
		// the process lookup failure as an unavailable Rex server.
		if after, checkErr := a.resolve(ctx, "block", block.BlockID); checkErr == nil && after.BlockID == "" {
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
		var detail, code string
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			detail, code = parseRexStderr(exitErr.Stderr)
		}
		return &rexAPIError{method: method, detail: detail, code: code, err: err}
	}
	if err := json.Unmarshal(response, out); err != nil {
		return fmt.Errorf("decode Rex %s response: %w", method, err)
	}
	return nil
}

type rexAPIError struct {
	method string
	detail string
	code   string
	err    error
}

func hasRexCode(err error, code string) bool {
	var apiErr *rexAPIError
	return errors.As(err, &apiErr) && apiErr.code == code
}

func (e *rexAPIError) Error() string {
	if e.detail != "" {
		return fmt.Sprintf("the Rex server %s failed: %s", e.method, e.detail)
	}
	return fmt.Sprintf("the Rex server %s failed: %v", e.method, e.err)
}

func (e *rexAPIError) Unwrap() error {
	return e.err
}

func parseRexStderr(stderr []byte) (detail, code string) {
	var line string
	for _, raw := range strings.Split(string(stderr), "\n") {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			line = trimmed
			break
		}
	}
	if line == "" {
		return "", ""
	}
	line = strings.TrimPrefix(line, "Error: ")
	if strings.HasPrefix(line, `stream response "`) {
		if _, rest, ok := strings.Cut(line, `" failed: `); ok {
			line = rest
		}
	}
	if idx := strings.LastIndex(line, " (status="); idx != -1 && strings.HasSuffix(line, ")") {
		meta := line[idx+2 : len(line)-1]
		for _, field := range strings.Fields(meta) {
			if value, ok := strings.CutPrefix(field, "code="); ok {
				code = value
			}
		}
		line = strings.TrimSpace(line[:idx])
	}
	return line, code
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
