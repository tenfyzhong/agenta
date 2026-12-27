package origin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	piAgentaTool  = "mcp__agenta__agenta"
	ompAgentaTool = "mcp__agenta_agenta"
)

func lookupPi(ctx context.Context, q Query, add func(Identity)) error {
	if dir := os.Getenv("PI_CODING_AGENT_DIR"); dir != "" && q.Agent != "" {
		return lookupPiFamily(ctx, filepath.Join(dir, "sessions"), "Pi", q, add)
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return nil
	}
	return lookupPiFamily(ctx, filepath.Join(home, ".pi", "agent", "sessions"), "Pi", q, add)
}

func lookupOMP(ctx context.Context, q Query, add func(Identity)) error {
	base := os.Getenv("PI_CONFIG_DIR")
	if base == "" {
		base = ".omp"
	}
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return nil
		}
		base = filepath.Join(home, base)
	}
	profile, set := os.LookupEnv("OMP_PROFILE")
	if !set {
		profile = os.Getenv("PI_PROFILE")
	}
	profiles := filepath.Join(base, "profiles")
	if profile != "" && profile != "default" {
		if profile == "." || profile == ".." || filepath.Base(profile) != profile {
			return nil
		}
		return lookupPiFamily(ctx, filepath.Join(profiles, profile, "agent", "sessions"), "OMP", q, add)
	}
	// Both clients honor this override. It cannot identify an unknown host.
	if dir := os.Getenv("PI_CODING_AGENT_DIR"); dir != "" && q.Agent != "" {
		return lookupPiFamily(ctx, filepath.Join(dir, "sessions"), "OMP", q, add)
	}
	if err := lookupPiFamily(ctx, filepath.Join(base, "agent", "sessions"), "OMP", q, add); err != nil {
		return err
	}
	// A service started separately from the client does not inherit --profile.
	if profile == "default" {
		return nil
	}
	dirs, err := os.ReadDir(profiles)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if dir.IsDir() {
			if err := lookupPiFamily(ctx, filepath.Join(profiles, dir.Name(), "agent", "sessions"), "OMP", q, add); err != nil {
				return err
			}
		}
	}
	return nil
}

func lookupPiFamily(ctx context.Context, root, agent string, q Query, add func(Identity)) error {
	return walkLogs(ctx, root, func(path string) error {
		if q.Session == "" && !recentTranscript(path, q.Since) {
			return nil
		}
		// OMP stores managed subagent sessions under a directory named after
		// their parent's transcript. Only the main conversation owns the team.
		if agent == "OMP" && regularFile(filepath.Dir(path)+".jsonl") {
			return nil
		}
		return lookupPiFamilyLog(ctx, path, agent, q, add)
	})
}

type piFamilyEntry struct {
	Type, ID, CWD, Name, Title string
	Timestamp, UpdatedAt       string
	Message                    json.RawMessage
}

func lookupPiFamilyLog(ctx context.Context, path, agent string, q Query, add func(Identity)) error {
	var session, title string
	var start, titleTime time.Time
	var seenHeader, excluded, found bool
	omp := agent == "OMP"
	titleKind := []byte(`"session_info"`)
	if omp {
		titleKind = []byte(`"title_change"`)
	}
	task := []byte(q.Task)
	saveTitle := func(value, timestamp string) {
		stamp, _ := time.Parse(time.RFC3339Nano, timestamp)
		if !stamp.IsZero() && stamp.Before(titleTime) {
			return
		}
		title = value
		if !stamp.IsZero() {
			titleTime = stamp
		}
	}
	err := scanWhile(ctx, path, func(line []byte) bool {
		if seenHeader && !bytes.Contains(line, titleKind) && !bytes.Contains(line, []byte(`"session"`)) &&
			(found || len(task) == 0 || !bytes.Contains(line, task)) {
			return true
		}
		var e piFamilyEntry
		if json.Unmarshal(line, &e) != nil {
			return true
		}
		if !seenHeader {
			if omp && e.Type == "title" {
				saveTitle(e.Title, e.UpdatedAt)
				return true
			}
			seenHeader = true
			if e.Type != "session" || e.ID == "" || (q.Session != "" && q.Session != e.ID) || !matchesPath(e.CWD, q.Workspace) {
				excluded = true
				return false
			}
			session = e.ID
			start, _ = time.Parse(time.RFC3339Nano, e.Timestamp)
			if omp && title == "" && titleTime.IsZero() {
				saveTitle(e.Title, e.Timestamp)
			}
			found = q.Session != ""
			return true
		}
		switch e.Type {
		case "session":
			excluded = true
			return false
		case "session_info":
			if !omp {
				saveTitle(e.Name, e.Timestamp)
			}
		case "title_change":
			if omp {
				saveTitle(e.Title, e.Timestamp)
			}
		case "message":
			if !found {
				// Forked sessions can retain older tool results from their parent.
				at, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
				if at.IsZero() || !at.Before(start) {
					found = piFamilyReceipt(e.Message, omp, q)
				}
			}
		}
		return true
	})
	if err == nil && !excluded && found {
		add(Identity{Agent: agent, Session: session, Title: strings.TrimSpace(title)})
	}
	return err
}

type ompMCPDetails struct {
	ServerName, MCPToolName       string
	IsError                       bool
	StructuredContent, RawContent json.RawMessage
}

func (d ompMCPDetails) identifiesAgenta() bool {
	return d.ServerName == "agenta" && d.MCPToolName == "agenta"
}

func (d ompMCPDetails) hasReceipt(q Query) bool {
	if d.IsError {
		return false
	}
	if len(d.StructuredContent) != 0 {
		return isReceipt(d.StructuredContent, q)
	}
	return isReceipt(d.RawContent, q)
}

func piFamilyReceipt(data json.RawMessage, omp bool, q Query) bool {
	var m struct {
		Role, ToolName   string
		IsError          bool
		Content, Details json.RawMessage
	}
	if json.Unmarshal(data, &m) != nil || m.Role != "toolResult" {
		return false
	}
	if !omp {
		return m.ToolName == piAgentaTool && !m.IsError && isReceipt(m.Content, q)
	}
	switch m.ToolName {
	case ompAgentaTool:
		if m.IsError {
			return false
		}
		var details ompMCPDetails
		if len(m.Details) != 0 && json.Unmarshal(m.Details, &details) != nil {
			return false
		}
		if details.ServerName != "" || details.MCPToolName != "" {
			return details.identifiesAgenta() && details.hasReceipt(q)
		}
		return isReceipt(m.Content, q)
	case "bash":
		return ompCommandReceipt(m.Details, q)
	default:
		return false
	}
}

func ompCommandReceipt(data json.RawMessage, q Query) bool {
	var details struct {
		ToolCommands []struct {
			Tool, Mode string
			ExitCode   *int
			Inner      ompMCPDetails
		}
	}
	if json.Unmarshal(data, &details) != nil {
		return false
	}
	for _, command := range details.ToolCommands {
		if command.Tool == ompAgentaTool && command.Mode == "execute" && command.ExitCode != nil && *command.ExitCode == 0 &&
			command.Inner.identifiesAgenta() && command.Inner.hasReceipt(q) {
			return true
		}
	}
	return false
}
