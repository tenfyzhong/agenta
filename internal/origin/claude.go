package origin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

type claudeTranscriptEntry struct {
	Type        string `json:"type"`
	Session     string `json:"sessionId"`
	CWD         string `json:"cwd"`
	Sidechain   bool   `json:"isSidechain"`
	Agent       string `json:"agentId"`
	CustomTitle string `json:"customTitle"`
	AITitle     string `json:"aiTitle"`
	Message     struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudeTranscriptBlock struct {
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	SourceID string          `json:"tool_use_id"`
	IsError  bool            `json:"is_error"`
	Content  json.RawMessage `json:"content"`
	Input    struct {
		Method    string `json:"method"`
		Workspace string `json:"workspace"`
	} `json:"input"`
}

func lookupClaude(ctx context.Context, q Query, add func(Identity)) error {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	if config == "" {
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return nil
		}
		config = filepath.Join(home, ".claude")
	}
	if !filepath.IsAbs(config) || (q.Session != "" && !IsNativeID(q.Session)) {
		return nil
	}

	projects := filepath.Join(config, "projects")
	return walkLogs(ctx, projects, func(path string) error {
		// The top-level project logs store the root conversation.
		// Agent transcripts and tool output live below the project directory.
		if filepath.Dir(filepath.Dir(path)) != projects {
			return nil
		}
		session := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if !IsNativeID(session) || (q.Session != "" && q.Session != session) {
			return nil
		}
		if q.Session == "" && !recentTranscript(path, q.Since) {
			return nil
		}
		return lookupClaudeLog(ctx, path, session, q, add)
	})
}

func lookupClaudeLog(ctx context.Context, path, session string, q Query, add func(Identity)) error {
	var customTitle, aiTitle string
	var found bool
	calls := make(map[string]bool)
	task := []byte(q.Task)
	err := scanLines(ctx, path, func(line []byte) {
		// Once the workspace is known, only title events matter. During
		// discovery ignore unrelated conversation text and tool results.
		if (found || q.Session == "") && !bytes.Contains(line, []byte(`"custom-title"`)) &&
			!bytes.Contains(line, []byte(`"ai-title"`)) &&
			(found || !bytes.Contains(line, task) && !bytes.Contains(line, []byte("mcp__agenta__agenta"))) {
			return
		}
		var entry claudeTranscriptEntry
		if json.Unmarshal(line, &entry) != nil || entry.Session != session || entry.Sidechain || entry.Agent != "" {
			return
		}
		switch entry.Type {
		case "custom-title":
			customTitle = strings.TrimSpace(entry.CustomTitle)
			return
		case "ai-title":
			aiTitle = strings.TrimSpace(entry.AITitle)
			return
		case "user", "assistant":
			if q.Session != "" && !found && matchesPath(entry.CWD, q.Workspace) {
				found = true
			}
		default:
			return
		}
		if found || entry.Message.Role != entry.Type {
			return
		}

		var blocks []claudeTranscriptBlock
		if json.Unmarshal(entry.Message.Content, &blocks) != nil {
			return
		}
		for _, block := range blocks {
			switch {
			case entry.Type == "assistant" && block.Type == "tool_use" && block.ID != "":
				if _, duplicate := calls[block.ID]; duplicate {
					calls[block.ID] = false
					continue
				}
				calls[block.ID] = block.delegateIn(entry.CWD, q.Workspace)
				if q.Session != "" && calls[block.ID] {
					found = true
				}
			case q.Session == "" && entry.Type == "user" && block.Type == "tool_result":
				if calls[block.SourceID] && !block.IsError && isReceipt(block.Content, q) {
					found = true
				}
			}
		}
	})
	if err != nil || !found {
		return err
	}
	title := customTitle
	if title == "" {
		title = aiTitle
	}
	add(Identity{Agent: "Claude Code", Session: session, Title: title})
	return nil
}

func (block claudeTranscriptBlock) delegateIn(cwd, workspace string) bool {
	if block.Name != "mcp__agenta__agenta" || block.Input.Method != "delegate" {
		return false
	}
	if block.Input.Workspace != "" {
		cwd = block.Input.Workspace
	}
	return matchesPath(cwd, workspace)
}
