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
		return []string{"call", "completion", "dashboard", "status", "mcp", "start", "serve", "stop",
			"paths", "worker", "hook", "help", "version", "-h", "--help", "-v", "--version"}
	}
	if len(args) == 1 {
		switch args[0] {
		case "call":
			return bus.PublicMethods()
		case "completion":
			return slices.Sorted(maps.Keys(completionFiles))
		case "hook":
			return []string{"codex", "claude", "agy", "agy-origin", "event"}
		case "mcp":
			return []string{"setup"}
		}
	}
	switch args[0] {
	case "mcp":
		if len(args) >= 2 && args[1] == "setup" {
			return setupWords(args[2:])
		}
	case "dashboard", "status":
		return dashboardWords(args)
	}
	return nil
}

func setupWords(args []string) []string {
	words := []string{"--help", "-h"}
	if !slices.Contains(args, "--dry-run") {
		words = append(words, "--dry-run")
	}
	if slices.Contains(args, "all") {
		return words
	}
	if len(args) == 0 || len(args) == 1 && args[0] == "--dry-run" {
		words = append(words, "all")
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
