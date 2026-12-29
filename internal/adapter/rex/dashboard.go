package rex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const dashboardLabel = "Agenta Dashboard"

// ErrWorkerRunning defers cleanup until a later scheduler pass.
var ErrWorkerRunning = errors.New("Rex worker is still running")

// CleanupSession closes only the team's automatic dashboard. A true result
// means Rex already removed the session.
func CleanupSession(ctx context.Context, session, team string, workers []string) (bool, error) {
	return (adapter{call: callRex}).cleanupSession(ctx, session, team, workers)
}

// The user or Rex may have closed the session at any point during cleanup.
func cleanupFailure(err error) (bool, error) {
	if hasRexCode(err, "session_not_found") {
		return true, nil
	}
	return false, err
}

func (a adapter) cleanupSession(ctx context.Context, session, team string, workers []string) (bool, error) {
	if !hasSessionID(session) || !hasRexID("team:"+team, "team:") {
		return false, errors.New("cleanup requires full Rex session and team IDs")
	}
	blocks, err := a.listBlocks(ctx, session)
	if err != nil {
		return cleanupFailure(err)
	}
	var dashboard string
	for _, block := range blocks {
		if slices.Contains(workers, block.BlockID) {
			if err := a.waitForExit(ctx, session, block.BlockID); err != nil {
				return false, err
			}
		} else if block.teamDashboard(team) {
			dashboard = block.BlockID
		}
	}
	if dashboard != "" {
		if err := a.closeBlock(ctx, session, dashboard); err != nil {
			return cleanupFailure(err)
		}
	}
	return false, nil
}

// DestroyEmptySession is the fallback for sessions Rex did not close itself.
// Inspect the current layout, never the one observed before the last tab closed.
func DestroyEmptySession(ctx context.Context, session string) (bool, error) {
	return (adapter{call: callRex}).destroyEmptySession(ctx, session)
}

func (a adapter) destroyEmptySession(ctx context.Context, session string) (bool, error) {
	if !hasSessionID(session) {
		return false, errors.New("cleanup requires a full Rex session ID")
	}
	req := map[string]string{"session_id": session}
	var view struct {
		ID           string `json:"session_id"`
		ActiveWindow string `json:"active_window_id"`
		Windows      []struct{}
	}
	if err := a.call(ctx, "session.view", req, &view); err != nil {
		return cleanupFailure(err)
	}
	if view.ID != session {
		return false, errors.New("cannot verify the Rex session is empty")
	}
	// Rex omits windows and active_window_id when the last tab closes.
	if view.ActiveWindow != "" || len(view.Windows) != 0 {
		return false, nil
	}
	// session.destroy would also terminate detached blocks, which don't
	// appear in session.view. Recheck after the dashboard has closed.
	if remaining, err := a.listBlocks(ctx, session); err != nil {
		return cleanupFailure(err)
	} else if len(remaining) != 0 {
		return false, nil
	}
	if err := a.call(ctx, "session.destroy", req, &struct{}{}); err != nil {
		return cleanupFailure(err)
	}
	return true, nil
}

// Wait briefly for the worker to exit before deferring cleanup. Once it has
// exited, give Rex time to remove its pane from the layout.
func (a adapter) waitForExit(ctx context.Context, session, block string) error {
	var exited time.Time
	for attempt := 0; ; attempt++ {
		target, err := a.resolve(ctx, "block", block)
		if err != nil || target.SessionID != session {
			return err
		}
		if exited.IsZero() {
			alive, err := a.processAlive(ctx, target)
			if err != nil {
				return err
			}
			if !alive {
				exited = time.Now()
			} else if attempt > 0 {
				return ErrWorkerRunning
			}
		} else if time.Since(exited) >= 500*time.Millisecond {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// OpenDashboard places the team's dedicated dashboard tab first, creating it if needed.
// It preserves the selected tab and has no effect on the worker layout.
func OpenDashboard(ctx context.Context, session, team, dir, executable, home string) error {
	return (adapter{call: callRex}).openDashboard(ctx, session, team, dir, executable, home)
}

func (a adapter) openDashboard(ctx context.Context, session, team, dir, executable, home string) error {
	label := dashboardLabel + ": " + team
	if !hasSessionID(session) || !hasRexID("team:"+team, "team:") || rexLabel(label) != label || !filepath.IsAbs(home) {
		return errors.New("a dashboard requires a Rex session ID, team ID, and absolute data directory")
	}
	launch := Launch{
		Dir:     dir,
		Session: session,
		Argv:    []string{"/usr/bin/env", "AGENTA_HOME=" + home, executable, "dashboard", "--team", team},
	}
	if !filepath.IsAbs(executable) {
		return errors.New("the Agenta executable must be an absolute path")
	}
	if err := validateLaunch(launch); err != nil {
		return err
	}
	blocks, err := a.listBlocks(ctx, session)
	if err != nil {
		return err
	}
	for _, block := range blocks {
		if block.teamDashboard(team) {
			return a.placeDashboardFirst(ctx, session, block.WindowID)
		}
	}

	// Closing this dedicated TUI tab should not leave an exited dashboard pane.
	layout := terminalLayout(launch.Argv, launch.Dir, label)
	req := map[string]any{
		"session_id": session, "window_label": dashboardLabel, "layout": layout, "focus": false,
	}
	var result struct {
		windowBlocks
		WindowID string `json:"window_id"`
	}
	if err := a.call(ctx, "session.new_window", req, &result); err != nil {
		return err
	}
	if !hasRexID(result.WindowID, "window:") {
		return errors.New("the Rex server did not return the created window ID")
	}
	if _, err := result.singleBlock(); err != nil {
		return err
	}
	return a.placeDashboardFirst(ctx, session, result.WindowID)
}

func (a adapter) placeDashboardFirst(ctx context.Context, session, window string) error {
	// session.list_blocks is sorted by block ID. Only session.view gives tab order.
	var view struct {
		Windows []struct {
			ID string `json:"window_id"`
		}
	}
	if err := a.call(ctx, "session.view", map[string]string{"session_id": session}, &view); err != nil {
		return err
	}
	if len(view.Windows) == 0 || !hasRexID(view.Windows[0].ID, "window:") {
		return errors.New("the Rex server did not return the first window ID")
	}
	first := view.Windows[0].ID
	if first == window {
		return nil
	}
	return a.call(ctx, "session.move_window", map[string]string{
		"session_id": session, "window_id": window, "before_window_id": first,
	}, &struct{}{})
}

// SessionForBlock finds the session that currently contains a full block ID.
// An empty session means the block no longer exists.
func SessionForBlock(ctx context.Context, block string) (string, error) {
	if !hasBlockID(block) {
		return "", errors.New("a full Rex block ID is required")
	}
	resolved, err := (adapter{call: callRex}).resolve(ctx, "block", block)
	return resolved.SessionID, err
}

// Focus selects a worker's pane by its full ID in the expected session.
func Focus(ctx context.Context, session, block string) error {
	a := adapter{call: callRex}
	return a.focus(ctx, session, block, a.selectWindow)
}

func (a adapter) focus(ctx context.Context, session, block string, selectWindow func(context.Context, string, string) error) error {
	if !hasSessionID(session) || !hasBlockID(block) {
		return errors.New("focusing a Rex pane requires full session and block IDs")
	}
	resolved, err := a.resolve(ctx, "block", block)
	if err != nil {
		return err
	}
	if resolved.BlockID != block || resolved.SessionID != session || !hasRexID(resolved.WindowID, "window:") {
		return errors.New("the Rex pane is unavailable in this session")
	}
	req := map[string]string{"session_id": session, "block_id": block}
	if err := a.call(ctx, "session.focus_block", req, &struct{}{}); err != nil {
		return err
	}
	return selectWindow(ctx, session, resolved.WindowID)
}

func (a adapter) selectWindow(ctx context.Context, session, window string) error {
	caller := os.Getenv("REX_BLOCK")
	var pane target
	if hasBlockID(caller) {
		var err error
		pane, err = a.resolve(ctx, "block", caller)
		if err != nil {
			return err
		}
		if pane.SessionID == session && pane.WindowID == window {
			return nil
		}
	}
	client := os.Getenv("REX_CLIENT")
	if client != "" && !hasRexID(client, "client:") {
		resolved, err := a.resolve(ctx, "client", client)
		if err != nil {
			return err
		}
		client = resolved.ClientID
	}
	if client != "" {
		if missing, err := a.tryClient(ctx, client, session, window); !missing {
			return err
		}
	}
	owner, err := a.callerClient(ctx, pane)
	if err != nil {
		return err
	}
	if owner != "" && owner != client {
		if missing, err := a.tryClient(ctx, owner, session, window); !missing {
			return err
		}
	}
	// Headless terminals can still update server focus. Only choose a GUI
	// automatically when a single connected app is attached to the team.
	var result struct {
		Clients []struct {
			ID    string `json:"client_id"`
			State string `json:"connection_state"`
		} `json:"clients"`
	}
	query := map[string]any{"session_id": session, "kinds": []string{"app"}}
	if err := a.call(ctx, "client.list", query, &result); err != nil {
		return err
	}
	var app string
	for _, candidate := range result.Clients {
		if candidate.State == "lost" || !hasRexID(candidate.ID, "client:") || candidate.ID == client || candidate.ID == owner {
			continue
		}
		if app != "" {
			return errors.New("several Rex clients are attached and no originating client is available")
		}
		app = candidate.ID
	}
	if app == "" {
		return nil
	}
	return a.selectOnClient(ctx, app, session, window)
}

// A rejected selection must not be redirected unless the original client
// itself is gone. Preserve a missing window error from a connected client.
func (a adapter) tryClient(ctx context.Context, client, session, window string) (missing bool, err error) {
	err = a.selectOnClient(ctx, client, session, window)
	if !hasRexCode(err, "not_found") {
		return false, err
	}
	target, checkErr := a.resolve(ctx, "client", client)
	if checkErr != nil || target.ClientID != "" {
		return false, err
	}
	return true, nil
}

func (a adapter) callerClient(ctx context.Context, pane target) (string, error) {
	if pane.BlockID == "" {
		return "", nil
	}
	blocks, err := a.listBlocks(ctx, pane.SessionID)
	if err != nil {
		if hasRexCode(err, "session_not_found") {
			return "", nil
		}
		return "", err
	}
	for _, block := range blocks {
		if block.BlockID == pane.BlockID && hasRexID(block.Owner, "client:") {
			return block.Owner, nil
		}
	}
	return "", nil
}

func (a adapter) selectOnClient(ctx context.Context, client, session, window string) error {
	req := map[string]any{
		"client_id": client, "action": "session.select",
		"args": map[string]string{"session_id": session, "window_id": window},
	}
	if err := a.call(ctx, "client.perform", req, &struct{}{}); err != nil {
		var apiErr *rexAPIError
		if errors.As(err, &apiErr) && apiErr.code == "refused" && apiErr.detail != "" {
			return errors.New(apiErr.detail)
		}
		return err
	}
	return nil
}

type dashboardBlock struct {
	BlockID   string `json:"block_id"`
	Label     string `json:"label"`
	Owner     string `json:"owner"`
	Placement string `json:"placement"`
	WindowID  string `json:"window_id"`
}

func (b dashboardBlock) placed() bool {
	return b.Placement == "placed" && hasBlockID(b.BlockID) && hasRexID(b.WindowID, "window:")
}

func (b dashboardBlock) teamDashboard(team string) bool {
	return b.Label == dashboardLabel+": "+team && b.placed()
}

func (a adapter) listBlocks(ctx context.Context, session string) ([]dashboardBlock, error) {
	var result struct {
		Blocks []dashboardBlock `json:"blocks"`
	}
	err := a.call(ctx, "session.list_blocks", map[string]string{"session_id": session}, &result)
	return result.Blocks, err
}

// Terminals returns the reported program status of each requested, placed Rex
// pane. A missing entry means unavailable or unreported status.
func Terminals(ctx context.Context, session string, blocks []string) (map[string]string, error) {
	return (adapter{call: callRex}).terminals(ctx, session, blocks)
}

func (a adapter) terminals(ctx context.Context, session string, blocks []string) (map[string]string, error) {
	status := make(map[string]string)
	if len(blocks) == 0 {
		return status, nil
	}
	if !hasSessionID(session) {
		return nil, errors.New("terminal status requires a full Rex session ID")
	}
	requested := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		requested[block] = true
	}
	placed, err := a.listBlocks(ctx, session)
	if err != nil {
		return nil, err
	}
	for _, block := range placed {
		if !requested[block.BlockID] || !block.placed() {
			continue
		}
		if ctx.Err() != nil {
			return status, ctx.Err()
		}
		var result struct {
			Records []struct {
				State string `json:"state"`
			} `json:"records"`
		}
		req := map[string]any{"session_id": session, "block_id": block.BlockID, "args": map[string]any{}}
		if err := a.call(ctx, "com.superlogical.terminal.program_status", req, &result); err != nil {
			// A pane may close between calls, or the installed Rex may not
			// provide this method. Other panes can still report their status.
			continue
		}
		// A blocking report deserves attention even if another program in
		// the pane is still working.
		priority := map[string]int{"idle": 1, "done": 2, "error": 3, "working": 4, "blocked": 5}
		var best string
		for _, record := range result.Records {
			if priority[record.State] > priority[best] {
				best = record.State
			}
		}
		if best != "" {
			status[block.BlockID] = best
		}
	}
	return status, ctx.Err()
}
