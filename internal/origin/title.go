// Package origin reads names for known host conversations.
package origin

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	_ "modernc.org/sqlite"
)

var nativeID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

const titleLookupTimeout = 150 * time.Millisecond

// IsNativeID reports whether id has the UUID form of a native host thread ID.
func IsNativeID(id string) bool {
	return nativeID.MatchString(id)
}

// Title returns the saved name of a host thread in the supplied workspace.
// Missing names, inaccessible storage, and conflicting names are treated as
// absent. No conversation content or generated preview is used.
func Title(ctx context.Context, threadID, workspace string) string {
	if !IsNativeID(threadID) || !filepath.IsAbs(workspace) {
		return ""
	}
	workspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}

	ctx, cancel := context.WithTimeout(ctx, titleLookupTimeout)
	defer cancel()
	const antigravity = `SELECT title, workspace_uris FROM conversation_summaries WHERE conversation_id = ?`
	const codex = `SELECT name, cwd FROM threads WHERE id = ?`
	var title string
	for _, source := range []struct {
		path, query string
		workspace   func(string, string) bool
	}{
		{filepath.Join(home, ".gemini", "antigravity", "conversation_summaries.db"), antigravity, matchesWorkspaceURI},
		{filepath.Join(home, ".gemini", "antigravity-cli", "conversation_summaries.db"), antigravity, matchesWorkspaceURI},
		{filepath.Join(codexHome, "state_5.sqlite"), codex, matchesPath},
	} {
		name, location := readTitle(ctx, source.path, source.query, threadID)
		if name == "" || !source.workspace(location, workspace) {
			continue
		}
		if title != "" && title != name {
			return ""
		}
		title = name
	}
	return title
}

func readTitle(ctx context.Context, file, query, threadID string) (string, string) {
	if !filepath.IsAbs(file) || !regularFile(file) {
		return "", ""
	}
	// Use the existing WAL to see recent titles in an active host. With no
	// sidecars, read the checkpointed database without creating any.
	dsn := url.URL{Scheme: "file", Path: file, RawQuery: "mode=ro"}
	if !regularFile(file+"-wal") || !regularFile(file+"-shm") {
		dsn.RawQuery += "&immutable=1"
	}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return "", ""
	}
	defer db.Close()
	var name, location sql.NullString
	if err := db.QueryRowContext(ctx, query, threadID).Scan(&name, &location); err != nil {
		return "", ""
	}
	name.String = strings.TrimSpace(name.String)
	if len(name.String) > 512 || strings.ContainsFunc(name.String, unicode.IsControl) {
		return "", ""
	}
	return name.String, location.String
}

func regularFile(file string) bool {
	info, err := os.Stat(file)
	return err == nil && info.Mode().IsRegular()
}

func matchesWorkspaceURI(locations, workspace string) bool {
	var uris []string
	if err := json.Unmarshal([]byte(locations), &uris); err != nil {
		return false
	}
	for _, uri := range uris {
		loc, err := url.Parse(uri)
		if err == nil && loc.Scheme == "file" && loc.User == nil && (loc.Host == "" || loc.Host == "localhost") &&
			loc.RawQuery == "" && loc.Fragment == "" && matchesPath(loc.Path, workspace) {
			return true
		}
	}
	return false
}

func matchesPath(path, workspace string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	path, err := filepath.EvalSymlinks(path)
	return err == nil && path == workspace
}
