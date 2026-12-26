package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

const (
	rexFixtureAnchor  = "block:fixture-anchor"
	rexFixtureSession = "session:fixture"
	rexFixtureWorker  = "block:fixture-worker"
)

// Implement the two Rex calls used to add a worker to the fixture window.
// Running the worker synchronously lets the fixture reap it on exit.
func runRexFixture(workspace string) error {
	args := os.Args[1:]
	if len(args) != 5 || !slices.Equal(args[:3], []string{"--autostart=false", "api", "call"}) || args[4] != "-" {
		return fmt.Errorf("unexpected Rex fixture arguments: %v", args)
	}
	switch args[3] {
	case "target.resolve":
		var req struct{ Kinds, Queries []string }
		if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
			return err
		}
		if !slices.Equal(req.Kinds, []string{"block"}) || !slices.Equal(req.Queries, []string{rexFixtureAnchor}) {
			return fmt.Errorf("unexpected Rex fixture target: %+v", req)
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"results": []map[string]any{{
				"status": "resolved",
				"target": map[string]string{"block_id": rexFixtureAnchor, "session_id": rexFixtureSession, "window_id": "window:fixture"},
			}},
		})
	case "session.new_split":
		return launchRexFixtureWorker(workspace)
	default:
		return fmt.Errorf("unexpected Rex fixture method: %s", args[3])
	}
}

func launchRexFixtureWorker(workspace string) error {
	var req struct {
		SessionID string `json:"session_id"`
		AnchorID  string `json:"anchor_id"`
		Layout    struct {
			Block struct {
				Flavor  string
				Options struct {
					Command            []string
					CWD, Shell         string
					Login, Interactive bool
				}
			}
		}
	}
	if err := json.NewDecoder(os.Stdin).Decode(&req); err != nil {
		return err
	}
	if req.SessionID != rexFixtureSession || req.AnchorID != rexFixtureAnchor {
		return fmt.Errorf("unexpected Rex fixture split target")
	}
	block := req.Layout.Block
	opts := block.Options
	if block.Flavor != "com.superlogical.terminal.shell" || opts.CWD != workspace || len(opts.Command) == 0 {
		return fmt.Errorf("unexpected Rex fixture terminal configuration")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, opts.Command[0], opts.Command[1:]...)
	cmd.Dir = workspace
	// Model a GUI server whose hook tools and exported variables are only
	// available after the user's login and interactive startup files run.
	cmd.Env = append(os.Environ(), "PATH=/usr/bin:/bin", "REX_BLOCK="+rexFixtureWorker)
	if opts.Shell == "" && opts.Login && opts.Interactive {
		cmd.Env = append(cmd.Env, "PATH="+filepath.Dir(os.Args[0])+":/usr/bin:/bin", "FIXTURE_SHELL_READY=1")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("run Agenta fixture worker: %w\n%s", err, out)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string][]string{"block_ids": {rexFixtureWorker}})
}
