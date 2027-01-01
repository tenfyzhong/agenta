package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	rexDashboardWindowLabel   = "Agenta Dashboard"
	rexDashboardBlockPrefix   = "Agenta Dashboard: "
	rexFixtureDashboardMarker = "dashboard-opened"
	rexFixtureDashboardGate   = "dashboard-worker-release"
	rexFixtureRunWorker       = "run"
	rexFixtureFinishWorker    = "finish"
)

type dashboardRexView struct {
	ActiveWindow string `json:"active_window_id"`
	Windows      []struct {
		ID           string `json:"window_id"`
		Label        string
		FocusedBlock string `json:"focused_block_id"`
		Layers       []struct {
			Blocks []struct {
				ID    string `json:"block_id"`
				Label string
			}
		}
	}
}

func checkLiveRexDashboard(t *testing.T, ctx context.Context, rexBin, agentaBin, workspace string, env []string, team, member, gate string, scenario delegationScenario, call func(string, string) []byte) {
	t.Helper()
	watchPicker := scenario.watchPicker
	status := dashboardFixtureStatus(t, ctx, agentaBin, workspace, env, team)
	session := status.Team.Session
	if session == "" {
		// The provider can receive before the scheduler stores its Rex IDs.
		waitRexDashboard(t, ctx, "dashboard team session", func(ctx context.Context) (bool, error) {
			status = dashboardFixtureStatus(t, ctx, agentaBin, workspace, env, team)
			for _, task := range status.Tasks {
				if task.State == "blocked" {
					t.Fatalf("worker launch blocked: %s", task.Reason)
				}
			}
			session = status.Team.Session
			return session != "", nil
		})
	}
	viewParams := map[string]string{"session_id": session}
	var view dashboardRexView
	if err := rexIntegrationAPI(ctx, rexBin, env, "session.view", viewParams, &view); err != nil {
		t.Fatal(err)
	}
	// An existing caller tab stays in place when the worker splits it.
	boardIndex := 0
	if !scenario.standalone {
		boardIndex = 1
	}
	if len(view.Windows) != 2 || view.ActiveWindow != view.Windows[1-boardIndex].ID {
		t.Fatalf("unexpected tabs or focus: %+v", view)
	}
	var boardWindow, boardBlock string
	for i, window := range view.Windows {
		for _, layer := range window.Layers {
			for _, block := range layer.Blocks {
				if block.Label != rexDashboardBlockPrefix+team {
					continue
				}
				if boardBlock != "" || i != boardIndex || window.Label != rexDashboardWindowLabel || window.ID == view.ActiveWindow {
					t.Fatalf("unexpected dashboard tab: %+v", view)
				}
				boardWindow, boardBlock = window.ID, block.ID
			}
		}
	}
	if boardWindow == "" || boardBlock == "" {
		t.Fatalf("missing dashboard at worker launch: %+v", view)
	}
	// Give the isolated dashboard focus and drive the same terminal keys a user
	// presses. Session view can verify server focus without a GUI client.
	focus := map[string]string{"session_id": session, "block_id": boardBlock}
	if err := rexIntegrationAPI(ctx, rexBin, env, "session.focus_block", focus, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	sendKey := func(key string) {
		t.Helper()
		if _, err := dashboardRexCommand(ctx, rexBin, env, "send-key", "--session", session, "--block", boardBlock, key); err != nil {
			t.Fatal(err)
		}
	}
	waitRexDashboard(t, ctx, "conversation", func(ctx context.Context) (bool, error) {
		screen, err := dashboardRexCommand(ctx, rexBin, env, "capture", "--session", session, "--block", boardBlock, "--trim")
		return strings.Contains(screen, "CHAT") && strings.Contains(screen, "Agenta / Fixture Design"), err
	})
	sendKey("i")
	waitRexDashboard(t, ctx, "team details", func(ctx context.Context) (bool, error) {
		screen, err := dashboardRexCommand(ctx, rexBin, env, "capture", "--session", session, "--block", boardBlock, "--trim")
		if err != nil {
			return false, err
		}
		for _, field := range []string{"Team title  Fixture Design", "Main session title  Fixture Parent", "Main agent", "Main session ID", status.Team.MainSession, "Team ID", "Created"} {
			if !strings.Contains(screen, field) {
				return false, fmt.Errorf("missing %q in %s", field, screen)
			}
		}
		return true, nil
	})
	sendKey("q")
	sendKey("t")
	waitRexDashboardTaskRow(t, ctx, rexBin, env, session, boardBlock, "assigned")
	// Tab managers can replace the original window label with the terminal's OSC title.
	var terminal struct{ Title string }
	target := map[string]any{"session_id": session, "block_id": boardBlock, "args": map[string]any{}}
	if err := rexIntegrationAPI(ctx, rexBin, env, "com.superlogical.terminal.title", target, &terminal); err != nil {
		t.Fatal(err)
	}
	if terminal.Title != rexDashboardWindowLabel {
		t.Fatalf("dashboard terminal title = %q, want %q", terminal.Title, rexDashboardWindowLabel)
	}
	if err := os.WriteFile(gate, []byte(rexFixtureRunWorker), 0o600); err != nil {
		t.Fatal(err)
	}
	waitRexDashboardTaskRow(t, ctx, rexBin, env, session, boardBlock, "running")
	status = dashboardFixtureStatus(t, ctx, agentaBin, workspace, env, team)
	var workerBlock string
	for _, worker := range status.Workers {
		if worker.ID == member {
			workerBlock = worker.Block
		}
	}
	if status.Team.Running != 1 || workerBlock == "" {
		t.Fatalf("expected a running task and worker pane: %+v", status)
	}
	if scenario.agy && !scenario.standalone {
		call("send", fmt.Sprintf(`{"to":%q,"task":%q,"text":"Please report your findings"}`, member, status.Tasks[0].ID))
	}
	sendKey("enter")
	sendKey("d")
	waitRexDashboard(t, ctx, "selected task files", func(ctx context.Context) (bool, error) {
		screen, err := dashboardRexCommand(ctx, rexBin, env, "capture", "--session", session, "--block", boardBlock, "--trim")
		return strings.Contains(screen, "DETAILS") && strings.Contains(screen, "Review Fixture Plan") && strings.Contains(screen, "FILES"), err
	})
	sendKey("q")
	sendKey("w")
	sendKey("enter")
	waitRexDashboard(t, ctx, "dashboard jump to worker", func(ctx context.Context) (bool, error) {
		var view dashboardRexView
		if err := rexIntegrationAPI(ctx, rexBin, env, "session.view", viewParams, &view); err != nil {
			return false, err
		}
		for _, window := range view.Windows {
			if window.ID == view.ActiveWindow && window.ID != boardWindow && window.FocusedBlock == workerBlock {
				return true, nil
			}
		}
		return false, nil
	})
	// Rex may report the new focused block before the Dashboard receives
	// its focus acknowledgement and dismisses the worker picker.
	waitRexDashboard(t, ctx, "return to conversation after focus", func(ctx context.Context) (bool, error) {
		screen, err := dashboardRexCommand(ctx, rexBin, env, "capture", "--session", session, "--block", boardBlock, "--trim")
		if err != nil {
			return false, err
		}
		if !strings.Contains(screen, "Opened ") || !strings.Contains(screen, "j/k Scroll") {
			return false, fmt.Errorf("still waiting for focus acknowledgement: %s", screen)
		}
		return true, nil
	})
	// Exercise both navigation keys across the live Rex scenarios.
	backKey := "q"
	if watchPicker {
		backKey = "escape"
	}
	sendKey(backKey)
	waitForPicker := func(description string, active bool) {
		t.Helper()
		waitRexDashboard(t, ctx, description, func(ctx context.Context) (bool, error) {
			screen, err := dashboardRexCommand(ctx, rexBin, env, "capture", "--session", session, "--block", boardBlock, "--trim")
			return strings.Contains(screen, "Agenta / Active teams") && strings.Contains(screen, "PROGRESS") &&
				strings.Contains(screen, "LIVE") && strings.Contains(screen, team[:8]) == active, err
		})
	}
	waitForPicker(backKey+" returns to the active team list", true)
	finishWorker := func() {
		t.Helper()
		if err := os.WriteFile(gate, []byte(rexFixtureFinishWorker), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if watchPicker {
		finishWorker()
		waitForPicker("completed team leaves the active list without input", false)
	} else if scenario.standalone || scenario.agy {
		// Leave the tab open for the scheduler to close after the last worker.
		finishWorker()
		return
	}
	sendKey(backKey)
	waitRexDashboard(t, ctx, "dashboard quit closes its tab", func(ctx context.Context) (bool, error) {
		var view dashboardRexView
		if err := rexIntegrationAPI(ctx, rexBin, env, "session.view", viewParams, &view); err != nil {
			return false, err
		}
		for _, window := range view.Windows {
			if window.ID == boardWindow {
				return false, nil
			}
		}
		return true, nil
	})
	if !watchPicker {
		finishWorker()
	}
}

func waitRexDashboardTaskRow(t *testing.T, ctx context.Context, rexBin string, env []string, session, block, state string) {
	t.Helper()
	waitRexDashboard(t, ctx, "rendered "+state+" task", func(ctx context.Context) (bool, error) {
		screen, err := dashboardRexCommand(ctx, rexBin, env, "capture", "--session", session, "--block", block, "--trim")
		if err != nil {
			return false, err
		}
		for _, line := range strings.Split(screen, "\n") {
			if strings.Contains(line, "Review Fixture Plan") && strings.Contains(strings.ToLower(line), state) {
				return true, nil
			}
		}
		return false, fmt.Errorf("waiting for the task row to render, last screen:\n%s", screen)
	})
}

func dashboardRexCommand(ctx context.Context, binary string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, binary, append([]string{"--autostart=false"}, args...)...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("Rex %s: %w: %s", args[0], err, output)
	}
	return string(output), nil
}

func waitRexDashboard(t *testing.T, ctx context.Context, description string, ready func(context.Context) (bool, error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		ok, err := ready(ctx)
		if ok && err == nil {
			return
		}
		if err != nil && ctx.Err() == nil {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v (last error: %v)", description, ctx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}

func waitRexDashboardWorkerState(ctx context.Context, path, state string) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if data, err := os.ReadFile(path); err == nil && string(data) == state {
			return nil
		} else if err != nil && !os.IsNotExist(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("worker waiting for dashboard test state %q: %w", state, ctx.Err())
		case <-ticker.C:
		}
	}
}
