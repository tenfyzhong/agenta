package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/tenfyzhong/agenta/internal/setup"
)

const installUsage = "agenta install [--dry-run] [all|CLIENT ...]"
const uninstallUsage = "agenta uninstall [--dry-run] [all|CLIENT ...]"

func runPluginCommand(ctx context.Context, command string, args []string, out io.Writer) error {
	remove := command == "uninstall"
	var names []string
	dry := false
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			dry = true
		case "-h", "--help":
			usage, description := installUsage, "Install the delegation skill, extensions and hooks from "+setup.GitHubURL+" for detected or selected clients.\nUse --dry-run to preview first-time commands and file paths without running clients."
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
	if len(clients) > 0 {
		if dry {
			fmt.Fprintln(out, "First-time install preview. No client commands will run or files will change.")
		}
		source := clients[0].Source
		if clients[0].Branch != "" {
			source += "/tree/" + clients[0].Branch
		}
		fmt.Fprintf(out, "Plugin source: %s\n", source)
	}
	for _, client := range clients {
		fmt.Fprintf(out, "\n%s Agenta for %s\n", action, client.Name)
		dir := client.ExtensionPath
		for _, args := range client.Commands {
			fmt.Fprintf(out, "  Command   %s\n", formatPluginCommand(args))
		}
		if client.ConfigPath != "" {
			fmt.Fprintf(out, "  Config    %s\n  Register  plugins[].package = %s\n", client.ConfigPath, client.Registration)
		} else if len(client.Commands) == 0 {
			fmt.Fprintln(out, "  Reuse     Local package already registered")
		}
		fmt.Fprintf(out, "  Skill     %s\n", client.Path)
		switch client.Name {
		case "codex", "claude":
			if client.Name == "claude" {
				fmt.Fprintf(out, "  Hook      SessionStart (%s)\n", filepath.Join(dir, "hooks/claude-session.mjs"))
			}
			fmt.Fprintf(out, "  Launch    agenta hook %s (managed workers only)\n", client.Name)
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

var simplePluginArg = regexp.MustCompile("^[a-zA-Z0-9_./@:+-]+$")

func formatPluginCommand(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		if !simplePluginArg.MatchString(arg) {
			arg = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
		}
		words[i] = arg
	}
	return strings.Join(words, " ")
}
