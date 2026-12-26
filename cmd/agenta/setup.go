package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/tenfyzhong/agenta/internal/paths"
	"github.com/tenfyzhong/agenta/internal/setup"
)

func setupMCP(ctx context.Context, args []string, out io.Writer) error {
	var names []string
	dry := false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			dry = true
		case "-h", "--help":
			_, err := fmt.Fprintln(out, "Usage: agenta mcp setup [--dry-run] [all|CLIENT ...]\nConfigure user settings for this workspace. Omit names to detect clients.\nSupported clients: codex, claude, agy, opencode, pi, omp.")
			return err
		default:
			names = append(names, arg)
		}
	}
	q, err := controlRequest(configMethod)
	if err != nil {
		return err
	}
	var endpoint string
	files, err := setup.Configure(names, dry, func(previous string) (setup.Credential, error) {
		var c setup.Credential
		home, err := paths.DataDir()
		if err != nil {
			return c, err
		}
		local, err := resolveLocalPaths(home)
		if err != nil {
			return c, err
		}
		q.Params, err = json.Marshal(previous)
		if err != nil {
			return c, err
		}
		raw, err := local.call(ctx, q)
		if err != nil {
			return c, err
		}
		if json.Unmarshal(raw, &c) != nil {
			return c, errors.New("invalid response from the Agenta service")
		}
		if endpoint != "" && c.URL != endpoint {
			return c, errors.New("the Agenta endpoint changed during setup. Retry setup")
		}
		endpoint = c.URL
		return c, nil
	})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Workspace string         `json:"workspace"`
		URL       string         `json:"url,omitempty"`
		DryRun    bool           `json:"dry_run"`
		Clients   []setup.Result `json:"clients"`
	}{q.Directory, endpoint, dry, files})
}
