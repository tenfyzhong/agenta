package origin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ValidOpenCodeID reports whether id has the form of an OpenCode session ID.
func ValidOpenCodeID(id string) bool {
	suffix, valid := strings.CutPrefix(id, "ses_")
	return valid && suffix != "" && len(id) <= 120 && !strings.ContainsFunc(suffix, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_')
	})
}

func openCodeDatabasePath() (string, error) {
	filename := os.Getenv("OPENCODE_DB")
	switch filename {
	case ":memory:":
		return "", nil
	case "":
		filename = "opencode.db"
	}
	if filepath.IsAbs(filename) {
		return filename, nil
	}
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "opencode", filename), nil
}

func lookupOpenCode(ctx context.Context, q Query, add func(Identity)) error {
	if q.Session != "" && !ValidOpenCodeID(q.Session) || q.Session == "" && (q.Task == "" || q.Queue == "") {
		return nil
	}
	path, err := openCodeDatabasePath()
	if err != nil || path == "" {
		return err
	}
	db, err := openDB(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()

	var v2 bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'session_v2'
	)`).Scan(&v2)
	if err != nil || !v2 {
		return err
	}

	if q.Session != "" {
		var title sql.NullString
		var directory string
		err := db.QueryRowContext(ctx, "SELECT title, directory FROM session_v2 WHERE id = ?", q.Session).Scan(&title, &directory)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err == nil && matchesPath(directory, q.Workspace) {
			add(Identity{Agent: "OpenCode", Session: q.Session, Title: title.String})
		}
		return err
	}

	candidates, err := openCodeCandidates(ctx, db, q.Workspace)
	if err != nil {
		return err
	}
	for _, candidate := range candidates {
		found, err := openCodeHasReceipt(ctx, db, candidate.Session, q)
		if err != nil {
			return err
		}
		if found {
			add(candidate)
		}
	}
	return nil
}

func openCodeCandidates(ctx context.Context, db *sql.DB, workspace string) ([]Identity, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, title, directory FROM session_v2 WHERE parent_id IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []Identity
	dirs := map[string]bool{}
	for rows.Next() {
		var id, directory string
		var title sql.NullString
		if err := rows.Scan(&id, &title, &directory); err != nil {
			return nil, err
		}
		same, checked := dirs[directory]
		if !checked {
			same = matchesPath(directory, workspace)
			dirs[directory] = same
		}
		if same && ValidOpenCodeID(id) {
			candidates = append(candidates, Identity{Agent: "OpenCode", Session: id, Title: title.String})
		}
	}
	return candidates, rows.Err()
}

func openCodeHasReceipt(ctx context.Context, db *sql.DB, id string, q Query) (bool, error) {
	// OpenCode v2 can persist tool results inside the assistant message or
	// store them as tool parts. The text test narrows the rows to parse.
	rows, err := db.QueryContext(ctx, `
		SELECT data, 0 FROM session_message
		WHERE session_id = ?1 AND type = 'assistant' AND instr(data, ?2) > 0
		UNION ALL
		SELECT p.data, 1 FROM session_part p
		JOIN session_message m ON m.id = p.message_id AND m.session_id = p.session_id
		WHERE p.session_id = ?1 AND m.type = 'assistant' AND p.type = 'tool' AND instr(p.data, ?2) > 0
	`, id, q.Task)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		var part bool
		if err := rows.Scan(&data, &part); err != nil {
			return false, err
		}
		if part {
			if openCodeReceiptPart(data, q, true) {
				return true, nil
			}
			continue
		}
		var msg struct{ Content []json.RawMessage }
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		for _, content := range msg.Content {
			if openCodeReceiptPart(content, q, false) {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

func openCodeReceiptPart(data []byte, q Query, storedPart bool) bool {
	var part struct {
		Type, Name string
		State      struct {
			Status  string
			Input   struct{ Command, Workdir string }
			Content json.RawMessage
		}
	}
	return json.Unmarshal(data, &part) == nil &&
		(part.Type == "tool" || storedPart && part.Type == "") &&
		(part.Name == "shell" || part.Name == "bash") && part.State.Status == "completed" &&
		(part.State.Input.Workdir == "" || matchesPath(part.State.Input.Workdir, q.Workspace)) &&
		isDelegateCommand(part.State.Input.Command) && isReceipt(part.State.Content, q)
}
