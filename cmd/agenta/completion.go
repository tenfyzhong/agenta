package main

import (
	"embed"
	"errors"
	"io"
	"maps"
	"slices"

	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/setup"
)

const completionUsage = "agenta completion <bash|zsh|fish>"

//go:embed completions/*
var completions embed.FS

var completionFiles = map[string]string{"bash": "agenta.bash", "zsh": "_agenta", "fish": "agenta.fish"}

func writeCompletion(args []string, out io.Writer) error {
	if len(args) != 1 || completionFiles[args[0]] == "" {
		return errors.New("usage: " + completionUsage)
	}
	script, err := completions.ReadFile("completions/" + completionFiles[args[0]])
	if err != nil {
		return err
	}
	_, err = out.Write(script)
	return err
}

// Shells pass only the words before the cursor and filter the current prefix.
// Keep this path independent of the workspace, the daemon and credentials.
func completionWords(args []string) []string {
	if len(args) == 0 {
		return []string{"call", "plan", "completion", "dashboard", "status", "wait", "setup", "start", "serve", "stop",
			"paths", "worker", "hook", "help", "version", "-h", "--help", "-v", "--version"}
	}
	if len(args) == 1 {
		switch args[0] {
		case "plan":
			return []string{"import", "show"}
		case "call":
			return bus.PublicMethods()
		case "completion":
			return slices.Sorted(maps.Keys(completionFiles))
		case "hook":
			return []string{"codex", "claude", "agy", "agy-origin", "event"}
		}
	}
	switch args[0] {
	case "setup":
		return setupWords(args[1:])
	case "dashboard", "status":
		return dashboardWords(args)
	case "wait":
		return waitWords(args[1:])
	}
	return nil
}

func waitWords(args []string) []string {
	if len(args) > 0 {
		switch args[len(args)-1] {
		case "--until":
			return []string{"any", "all_done"}
		case "--team", "--after", "--timeout":
			return nil
		}
	}
	words := []string{"--help", "-h"}
	for _, flag := range []string{"--team", "--after", "--until", "--stream", "--timeout"} {
		if !slices.Contains(args, flag) {
			words = append(words, flag)
		}
	}
	return words
}

func setupWords(args []string) []string {
	words := []string{"--help", "-h"}
	if !slices.Contains(args, "--dry-run") {
		words = append(words, "--dry-run")
	}
	if slices.Contains(args, "--remove-agy-hooks") || slices.Contains(args, "all") {
		return words
	}
	if len(args) == 0 || len(args) == 1 && args[0] == "--dry-run" {
		words = append(words, "all", "--remove-agy-hooks")
	}
	for _, client := range setup.Clients() {
		if !slices.Contains(args, client) {
			words = append(words, client)
		}
	}
	return words
}

func dashboardWords(args []string) []string {
	opts, err := parseDashboardArgs(args)
	if err != nil {
		return nil
	}
	words := []string{"--help", "-h"}
	if opts.team == "" && !opts.all {
		words = append(words, "--team", "--all")
	}
	if args[0] == "status" && !opts.asJSON {
		words = append(words, "--json")
	}
	return words
}
