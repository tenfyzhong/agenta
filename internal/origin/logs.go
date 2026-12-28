package origin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Match direct CLI dispatches. Parsing shell programs at this layer would
// let unrelated commands in a pipeline or command list claim a receipt.
var delegateCommand = regexp.MustCompile(`^(?:command[ \t]+)?(?:agenta|/[A-Za-z0-9_./-]*/agenta)[ \t]+call[ \t]+delegate(?:[ \t]+(.*))?$`)

func isDelegateCommand(command string) bool {
	match := delegateCommand.FindStringSubmatch(strings.TrimSpace(command))
	if match == nil {
		return false
	}
	arg := match[1]
	if arg == "" {
		return true
	}
	if len(arg) < 3 || arg[0] != '\'' || arg[len(arg)-1] != '\'' {
		return false
	}
	payload := strings.TrimSpace(arg[1 : len(arg)-1])
	return strings.HasPrefix(payload, "{") && !strings.ContainsRune(payload, '\'') && json.Valid([]byte(payload))
}

// Only adapters that have verified the owning tool may inspect its result.
// Never match arbitrary text containing a task ID, including quoted prompts.
func isReceipt(data []byte, q Query) bool {
	return q.Task != "" && q.Queue != "" && queued(data, q, 0)
}

func queued(data []byte, q Query, depth int) bool {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || depth > 5 {
		return false
	}
	switch data[0] {
	case '"':
		var text string
		return json.Unmarshal(data, &text) == nil && queued([]byte(text), q, depth+1)
	case '[':
		var parts []struct{ Type, Text string }
		if json.Unmarshal(data, &parts) != nil {
			return false
		}
		for _, part := range parts {
			if part.Type == "text" && queued([]byte(part.Text), q, depth+1) {
				return true
			}
		}
	case '{':
		var result struct {
			Status, Task, Queue string
			Tasks               map[string]string
			IsError             bool
			Content             json.RawMessage
		}
		if json.Unmarshal(data, &result) != nil || result.IsError {
			return false
		}
		if result.Status != "" {
			if result.Status != "queued" || result.Queue != q.Queue {
				return false
			}
			if result.Task == q.Task {
				return true
			}
			for _, id := range result.Tasks {
				if id == q.Task {
					return true
				}
			}
			return false
		}
		return queued(result.Content, q, depth+1)
	}
	return false
}

// localTranscript confines paths recorded by a host database to its storage
// directory even when the storage location itself is reached through a symlink.
func localTranscript(root, file string) string {
	if !filepath.IsAbs(file) || filepath.Ext(file) != ".jsonl" {
		return ""
	}
	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(base, real)
	if err != nil || !filepath.IsLocal(rel) || filepath.Ext(real) != ".jsonl" {
		return ""
	}
	return real
}

func recentTranscript(file string, since int64) bool {
	if since <= 0 {
		return true
	}
	info, err := os.Stat(file)
	// A successful receipt cannot predate the task. Allow small clock and
	// timestamp granularity differences between the host and Agenta.
	return err != nil || info.ModTime().Unix() >= since-5
}

func walkLogs(ctx context.Context, root string, visit func(string) error) error {
	if !filepath.IsAbs(root) {
		return nil
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && filepath.Ext(path) == ".jsonl" {
			return visit(path)
		}
		return nil
	})
}

func scanLines(ctx context.Context, path string, visit func([]byte)) error {
	return scanWhile(ctx, path, func(line []byte) bool {
		visit(line)
		return true
	})
}

func scanWhile(ctx context.Context, path string, visit func([]byte) bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 32<<10), 16<<20)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !visit(scanner.Bytes()) {
			break
		}
	}
	return scanner.Err()
}
