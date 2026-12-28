package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHelpAndCompletionsWorkWithoutDaemon(t *testing.T) {
	state := filepath.Join(t.TempDir(), "unused")
	t.Setenv("AGENTA_HOME", state)

	var out bytes.Buffer
	if err := run(t.Context(), []string{"help", "delegate", "--field", "tasks.depends_on"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Prerequisite keys") {
		t.Fatalf("wrong field help: %q", out.String())
	}

	out.Reset()
	if err := run(t.Context(), []string{"call", "help", `{"topic":"worker"}`}, nil, &out); err != nil {
		t.Fatal(err)
	}
	var guide struct{ Topic string }
	if err := json.Unmarshal(out.Bytes(), &guide); err != nil || guide.Topic != "worker" {
		t.Fatalf("wrong structured help: %q (%v)", out.String(), err)
	}

	if !slices.Contains(completionWords([]string{"help"}), "team") ||
		!slices.Contains(completionWords([]string{"help", "delegate", "--field"}), "tasks.depends_on") {
		t.Fatal("topic or field completion was missing")
	}
	if _, err := os.Stat(state); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("help or completion touched the daemon state directory: %v", err)
	}
}
