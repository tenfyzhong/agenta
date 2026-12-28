package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pelletier/go-toml/v2"
	"github.com/tenfyzhong/agenta/internal/adapter/native"
	"github.com/tenfyzhong/agenta/internal/board"
)

const (
	rexIntegrationAssignment = "Read the integration fixture through the Agenta bus."
	rexIntegrationPlan       = "# Integration plan\n\nRead the fixture without changing it.\n"
	rexIntegrationResult     = "The worker received the assignment, read the plan, and completed the task."
	rexIntegrationMarker     = ".agenta-rex-integration-workspace"
	rexIntegrationRole       = "backend"
	rexIntegrationRoleText   = "Report the storage and API checks in the result."
	rexIntegrationModel      = "test-model"
	rexIntegrationOverride   = "test-model-override"
	rexIsolatedClient        = "rex-isolated-test-client"
)

type rexIntegrationMessage struct {
	Events []struct {
		Type, Text, Task, Ref string
		TaskState             string `json:"task_state"`
		PlanRef               string `json:"plan_ref"`
		Role                  string `json:"role"`
		RoleInstructions      string `json:"role_instructions"`
	}
}

// The test copies its own executable to private paths named codex, agy and rex
// to exercise the real launcher with local fixture processes.
func TestMain(m *testing.M) {
	// runWorker uses the current executable for the post-login config helper.
	if len(os.Args) == 4 && os.Args[1] == "worker" && os.Args[2] == "--opencode-config" {
		main()
		return
	}
	program := filepath.Base(os.Args[0])
	if root := os.Getenv("FIXTURE_TEAM"); root != "" {
		var err error
		switch {
		case program == "rex":
			err = recordE2ETerminal(root)
		case slices.Contains(fixtureAgents, program):
			err = fixtureProvider(program)
		default:
			os.Exit(m.Run())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if program == rexIsolatedClient {
		if err := runRexIsolatedClient(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if program == "codex" || program == "rex" || program == "agy" {
		executable, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fixture := filepath.Dir(executable)
		if workspace, err := os.ReadFile(filepath.Join(fixture, rexIntegrationMarker)); err == nil {
			run := runRexIntegrationCodex
			if program == "rex" {
				run = runRexFixture
			} else if program == "agy" {
				run = runRexIntegrationAgy
			}
			if err := run(string(workspace)); err != nil {
				fmt.Fprintln(os.Stderr, err)
				_ = os.WriteFile(filepath.Join(fixture, program+"-error.log"), []byte(err.Error()), 0o600)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

// Exercise explicit completion without a native Stop hook.
func runRexIntegrationAgy(_ string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	gate, bin := os.Getenv("FIXTURE_DASHBOARD_GATE"), os.Getenv("AGENTA_BIN")
	if err := waitRexDashboardWorkerState(ctx, gate, rexFixtureRunWorker); err != nil {
		return err
	}
	data, err := exec.CommandContext(ctx, bin, "call", "receive").Output()
	if err != nil {
		return err
	}
	var assignment rexIntegrationMessage
	if err := json.Unmarshal(data, &assignment); err != nil || len(assignment.Events) != 1 {
		return fmt.Errorf("expected one agy assignment: %s", data)
	}
	if err := readRexIntegrationPlan(ctx, bin, assignment.Events[0].PlanRef); err != nil {
		return err
	}
	if err := waitRexDashboardWorkerState(ctx, gate, rexFixtureFinishWorker); err != nil {
		return err
	}
	return waitForWorkerExit(ctx, gate, func() error {
		return exec.CommandContext(ctx, bin, "call", "complete", fmt.Sprintf(`{"summary":%q}`, rexIntegrationResult)).Run()
	})
}

func runRexIntegrationCodex(workspace string) error {
	current, err := os.Getwd()
	if err != nil {
		return err
	}
	current, err = filepath.EvalSymlinks(current)
	if err != nil || current != workspace {
		return fmt.Errorf("fake Codex was launched outside the fixture workspace")
	}
	args := os.Args[1:]
	sandbox := slices.Index(args, "--sandbox")
	if sandbox < 0 || sandbox+1 >= len(args) || args[sandbox+1] != "read-only" {
		return fmt.Errorf("fake Codex requires read-only sandbox arguments")
	}
	hasRole := os.Getenv("FIXTURE_ROLE") == rexIntegrationRole
	prompt := os.Args[len(os.Args)-1]
	if !strings.HasPrefix(prompt, "Review Fixture Plan\nAgenta delivery ") {
		return fmt.Errorf("fake Codex did not receive an Agenta delivery prompt")
	}
	bin := os.Getenv("AGENTA_BIN")
	if !filepath.IsAbs(bin) || os.Getenv("AGENTA_TOKEN") == "" || os.Getenv("AGENTA_HOME") == "" {
		return fmt.Errorf("worker environment is missing the Agenta executable, token or home")
	}
	if !strings.HasPrefix(os.Getenv("REX_BLOCK"), "block:") {
		return fmt.Errorf("fake Codex was launched outside a Rex block")
	}
	if os.Getenv("FIXTURE_SHELL_WRAPPED") != "1" {
		return fmt.Errorf("Agenta bypassed the fixture's codex shell function")
	}
	if os.Getenv("HOME") != filepath.Join(filepath.Dir(workspace), "user") {
		return fmt.Errorf("fixture codex did not inherit its isolated HOME")
	}
	if os.Getenv("FIXTURE_SHELL_READY") != "1" || os.Getenv("FIXTURE_LOGIN_READY") != "1" {
		return fmt.Errorf("fixture codex did not inherit the interactive login shell environment")
	}
	if os.Getenv("FIXTURE_SHELL_STARTS") != "1" {
		return fmt.Errorf("fixture codex should run after a single shell initialization")
	}
	expected, err := native.Command("codex", bin, prompt, "read")
	if err != nil {
		return fmt.Errorf("prepare expected provider arguments: %w", err)
	}
	trust, err := native.TrustArgs("codex", current)
	if err != nil {
		return fmt.Errorf("prepare expected codex trust arguments: %w", err)
	}
	if sep := slices.Index(expected, "--"); sep >= 0 && len(trust) > 0 {
		expected = slices.Insert(expected, sep, trust...)
	}
	if hasRole {
		for _, arg := range args {
			if strings.Contains(arg, rexIntegrationRoleText) {
				return fmt.Errorf("role instructions exposed in provider arguments")
			}
		}
		expected = slices.Insert(expected, 1, "--model", rexIntegrationOverride, "-c", `model_reasoning_effort="high"`)
	}
	if !slices.Equal(args, expected[1:]) {
		return fmt.Errorf("shell changed provider argument boundaries")
	}
	for _, arg := range args {
		if strings.Contains(arg, os.Getenv("AGENTA_TOKEN")) {
			return fmt.Errorf("worker token exposed in provider arguments")
		}
	}

	gate := os.Getenv("FIXTURE_DASHBOARD_GATE")
	timeout := 15 * time.Second
	if gate != "" {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := exec.CommandContext(ctx, "node", "--version").Run(); err != nil {
		return fmt.Errorf("run hook runtime in login shell: %w", err)
	}
	hook := func(name, field, text string) error {
		req, err := json.Marshal(map[string]string{
			"hook_event_name": name, "session_id": "agenta-integration-fake-codex",
			"turn_id": "fixture-turn", field: text,
		})
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, bin, "hook", "codex")
		cmd.Stdin = bytes.NewReader(req)
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("send %s hook: %w", name, err)
		}
		return nil
	}

	if gate != "" {
		if err := waitRexDashboardWorkerState(ctx, gate, rexFixtureRunWorker); err != nil {
			return err
		}
	}
	if err := hook("UserPromptSubmit", "prompt", prompt); err != nil {
		return err
	}
	endpoint := os.Getenv("AGENTA_MCP_URL")
	if endpoint == "" || !strings.Contains(strings.Join(os.Args, " "), endpoint) {
		return fmt.Errorf("worker did not get its managed HTTP endpoint")
	}
	if u, err := url.Parse(endpoint); err != nil || u.Port() != os.Getenv("AGENTA_MCP_PORT") {
		return fmt.Errorf("worker cannot restart the daemon on its managed port")
	}
	session, err := (mcpTestConfig{endpoint, os.Getenv("AGENTA_TOKEN")}).connect(ctx)
	if err != nil {
		return fmt.Errorf("connect worker: %w", err)
	}
	defer func() { _ = session.Close() }()
	result, err := session.CallTool(ctx, &protocol.CallToolParams{
		Name: "agenta", Meta: protocol.Meta{"threadId": "untrusted-worker-thread"},
		Arguments: json.RawMessage(`{"method":"receive"}`),
	})
	if err != nil || result.IsError || len(result.Content) != 1 {
		return fmt.Errorf("receive worker assignment through HTTP: %v", err)
	}
	out := []byte(result.Content[0].(*protocol.TextContent).Text)
	var assignment rexIntegrationMessage
	if err := json.Unmarshal(out, &assignment); err != nil {
		return fmt.Errorf("decode worker assignment: %w", err)
	}
	if len(assignment.Events) != 1 || assignment.Events[0].Type != "task.assign" || assignment.Events[0].Text != rexIntegrationAssignment {
		return fmt.Errorf("fake Codex received an unexpected worker assignment")
	}
	event := assignment.Events[0]
	if hasRole && (event.Role != rexIntegrationRole || strings.TrimSpace(event.RoleInstructions) != rexIntegrationRoleText) {
		return fmt.Errorf("worker assignment did not contain the configured role and instructions")
	}
	ref := assignment.Events[0].PlanRef
	if ref == "" {
		return fmt.Errorf("worker assignment is missing the shared plan reference")
	}
	if err := readRexIntegrationPlan(ctx, bin, ref); err != nil {
		return err
	}
	if gate != "" {
		if err := waitRexDashboardWorkerState(ctx, gate, rexFixtureFinishWorker); err != nil {
			return err
		}
	}
	return waitForWorkerExit(ctx, gate, func() error {
		return hook("Stop", "last_assistant_message", rexIntegrationResult)
	})
}

func waitForWorkerExit(ctx context.Context, gate string, finish func() error) error {
	if gate != "" {
		if err := os.WriteFile(gate+".pid", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			return err
		}
	}
	if err := finish(); err != nil {
		return err
	}
	if gate != "" {
		// A real interactive CLI stays at its prompt after reporting a result.
		<-ctx.Done()
		return fmt.Errorf("worker did not exit after completion")
	}
	return nil
}

func readRexIntegrationPlan(ctx context.Context, bin, ref string) error {
	params, err := json.Marshal(map[string]string{"ref": ref, "view": "full"})
	if err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, bin, "call", "read", string(params)).Output()
	if err != nil {
		return fmt.Errorf("read the shared plan: %w", err)
	}
	var plan struct{ Text string }
	if err := json.Unmarshal(out, &plan); err != nil {
		return fmt.Errorf("decode the shared plan: %w", err)
	}
	if plan.Text != rexIntegrationPlan {
		return fmt.Errorf("fake Codex received an unexpected shared plan: %q", plan.Text)
	}
	return nil
}

func TestRexDelegationEndToEnd(t *testing.T) {
	testRexDelegationEndToEnd(t, installedRexForIntegration(t), "/bin/bash", delegationScenario{})
}

func TestRexAgyAutoExitEndToEnd(t *testing.T) {
	testRexDelegationEndToEnd(t, installedRexForIntegration(t), "/bin/bash", delegationScenario{agy: true})
}

func TestRexDashboardAutoRefreshEndToEnd(t *testing.T) {
	testRexDelegationEndToEnd(t, installedRexForIntegration(t), "/bin/bash", delegationScenario{watchPicker: true})
}

func TestRexFishFunctionDelegationEndToEnd(t *testing.T) {
	testRexFishFunctionDelegationEndToEnd(t, false)
}

func TestRexFishFunctionRoleDelegationEndToEnd(t *testing.T) {
	testRexFishFunctionDelegationEndToEnd(t, true)
}

func testRexFishFunctionDelegationEndToEnd(t *testing.T, hasRole bool) {
	t.Helper()
	rexBin := installedRexForIntegration(t)
	fish, err := exec.LookPath("fish")
	if err != nil || !filepath.IsAbs(fish) {
		t.Skipf("the isolated Fish fixture requires fish: %v", err)
	}
	testRexDelegationEndToEnd(t, rexBin, fish, delegationScenario{role: hasRole})
}

func installedRexForIntegration(t *testing.T) string {
	t.Helper()
	if os.Getenv("AGENTA_REX_INTEGRATION") != "1" {
		t.Skip("set AGENTA_REX_INTEGRATION=1 to run against a local Rex server")
	}
	rexBin, err := exec.LookPath("rex")
	if err != nil || !filepath.IsAbs(rexBin) {
		t.Fatalf("resolve real Rex CLI: %q, %v", rexBin, err)
	}
	return rexBin
}

func TestRexFixtureDelegationEndToEnd(t *testing.T) {
	testRexDelegationEndToEnd(t, "", "/bin/bash", delegationScenario{})
}

func TestRexFixtureRoleDelegationEndToEnd(t *testing.T) {
	testRexDelegationEndToEnd(t, "", "/bin/bash", delegationScenario{role: true})
}

func TestRexFixtureReviewEndToEnd(t *testing.T) {
	testRexDelegationEndToEnd(t, "", "/bin/bash", delegationScenario{role: true, review: true})
}

type delegationScenario struct {
	agy          bool
	role, review bool
	watchPicker  bool
}

func testRexDelegationEndToEnd(t *testing.T, rexBin, shell string, scenario delegationScenario) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)

	temp, err := os.MkdirTemp("/tmp", "agenta-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	root, err := filepath.EvalSymlinks(temp)
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(root, "data")
	config := filepath.Join(root, "config")
	home := filepath.Join(data, "agenta")
	workspace := filepath.Join(root, "workspace with 'quotes'")
	fakeBin := filepath.Join(root, "bin")
	userHome := filepath.Join(root, "user")
	for _, dir := range []string{filepath.Join(config, "agenta"), workspace, fakeBin, userHome} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(root, "agenta")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build agenta executable: %v\n%s", err, out)
	}
	anchor := rexFixtureAnchor
	simulated := rexBin == ""
	// Give the service a codex executable for the real fixture. The shell
	// function wraps the same stub so neither path invokes an installed CLI.
	serviceBin := fakeBin
	if err := os.Symlink(binary, filepath.Join(fakeBin, "node")); err != nil {
		t.Fatal(err)
	}
	writeRexFixtureShell(t, shell, userHome, config)
	if simulated {
		// Only the simulated user's shell can find Codex and its hook runtime.
		serviceBin = root
		rexBin = filepath.Join(fakeBin, "rex")
		copyRexIntegrationExecutable(t, rexBin)
	}
	gitBin, err := exec.LookPath("git")
	if err != nil || !filepath.IsAbs(gitBin) {
		t.Fatalf("resolve Git CLI: %q, %v", gitBin, err)
	}
	if err := os.Symlink(gitBin, filepath.Join(serviceBin, "git")); err != nil {
		t.Fatal(err)
	}
	copyRexIntegrationExecutable(t, filepath.Join(fakeBin, "codex"))
	if scenario.agy {
		copyRexIntegrationExecutable(t, filepath.Join(fakeBin, "agy"))
	}
	if err := os.WriteFile(filepath.Join(fakeBin, rexIntegrationMarker), []byte(workspace), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + serviceBin,
		"HOME=" + userHome,
		"USER=" + os.Getenv("USER"),
		"XDG_DATA_HOME=" + data,
		"XDG_CONFIG_HOME=" + config,
		"AGENTA_SESSION=fixture-root",
		"AGENTA_MCP_PORT=0",
		"GORACE=atexit_sleep_ms=0",
		"FIXTURE_BIN=" + fakeBin,
		"FIXTURE_SHELL=" + shell,
	}
	if scenario.role {
		writeRexFixtureRole(t, workspace)
		env = append(env, "FIXTURE_ROLE="+rexIntegrationRole)
	}
	logpath := filepath.Join(root, "serve.log")
	errorLogs := []string{logpath, filepath.Join(fakeBin, "codex-error.log"), filepath.Join(fakeBin, "rex-error.log")}
	if !simulated {
		rexLog := filepath.Join(root, "rex-server.log")
		socket := filepath.Join(root, "rex.sock")
		startIsolatedRexServer(t, ctx, rexBin, root, socket, rexLog, env)
		env = append(env, "FIXTURE_REX_BIN="+rexBin, "FIXTURE_REX_SOCKET="+socket,
			"FIXTURE_DASHBOARD_GATE="+filepath.Join(root, rexFixtureDashboardGate))
		rexBin = filepath.Join(fakeBin, rexIsolatedClient)
		copyRexIntegrationExecutable(t, rexBin)
		errorLogs = append(errorLogs, rexLog)
		sessionLabel := "Agenta e2e " + filepath.Base(root)
		anchor = createRexIntegrationAnchor(t, ctx, rexBin, env, sessionLabel, workspace)
	}
	cfg, err := toml.Marshal(map[string]string{"rex_bin": rexBin})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "agenta", "config.toml"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	serve := exec.CommandContext(ctx, binary, "serve")
	serve.Dir, serve.Env = workspace, env
	startRexIntegrationProcess(t, ctx, serve, "Agenta", logpath, filepath.Join(home, "bus.sock"))

	call := func(method, params string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, "call", method, params)
		cmd.Dir = workspace
		cmd.Env = append(env, "REX_BLOCK="+anchor)
		out, err := cmd.Output()
		if err != nil {
			stderr := ""
			if exit, ok := err.(*exec.ExitError); ok {
				stderr = string(exit.Stderr)
			}
			t.Fatalf("call %s: %v\n%s%s", method, err, stderr, rexIntegrationLogs(errorLogs...))
		}
		return out
	}
	var draft, plan map[string]any
	if err := json.Unmarshal(call("plan.prepare", "{}"), &draft); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(draft["plan_file"].(string), []byte(rexIntegrationPlan), 0600); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(call("plan.create", fmt.Sprintf(`{"draft_id":%q}`, draft["draft_id"])), &plan); err != nil {
		t.Fatal(err)
	}
	delegate := map[string]any{
		"agent": "codex", "title": "Review Fixture Plan", "team_title": "Fixture Design", "session_title": "Fixture Parent", "task": rexIntegrationAssignment, "mode": "read", "plan_ref": plan["plan_ref"],
	}
	if scenario.review {
		delegate["review"] = true
	}
	if scenario.agy {
		delegate["agent"] = "agy"
	}
	if scenario.role {
		// The named CLI session registers the Rex anchor, and MCP setup
		// uses the same session name for desktop calls without a thread ID.
		call("read", `{"ref":"self"}`)
		call = rexFixtureMCPCall(t, ctx, binary, workspace, env)
		checkRexFixtureRole(t, call)
		delete(delegate, "agent")
		delete(delegate, "mode")
		delegate["role"] = rexIntegrationRole
		delegate["model"] = rexIntegrationOverride
	}
	params, err := json.Marshal(delegate)
	if err != nil {
		t.Fatal(err)
	}
	var assignment struct {
		Agent, Task, Status string
		PlanRef             string `json:"plan_ref"`
	}
	if err := json.Unmarshal(call("delegate", string(params)), &assignment); err != nil {
		t.Fatal(err)
	}
	if assignment.Status != "queued" || assignment.Agent == "" || assignment.Task == "" || assignment.PlanRef == "" {
		t.Fatalf("invalid worker assignment: %+v", assignment)
	}
	var self struct{ Team string }
	if err := json.Unmarshal(call("read", `{"ref":"self"}`), &self); err != nil {
		t.Fatal(err)
	}
	if self.Team == "" {
		t.Fatal("Agenta did not return the team ID")
	}
	planFile := filepath.Join(home, "plans", self.Team, assignment.PlanRef, "v1", "plan.md")
	if body, err := os.ReadFile(planFile); err != nil || string(body) != rexIntegrationPlan {
		t.Fatalf("unexpected shared plan at %s: %q, %v", planFile, body, err)
	}
	if !simulated {
		checkLiveRexDashboard(t, ctx, rexBin, binary, workspace, env, self.Team, assignment.Agent,
			filepath.Join(root, rexFixtureDashboardGate), scenario.watchPicker)
	}
	var results rexIntegrationMessage
	if err := json.Unmarshal(call("receive", `{"wait_ms":20000}`), &results); err != nil {
		t.Fatal(err)
	}
	if len(results.Events) != 1 {
		t.Fatalf("expected one result, got %+v%s", results, rexIntegrationLogs(errorLogs...))
	}
	result := results.Events[0]
	if result.Type != "task.result" || result.Text != rexIntegrationResult || result.Task != assignment.Task || result.Ref == "" {
		t.Fatalf("unexpected result %+v%s", result, rexIntegrationLogs(errorLogs...))
	}
	if scenario.review {
		pending := dashboardFixtureStatus(t, ctx, binary, workspace, env, self.Team)
		if result.TaskState != "review" || pending.Team.Done != 0 || len(pending.Tasks) != 1 ||
			pending.Tasks[0].ID != result.Task || pending.Tasks[0].State != "review" {
			t.Fatalf("result did not wait for acceptance: %+v, dashboard: %+v", result, pending)
		}
		var full struct{ Task, From, Text string }
		if err := json.Unmarshal(call("read", fmt.Sprintf(`{"ref":%q,"view":"full"}`, result.Ref)), &full); err != nil {
			t.Fatal(err)
		}
		if full.Task != result.Task || full.From != assignment.Agent || full.Text != rexIntegrationResult {
			t.Fatalf("unexpected result under review: %+v", full)
		}
		var accepted struct{ Task, State, Ref string }
		if err := json.Unmarshal(call("accept", fmt.Sprintf(`{"task":%q}`, result.Task)), &accepted); err != nil {
			t.Fatal(err)
		}
		if accepted.Task != result.Task || accepted.State != "done" || accepted.Ref != result.Ref {
			t.Fatalf("accept did not finalize the reviewed result: %+v", accepted)
		}
	}
	status := dashboardFixtureStatus(t, ctx, binary, workspace, env, self.Team)
	if status.Team.DisplayTitle() != "Fixture Design" || status.Team.Title != "Fixture Parent" || status.Team.MainSession != "fixture-root" {
		t.Fatalf("dashboard lost the creating session: %+v", status.Team)
	}
	if status.Team.ID != self.Team || status.Team.Total != 1 || status.Team.Done != 1 ||
		len(status.Tasks) != 1 || status.Tasks[0].ID != assignment.Task ||
		status.Tasks[0].State != "done" || status.Tasks[0].Worker != assignment.Agent {
		t.Fatalf("unexpected team status after completion: %+v", status)
	}
	if len(status.Workers) != 1 || status.Workers[0].ID != assignment.Agent ||
		status.Workers[0].Completed != 1 || status.Workers[0].Active != "" {
		t.Fatalf("unexpected worker status after completion: %+v", status.Workers)
	}
	if !slices.ContainsFunc(status.Events, func(event board.Event) bool {
		return event.Kind == "task.done" && event.Task == assignment.Task && event.Worker == assignment.Agent
	}) {
		t.Fatalf("task completion missing from dashboard events: %+v", status.Events)
	}
	if simulated {
		waitRexDashboard(t, ctx, "automatic fixture dashboard", func(ctx context.Context) (bool, error) {
			data, err := os.ReadFile(filepath.Join(root, rexFixtureDashboardMarker))
			return string(data) == self.Team, err
		})
	} else {
		data, err := os.ReadFile(filepath.Join(root, rexFixtureDashboardGate+".pid"))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(data))
		if err != nil || pid <= 0 {
			t.Fatalf("invalid fixture pid %q", data)
		}
		waitRexDashboard(t, ctx, "automatic worker exit with parent pane intact", func(ctx context.Context) (bool, error) {
			var view dashboardRexView
			if err := rexIntegrationAPI(ctx, rexBin, env, "session.view", map[string]string{"session_id": status.Team.Session}, &view); err != nil {
				return false, err
			}
			parent := false
			for _, window := range view.Windows {
				for _, layer := range window.Layers {
					for _, block := range layer.Blocks {
						if block.ID == status.Workers[0].Block {
							return false, fmt.Errorf("worker pane still open")
						}
						parent = parent || block.ID == anchor
					}
				}
			}
			return parent && syscall.Kill(pid, 0) == syscall.ESRCH, nil
		})
		if scenario.agy {
			waitRexDashboard(t, ctx, "Antigravity worker settings cleanup", func(context.Context) (bool, error) {
				files, err := filepath.Glob(filepath.Join(home, ".agy-settings-*.json"))
				return len(files) == 0, err
			})
		}
	}
}

func dashboardFixtureStatus(t *testing.T, ctx context.Context, binary, workspace string, env []string, team string) board.Snapshot {
	t.Helper()
	cmd := exec.CommandContext(ctx, binary, "status", "--team", team, "--json")
	cmd.Dir, cmd.Env = workspace, env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("read dashboard status: %v\n%s", err, out)
	}
	var snapshot board.Snapshot
	if err := json.Unmarshal(out, &snapshot); err != nil {
		t.Fatalf("decode dashboard status: %v\n%s", err, out)
	}
	return snapshot
}

func writeRexFixtureRole(t *testing.T, workspace string) {
	t.Helper()
	dir := filepath.Join(workspace, ".agenta")
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o700); err != nil {
		t.Fatal(err)
	}
	catalog := fmt.Sprintf(`[workers.dev]
agent = "codex"
model = %q
effort = "high"

[roles.%s]
workers = ["dev"]
mode = "read"
instructions = "roles/backend.md"
`, rexIntegrationModel, rexIntegrationRole)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(catalog), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "backend.md"), []byte(rexIntegrationRoleText+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func rexFixtureMCPCall(t *testing.T, ctx context.Context, binary, workspace string, env []string) func(string, string) []byte {
	t.Helper()
	setup := exec.CommandContext(ctx, binary, "setup", "claude")
	setup.Dir, setup.Env = workspace, env
	cfg := testMCPSetup(t, setup, t.TempDir())
	session := testMCPConnect(t, ctx, cfg)
	return func(method, params string) []byte {
		t.Helper()
		result, err := session.CallTool(ctx, &protocol.CallToolParams{
			Name: "agenta",
			Arguments: map[string]any{
				"workspace": workspace,
				"method":    method,
				"params":    json.RawMessage(params),
			},
		})
		if err != nil {
			t.Fatalf("MCP call %s: %v", method, err)
		}
		if len(result.Content) != 1 {
			t.Fatalf("MCP call %s returned %d content entries", method, len(result.Content))
		}
		content, ok := result.Content[0].(*protocol.TextContent)
		if !ok {
			t.Fatalf("MCP call %s returned content type %T", method, result.Content[0])
		}
		if result.IsError {
			t.Fatalf("MCP call %s: %s", method, content.Text)
		}
		return []byte(content.Text)
	}
}

func checkRexFixtureRole(t *testing.T, call func(string, string) []byte) {
	t.Helper()
	var roles struct {
		Roles []struct {
			Name, Mode string
			Workers    []string
		}
	}
	if err := json.Unmarshal(call("roles.list", "{}"), &roles); err != nil {
		t.Fatal(err)
	}
	if len(roles.Roles) != 1 || roles.Roles[0].Name != rexIntegrationRole || roles.Roles[0].Mode != "read" || !slices.Equal(roles.Roles[0].Workers, []string{"dev"}) {
		t.Fatalf("unexpected discovered roles: %+v", roles)
	}
	var workers struct {
		Workers []struct{ Name, Agent, Model, Effort string }
	}
	if err := json.Unmarshal(call("workers.list", "{}"), &workers); err != nil {
		t.Fatal(err)
	}
	if len(workers.Workers) != 1 || workers.Workers[0].Name != "dev" || workers.Workers[0].Agent != "codex" ||
		workers.Workers[0].Model != rexIntegrationModel || workers.Workers[0].Effort != "high" {
		t.Fatalf("unexpected discovered workers: %+v", workers)
	}
}

func copyRexIntegrationExecutable(t *testing.T, destination string) {
	t.Helper()
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := io.Copy(out, in)
	closeErr := out.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("copy the fixture executable to %q: %v, %v", destination, writeErr, closeErr)
	}
}

func createRexIntegrationAnchor(t *testing.T, ctx context.Context, rexBin string, env []string, label, dir string) string {
	t.Helper()
	block := map[string]any{
		"flavor": "com.superlogical.terminal.shell",
		"options": map[string]any{
			"command": []string{"/bin/sleep", "90"}, "shell": "none", "cwd": dir,
			"exit": map[string]any{"on_completion": false},
		},
	}
	req := map[string]any{
		"label": label,
		"initial_windows": []map[string]any{
			{"layout": map[string]any{"block": block}},
		},
	}
	var session struct {
		ID      string `json:"session_id"`
		Windows []struct {
			Blocks []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := rexIntegrationAPI(ctx, rexBin, env, "session.create", req, &session); err != nil {
		t.Fatal(err)
	}
	if session.ID == "" {
		t.Fatal("Rex did not return the fixture session ID")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rexIntegrationAPI(ctx, rexBin, env, "session.destroy", map[string]string{"session_id": session.ID}, &struct{}{}); err != nil {
			t.Errorf("destroy fixture Rex session: %v", err)
		}
	})
	if len(session.Windows) != 1 || len(session.Windows[0].Blocks) != 1 {
		t.Fatalf("Rex did not return one fixture block: %+v", session)
	}
	return session.Windows[0].Blocks[0]
}

func rexIntegrationAPI(ctx context.Context, rexBin string, env []string, method string, params, result any) error {
	input, err := json.Marshal(params)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, rexBin, "--autostart=false", "api", "call", method, "-")
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("Rex %s: %w", method, err)
	}
	return json.Unmarshal(out, result)
}

func startRexIntegrationProcess(t *testing.T, ctx context.Context, cmd *exec.Cmd, name, logpath, socket string) {
	t.Helper()
	log, err := os.Create(logpath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-done:
			if err != nil {
				t.Logf("%s shutdown: %v", name, err)
			}
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			if err := <-done; err != nil {
				t.Logf("forced %s shutdown: %v", name, err)
			}
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			t.Fatalf("%s exited before startup: %v%s", name, err, rexIntegrationLogs(logpath))
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
		}
		conn, err := net.DialTimeout("unix", socket, 50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s did not listen on its fixture socket%s", name, rexIntegrationLogs(logpath))
}

func rexIntegrationLogs(paths ...string) string {
	var logs strings.Builder
	for _, path := range paths {
		if data, err := os.ReadFile(path); err == nil && len(data) != 0 {
			fmt.Fprintf(&logs, "\n%s:\n%s", filepath.Base(path), data)
		}
	}
	return logs.String()
}
