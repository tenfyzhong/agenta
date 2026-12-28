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

const setupUsage = "agenta setup [--dry-run] [all|CLIENT ...|--remove-agy-hooks]"

func runSetup(ctx context.Context, args []string, out io.Writer) error {
	var names []string
	dry, remove := false, false
	for _, arg := range args {
		switch arg {
		case "--remove-agy-hooks":
			remove = true
		case "--dry-run":
			dry = true
		case "-h", "--help":
			_, err := fmt.Fprintln(out, "Usage: "+setupUsage+"\nConfigure global MCP settings, root wake extensions and scoped Antigravity worker hooks. Use --remove-agy-hooks to remove only the worker group. Omit names to detect clients.\nSupported clients: "+strings.Join(setup.Clients(), ", ")+".")
			return err
		default:
			names = append(names, arg)
		}
	}
	if os.Getenv("AGENTA_TOKEN") != "" {
		return errors.New("managed workers cannot configure desktop MCP access")
	}
	if remove {
		if len(names) != 0 {
			return errors.New("use --remove-agy-hooks without client names")
		}
		result, err := setup.RemoveWorkerHooks(dry)
		if err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(result)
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
