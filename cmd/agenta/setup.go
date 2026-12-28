package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tenfyzhong/agenta/internal/setup"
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
			_, err := fmt.Fprintln(out, "Usage: "+setupUsage+"\nInstall the Agenta plugin for detected or selected clients. The plugin contains the delegation skill and host lifecycle integration where needed.\nSupported clients: "+strings.Join(setup.Clients(), ", ")+".")
			return err
		default:
			names = append(names, arg)
		}
	}
	if os.Getenv("AGENTA_TOKEN") != "" {
		return errors.New("managed workers cannot configure host integrations")
	}
	files, err := setup.Configure(ctx, names, dry)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		DryRun  bool           `json:"dry_run"`
		Clients []setup.Result `json:"clients"`
	}{dry, files})
}
