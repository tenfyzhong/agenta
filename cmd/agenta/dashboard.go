package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"text/tabwriter"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/rex"
	"github.com/tenfyzhong/agenta/internal/board"
	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/dashboard"
	"github.com/tenfyzhong/agenta/internal/paths"
	"github.com/tenfyzhong/agenta/internal/transport"
)

const (
	dashboardList      = "dashboard.list"
	dashboardWatchList = "dashboard.watch_list"
	dashboardSnapshot  = "dashboard.snapshot"
	dashboardWatch     = "dashboard.watch"
	dashboardMessage   = "dashboard.message"
	dashboardChat      = "dashboard.chat"
	dashboardAction    = "dashboard.action"
)

var errWorkerDashboard = errors.New("managed workers cannot access the local dashboard")
var errDashboardUnavailable = errors.New("Agenta daemon is not running. Open agenta dashboard to start it")
var errUnknownDashboardOperation = errors.New("unknown dashboard operation")

type dashboardListing struct {
	Teams   []board.Summary `json:"teams"`
	Version int64           `json:"version"`
}

type dashboardQuery struct {
	TaskID  string `json:"task_id,omitempty"`
	Team    string `json:"team"`
	Version int64  `json:"version"`
	Ref     string `json:"ref,omitempty"`
	Before  string `json:"before,omitempty"`
	After   string `json:"after,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// Only the private owner socket routes here. Viewing never creates a team
// or consumes its inbox.
func dashboardRequest(ctx context.Context, b *bus.Broker, q transport.Request) (any, error) {
	if q.Token != "" {
		return nil, errWorkerDashboard
	}
	switch q.Method {
	case dashboardList:
		teams, err := b.ListDashboard(ctx)
		if teams == nil {
			teams = []board.Summary{}
		}
		return transport.SnapshotResult{Value: teams}, err
	case dashboardSnapshot, dashboardWatch, dashboardWatchList:
		var p dashboardQuery
		if err := json.Unmarshal(q.Params, &p); err != nil {
			return nil, err
		}
		if q.Method == dashboardWatchList {
			teams, version, err := b.WatchDashboardList(ctx, p.Version)
			return transport.SnapshotResult{Value: dashboardListing{Teams: teams, Version: version}}, err
		}
		var wait time.Duration
		if q.Method == dashboardWatch {
			wait = 25 * time.Second
		}
		snapshot, err := b.WatchDashboard(ctx, p.Team, p.TaskID, p.Version, wait)
		return transport.SnapshotResult{Value: snapshot}, err
	case dashboardMessage:
		var p dashboardQuery
		if err := json.Unmarshal(q.Params, &p); err != nil {
			return nil, err
		}
		body, err := b.ReadDashboardMessage(ctx, p.Team, p.Ref)
		return transport.SnapshotResult{Value: struct {
			Body string `json:"body"`
		}{Body: body}}, err
	case dashboardChat:
		var p dashboardQuery
		if err := json.Unmarshal(q.Params, &p); err != nil {
			return nil, err
		}
		page, err := b.ReadDashboardChatPage(ctx, p.Team, p.TaskID, p.Before, p.After, p.Limit)
		return transport.SnapshotResult{Value: page}, err
	case dashboardAction:
		var p board.Action
		if err := json.Unmarshal(q.Params, &p); err != nil {
			return nil, err
		}
		return b.DashboardAction(ctx, p)
	default:
		return nil, errUnknownDashboardOperation
	}
}

type dashboardClient struct {
	socket string
	home   string
}

// A viewer reconnects to an existing service, never restarting a stopped bus.
func (c dashboardClient) read(ctx context.Context, method string, query dashboardQuery, result any) error {
	params, err := json.Marshal(query)
	if err != nil {
		return err
	}
	raw, err := transport.CallSnapshot(ctx, c.socket, transport.Request{Method: method, Params: params})
	if errors.Is(err, transport.ErrUnavailable) {
		return errDashboardUnavailable
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, result)
}

func (c dashboardClient) List(ctx context.Context) ([]board.Summary, error) {
	var teams []board.Summary
	err := c.read(ctx, dashboardList, dashboardQuery{}, &teams)
	return teams, err
}

func (c dashboardClient) WatchList(ctx context.Context, version int64) ([]board.Summary, int64, error) {
	var list dashboardListing
	err := c.read(ctx, dashboardWatchList, dashboardQuery{Version: version}, &list)
	if err != nil && err.Error() == errUnknownDashboardOperation.Error() {
		// Older services only support one-shot reads. Keep polling until upgraded.
		teams, err := c.List(ctx)
		return teams, -1, err
	}
	return list.Teams, list.Version, err
}

func (c dashboardClient) Watch(ctx context.Context, team, task string, version int64) (board.Snapshot, error) {
	var snap board.Snapshot
	method := dashboardWatch
	if version < 0 {
		method = dashboardSnapshot
		version = 0
	}
	err := c.read(ctx, method, dashboardQuery{Team: team, TaskID: task, Version: version}, &snap)
	return snap, err
}

func (c dashboardClient) ChatPage(ctx context.Context, team, task, before, after string, limit int) (board.ChatPage, error) {
	var page board.ChatPage
	err := c.read(ctx, dashboardChat, dashboardQuery{Team: team, TaskID: task, Before: before, After: after, Limit: limit}, &page)
	return page, err
}

func (c dashboardClient) Act(ctx context.Context, action board.Action) (board.ActionResult, error) {
	var result board.ActionResult
	params, err := json.Marshal(action)
	if err != nil {
		return result, err
	}
	raw, err := transport.Call(ctx, c.socket, transport.Request{Method: dashboardAction, Params: params})
	if errors.Is(err, transport.ErrUnavailable) {
		return result, errDashboardUnavailable
	}
	if err != nil {
		return result, err
	}
	err = json.Unmarshal(raw, &result)
	return result, err
}

func (dashboardClient) Focus(ctx context.Context, session, block string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return rex.Focus(ctx, session, block)
}

func (dashboardClient) Terminals(ctx context.Context, session string, blocks []string) (map[string]string, error) {
	return rex.Terminals(ctx, session, blocks)
}

func (c dashboardClient) OpenPlan(path, digest string) (*exec.Cmd, func(), error) {
	return prepareReadOnlyPlanCommand(c.home, path, digest)
}

// Prefer an exact parent pane, then its session, then the workspace. A tie
// at a stronger level must never be broken by a weaker hint.
func currentDashboard(teams []board.Summary, block, session, dir string, activeOnly bool) string {
	for _, match := range []func(board.Summary) bool{
		func(s board.Summary) bool { return session != "" && block != "" && s.Origin == block },
		func(s board.Summary) bool { return session != "" && s.Session == session },
		func(s board.Summary) bool { return dir != "" && s.Directory == dir },
	} {
		found := ""
		for _, s := range teams {
			if (!activeOnly || s.Active()) && match(s) {
				if found != "" {
					return ""
				}
				found = s.ID
			}
		}
		if found != "" {
			return found
		}
	}
	return ""
}

type dashboardOptions struct {
	team        string
	all, asJSON bool
}

func parseDashboardArgs(args []string) (dashboardOptions, error) {
	var opts dashboardOptions
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&opts.all, "all", false, "list current and past teams")
	flags.StringVar(&opts.team, "team", "", "team ID")
	if args[0] == "status" {
		flags.BoolVar(&opts.asJSON, "json", false, "machine-readable output")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return opts, err
	}
	if flags.NArg() != 0 || (opts.team != "" && opts.all) {
		return opts, errors.New("choose either --all or --team ID")
	}
	return opts, nil
}

func runDashboard(ctx context.Context, args []string, out io.Writer) error {
	// Rex starts __dashboard inside a worker launch. It must never replace
	// the daemon that is still recording the worker's pane.
	interactive := args[0] != "status"
	manual := args[0] == "dashboard"
	opts, err := parseDashboardArgs(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, err = io.WriteString(out, usage)
		}
		return err
	}
	if os.Getenv("AGENTA_TOKEN") != "" {
		return errWorkerDashboard
	}
	home, err := paths.DataDir()
	if err != nil {
		return err
	}
	if !interactive && !opts.all && opts.team == "" {
		return showDaemonStatus(ctx, home, opts.asJSON, out)
	}
	check := checkPrivateDirectory
	if manual {
		check = privateDirectory
	}
	local, err := resolveLocalPathsWith(home, check)
	if errors.Is(err, os.ErrNotExist) {
		return errDashboardUnavailable
	}
	if err != nil {
		return err
	}
	if manual {
		if err := local.ensureDaemon(ctx, true, local.start); err != nil {
			return err
		}
	}
	c := dashboardClient{socket: local.socket, home: home}
	teams, err := c.List(ctx)
	if err != nil {
		return err
	}
	if opts.team != "" && !slices.ContainsFunc(teams, func(s board.Summary) bool { return s.ID == opts.team }) {
		return errors.New("unknown team. See agenta status --all")
	}
	if opts.team == "" && !opts.all {
		origin, err := readOrigin()
		if err != nil {
			return err
		}
		var session string
		if origin.anchor != "" {
			bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
			session, _ = rex.SessionForBlock(bounded, origin.anchor)
			cancel()
		}
		opts.team = currentDashboard(teams, origin.anchor, session, origin.directory, interactive)
	}
	if interactive {
		return dashboard.Run(ctx, c, opts.team, opts.all)
	}
	if opts.all {
		if opts.asJSON {
			return json.NewEncoder(out).Encode(teams)
		}
		if len(teams) == 0 {
			_, err = fmt.Fprintln(out, "No teams with tasks.")
			return err
		}
		for _, s := range teams {
			if err := printSummary(out, s); err != nil {
				return err
			}
		}
		return nil
	}
	if opts.team == "" {
		return errors.New("no unique team here. Use agenta status --all, then --team ID")
	}
	snap, err := c.Watch(ctx, opts.team, "", -1)
	if err != nil {
		return err
	}
	if opts.asJSON {
		return json.NewEncoder(out).Encode(snap)
	}
	return printSnapshot(out, snap)
}

func printSummary(out io.Writer, s board.Summary) error {
	return printStatusLine(out, s, false)
}

func printStatusLine(out io.Writer, s board.Summary, detailed bool) error {
	title := s.DisplayTitle()
	if detailed {
		title = "Team title  " + title
	}
	percent, n := s.Progress()
	progress := fmt.Sprintf("%d/%d (%d%%)", s.Done, n, percent)
	if n == 0 {
		progress = "Cancelled"
	}
	if main := dashboard.MainSessionLabel(s); main != "" {
		title += "  " + main
	}
	if detailed || s.HasDistinctSessionTitle() {
		title += "  Main session title  " + cmp.Or(s.Title, "—")
	}
	_, err := fmt.Fprintf(out, "%s  %s  %s  %d running  %d blocked  %d failed  %d cancelled\n", s.ID, dashboard.CleanText(title), progress, s.Running, s.Blocked, s.Failed, s.Cancelled)
	return err
}

func printSnapshot(out io.Writer, s board.Snapshot) error {
	if err := printStatusLine(out, s.Team, true); err != nil {
		return err
	}
	tab := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tab, "TASK\tSTATE\tWORKER\tTITLE\tREASON")
	for _, task := range s.Tasks {
		state := task.State
		if task.Hold {
			state += " (held)"
		}
		fmt.Fprintf(tab, "%s\t%s\t%s\t%s\t%s\n", task.ID, state, task.Worker, dashboard.CleanText(task.Title), dashboard.CleanText(task.Reason))
	}
	fmt.Fprintln(tab, "\nWORKER\tPROVIDER\tROLE\tACTIVITY\tTASK")
	for _, worker := range s.Workers {
		fmt.Fprintf(tab, "%s\t%s\t%s\t%s\t%s\n", worker.ID, worker.Provider, dashboard.CleanText(worker.Role), worker.Activity(), worker.Active)
	}
	return tab.Flush()
}
