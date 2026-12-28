package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tenfyzhong/agenta/internal/paths"
	"github.com/tenfyzhong/agenta/internal/setup"
	"github.com/tenfyzhong/agenta/internal/transport"
)

const setupUsage = "agenta setup [--dry-run] [all|CLIENT ...]"

func runSetup(ctx context.Context, args []string, out io.Writer) error {
	var names []string
	dry := false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			dry = true
		case "-h", "--help":
			_, err := fmt.Fprintln(out, "Usage: "+setupUsage+"\nConfigure global MCP settings and root wake extensions for this user. Omit names to detect clients.\nSupported clients: "+strings.Join(setup.Clients(), ", ")+".")
			return err
		default:
			names = append(names, arg)
		}
	}
	if os.Getenv("AGENTA_TOKEN") != "" {
		return errors.New("managed workers cannot configure desktop MCP access")
	}
	q := transport.Request{Method: setupMethod, Root: namedSession()}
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
		URL     string         `json:"url,omitempty"`
		DryRun  bool           `json:"dry_run"`
		Clients []setup.Result `json:"clients"`
	}{endpoint, dry, files})
}
