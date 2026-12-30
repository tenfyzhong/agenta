package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/tenfyzhong/agenta/internal/transport"
)

const (
	daemonStatusMethod = "daemon.status"
	statusTimeLayout   = "2006-01-02 15:04:05 -07:00"
)

type daemonStatus struct {
	Running     bool   `json:"running"`
	PID         int    `json:"pid,omitempty"`
	Version     string `json:"version,omitempty"`
	Started     string `json:"started,omitempty"`
	IdleTimeout string `json:"idle_timeout,omitempty"`
}

func (p localPaths) status(ctx context.Context) (daemonStatus, error) {
	var state daemonStatus
	raw, err := transport.Call(ctx, p.socket, transport.Request{Method: daemonStatusMethod})
	if err == nil {
		err = json.Unmarshal(raw, &state)
	}
	return state, err
}

// The status command must work even without installed plugins. Never
// create directories or connect through the auto-start path.
func showDaemonStatus(ctx context.Context, home string, asJSON bool, out io.Writer) error {
	var state daemonStatus
	local, err := resolveLocalPathsWith(home, checkPrivateDirectory)
	if err == nil {
		state, err = local.status(ctx)
		if err != nil && !errors.Is(err, transport.ErrUnavailable) {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if asJSON {
		state.Started = formatDaemonStarted(state.Started, time.RFC3339Nano, time.Local)
		return json.NewEncoder(out).Encode(state)
	}
	if !state.Running {
		_, err = fmt.Fprintln(out, "Agenta daemon is not running.")
	} else {
		started := formatDaemonStarted(state.Started, statusTimeLayout, time.Local)
		_, err = fmt.Fprintf(out, "Agenta daemon is running (PID %d, version %s).\nStarted       %s\nIdle timeout  %s\n", state.PID, state.Version, started, state.IdleTimeout)
	}
	return err
}

func formatDaemonStarted(raw, layout string, loc *time.Location) string {
	if raw == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return raw
	}
	if loc == nil {
		loc = time.Local
	}
	return parsed.In(loc).Format(layout)
}
