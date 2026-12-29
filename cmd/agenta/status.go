package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/tenfyzhong/agenta/internal/transport"
)

const daemonStatusMethod = "daemon.status"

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
		return json.NewEncoder(out).Encode(state)
	}
	if !state.Running {
		_, err = fmt.Fprintln(out, "Agenta daemon is not running.")
	} else {
		_, err = fmt.Fprintf(out, "Agenta daemon is running (PID %d, version %s).\nStarted       %s\nIdle timeout  %s\n", state.PID, state.Version, state.Started, state.IdleTimeout)
	}
	return err
}
