package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tenfyzhong/agenta/internal/setup"
)

const setupUsage = "agenta setup [--dry-run] [all|CLIENT ...]"
const uninstallUsage = "agenta uninstall [--dry-run] [all|CLIENT ...]"

func runSetup(ctx context.Context, command string, args []string, out io.Writer) error {
	remove := command == "uninstall"
	var names []string
	dry := false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			dry = true
		case "-h", "--help":
			usage, description := setupUsage, "Install the delegation Skill, extensions and lifecycle hooks for detected or selected clients."
			if remove {
				usage, description = uninstallUsage, "Remove Agenta plugins. Omit client names to clean up shared plugin files as well. Keeps the CLI, configuration and task data."
			}
			_, err := fmt.Fprintf(out, "Usage: %s\n%s\nSupported clients: %s\n", usage, description, strings.Join(setup.Clients(), ", "))
			return err
		default:
			names = append(names, arg)
		}
	}
	if os.Getenv("AGENTA_TOKEN") != "" {
		return errors.New("managed workers cannot configure host integrations")
	}
	if remove {
		result, err := setup.Uninstall(ctx, names, dry)
		action := "Removed"
		if dry {
			action = "Would remove"
		}
		for _, client := range result.Clients {
			status := "Not installed"
			if client.Changed {
				status = action
			}
			fmt.Fprintf(out, "%-10s %s\n", client.Name, status)
		}
		if result.SharedFiles != 0 {
			fmt.Fprintf(out, "%-10s %s %d shared plugin files\n", "agenta", action, result.SharedFiles)
		}
		return err
	}
	clients, err := setup.Configure(ctx, names, dry)
	action := "Installed"
	if dry {
		action = "Would install"
	}
	for _, client := range clients {
		fmt.Fprintf(out, "%s Agenta for %s\n  Skill     %s\n", action, client.Name, client.Path)
		dir := client.ExtensionPath
		switch client.Name {
		case "codex", "claude":
			if client.Name == "claude" {
				fmt.Fprintf(out, "  Hook      SessionStart (%s)\n", filepath.Join(dir, "hooks/claude-session.mjs"))
			}
			fmt.Fprintf(out, "  Hook      Worker lifecycle (%s)\n", filepath.Join(dir, "hooks/worker.sh"))
		case "agy":
			fmt.Fprintf(out, "  Hooks     PreInvocation, Stop (%s)\n", filepath.Join(dir, "hooks.json"))
		case "pi", "omp":
			idle := "agent_settled"
			if client.Name == "omp" {
				idle = "agent_end"
			}
			fmt.Fprintf(out, "  Extension %s\n  Hooks     session_start, message_end, %s, session_shutdown\n", filepath.Join(dir, "extensions", client.Name+".ts"), idle)
		case "opencode":
			fmt.Fprintf(out, "  TUI       %s\n", filepath.Join(dir, "opencode/root.mjs"))
		}
	}
	if !dry && len(clients) > 0 {
		fmt.Fprintln(out, "Restart the configured clients to load the plugins.")
	}
	return err
}
