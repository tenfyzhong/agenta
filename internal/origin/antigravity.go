package origin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

func lookupAntigravity(ctx context.Context, q Query, add func(Identity)) error {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil
	}
	if q.Session != "" && !IsNativeID(q.Session) {
		return nil
	}
	var scanErr error
	for _, host := range []string{"antigravity", "antigravity-cli"} {
		base := filepath.Join(home, ".gemini", host)
		brain := filepath.Join(base, "brain")
		db := filepath.Join(base, "conversation_summaries.db")
		try := func(id string) error {
			const query = "SELECT title, workspace_uris FROM conversation_summaries WHERE conversation_id = ?"
			if q.Session != "" {
				title, uris := readTitle(ctx, db, query, id)
				if matchesWorkspaceURI(uris, q.Workspace) {
					add(Identity{Agent: "Antigravity", Session: id, Title: title})
					return nil
				}
			}
			if q.Task == "" || q.Queue == "" {
				return nil
			}
			conversation := filepath.Join(brain, id)
			log := localTranscript(conversation, filepath.Join(conversation, ".system_generated", "logs", "transcript_full.jsonl"))
			if log == "" || !recentTranscript(log, q.Since) {
				return nil
			}
			ok, err := antigravityReceipt(ctx, log, q)
			if !ok || err != nil {
				return err
			}
			// The delegate request's exact workspace links the receipt to the
			// team even if the host's summary still lists the original checkout.
			title, _ := readTitle(ctx, db, query, id)
			add(Identity{Agent: "Antigravity", Session: id, Title: title})
			return nil
		}
		if q.Session != "" {
			scanErr = errors.Join(scanErr, try(q.Session))
			continue
		}
		entries, err := os.ReadDir(brain)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			scanErr = errors.Join(scanErr, err)
			continue
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return errors.Join(scanErr, err)
			}
			if entry.IsDir() && IsNativeID(entry.Name()) {
				scanErr = errors.Join(scanErr, try(entry.Name()))
			}
		}
	}
	return errors.Join(scanErr, ctx.Err())
}

func antigravityReceipt(ctx context.Context, log string, q Query) (bool, error) {
	var pending []bool
	var next int
	found := false
	err := scanWhile(ctx, log, func(line []byte) bool {
		if len(pending) == 0 {
			if !bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) ||
				!bytes.Contains(line, []byte(`"call_mcp_tool"`)) && !bytes.Contains(line, []byte(`"mcp_agenta_agenta"`)) {
				return true
			}
		}
		var entry struct {
			Type, Source, Status string
			Step                 *int `json:"step_index"`
			Content              json.RawMessage
			ToolCalls            []struct {
				Name string
				Args json.RawMessage
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &entry) != nil || entry.Step == nil || entry.Source != "MODEL" {
			pending = nil
			return true
		}
		if entry.Type == "PLANNER_RESPONSE" {
			pending = nil
			if entry.Status != "DONE" {
				return true
			}
			for i, call := range entry.ToolCalls {
				if antigravityDelegate(call.Name, call.Args, q.Workspace) {
					if pending == nil {
						pending = make([]bool, len(entry.ToolCalls))
					}
					pending[i] = true
				}
			}
			next = *entry.Step + 1
			return true
		}
		if len(pending) == 0 || *entry.Step != next || entry.Type == "" {
			pending = nil
			return true
		}
		// Sibling tools consume their slot even when they have a different
		// result type or fail. Agenta's own slot must have a completed result.
		if pending[0] && entry.Type == "GENERIC" && entry.Status == "DONE" {
			var output string
			if json.Unmarshal(entry.Content, &output) == nil && isAntigravityQueueResult(output, q) {
				found = true
				return false
			}
		}
		pending = pending[1:]
		next++
		return true
	})
	return found, err
}

func antigravityDelegate(tool string, args json.RawMessage, workspace string) bool {
	switch tool {
	case "call_mcp_tool":
		var wrapper struct {
			ServerName, ToolName string
			Arguments            json.RawMessage
		}
		if json.Unmarshal(args, &wrapper) != nil || wrapper.ServerName != "agenta" || wrapper.ToolName != "agenta" {
			return false
		}
		args = wrapper.Arguments
	case "mcp_agenta_agenta":
	default:
		return false
	}
	var call struct{ Method, Workspace string }
	return json.Unmarshal(args, &call) == nil && call.Method == "delegate" && matchesPath(call.Workspace, workspace)
}

func isAntigravityQueueResult(content string, q Query) bool {
	first, rest, ok := strings.Cut(content, "\n")
	second, output, more := strings.Cut(rest, "\n")
	if ok && more && strings.HasPrefix(first, "Created At: ") && strings.HasPrefix(second, "Completed At: ") {
		content = output
	}
	return isReceipt([]byte(content), q)
}
