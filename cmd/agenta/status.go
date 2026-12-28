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

// The status command must work even if setup has never been run. Never
// create directories or connect through the auto-start path.
func showDaemonStatus(ctx context.Context, home string, asJSON bool, out io.Writer) error {
	var state daemonStatus
	local, err := resolveLocalPathsWith(home, checkPrivateDirectory)
	if err == nil {
		raw, callErr := transport.Call(ctx, local.socket, transport.Request{Method: daemonStatusMethod})
		if callErr == nil {
			if err := json.Unmarshal(raw, &state); err != nil {
				return err
			}
		} else if !errors.Is(callErr, transport.ErrUnavailable) {
			return callErr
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
