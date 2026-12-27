package origin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

func lookupCodex(ctx context.Context, q Query, add func(Identity)) error {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		home = filepath.Join(dir, ".codex")
	}
	if !filepath.IsAbs(home) {
		return nil
	}
	path := filepath.Join(home, "state_5.sqlite")
	if q.Session != "" {
		if IsNativeID(q.Session) {
			name, cwd := readTitle(ctx, path, "SELECT name, cwd FROM threads WHERE id = ?", q.Session)
			if matchesPath(cwd, q.Workspace) {
				add(Identity{Agent: "Codex", Session: q.Session, Title: name})
			}
		}
		return ctx.Err()
	}
	if q.Task == "" || q.Queue == "" {
		return nil
	}
	db, err := openDB(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT id, name, rollout_path FROM threads WHERE cwd = ?", q.Workspace)
	if err != nil {
		return err
	}
	defer rows.Close()
	type thread struct {
		id            string
		name, rollout sql.NullString
	}
	var candidates []thread
	for rows.Next() {
		var candidate thread
		if err := rows.Scan(&candidate.id, &candidate.name, &candidate.rollout); err != nil {
			return err
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, candidate := range candidates {
		if !IsNativeID(candidate.id) {
			continue
		}
		log := codexTranscript(home, candidate.rollout.String)
		if log == "" || !recentTranscript(log, q.Since) {
			continue
		}
		ok, err := codexReceipt(ctx, log, candidate.id, q)
		if err != nil {
			return err
		}
		if ok {
			add(Identity{Agent: "Codex", Session: candidate.id, Title: candidate.name.String})
		}
	}
	return nil
}

func codexTranscript(home, path string) string {
	for _, dir := range []string{"sessions", "archived_sessions"} {
		root := filepath.Join(home, dir)
		if rel, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(rel) {
			return localTranscript(root, path)
		}
	}
	return ""
}

func codexReceipt(ctx context.Context, log, session string, q Query) (bool, error) {
	task := []byte(q.Task)
	seenHeader, found := false, false
	pending := make(map[string]struct{})
	err := scanWhile(ctx, log, func(line []byte) bool {
		if seenHeader && !bytes.Contains(line, []byte(`"function_call"`)) && !bytes.Contains(line, task) {
			return true
		}
		var entry struct {
			Type    string
			Payload struct {
				Type, Name, Namespace, ID, Cwd string
				CallID                         string `json:"call_id"`
				Arguments, Output              json.RawMessage
			}
		}
		if json.Unmarshal(line, &entry) != nil {
			return seenHeader
		}
		p := entry.Payload
		if !seenHeader {
			seenHeader = true
			return entry.Type == "session_meta" && p.ID == session && matchesPath(p.Cwd, q.Workspace)
		}
		if entry.Type != "response_item" || p.CallID == "" {
			return true
		}
		switch p.Type {
		case "function_call":
			if isCodexAgentaCall(p.Name, p.Namespace, p.Arguments, q.Workspace) {
				pending[p.CallID] = struct{}{}
			} else {
				delete(pending, p.CallID)
			}
		case "function_call_output":
			if _, ok := pending[p.CallID]; ok && isReceipt(p.Output, q) {
				found = true
				return false
			}
		}
		return true
	})
	return found, err
}

func isCodexAgentaCall(name, namespace string, raw json.RawMessage, workspace string) bool {
	if !(name == "mcp__agenta__agenta" && namespace == "" || name == "agenta" && namespace == "mcp__agenta") {
		return false
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var arguments string
		if json.Unmarshal(raw, &arguments) != nil {
			return false
		}
		raw = []byte(arguments)
	}
	var args struct{ Method, Workspace string }
	return json.Unmarshal(raw, &args) == nil && args.Method == "delegate" &&
		(args.Workspace == "" || matchesPath(args.Workspace, workspace))
}
