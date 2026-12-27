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
	"time"

	_ "modernc.org/sqlite"
)

var nativeID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

const titleLookupTimeout = 150 * time.Millisecond

// IsNativeID reports whether id has the UUID form of a native host thread ID.
func IsNativeID(id string) bool {
	return nativeID.MatchString(id)
}

// Title reads a saved host label for a known session at delegation time.
// Transcript discovery is deferred to the read-only dashboard.
func Title(ctx context.Context, agent, threadID, workspace string) string {
	if threadID == "" || !filepath.IsAbs(workspace) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, titleLookupTimeout)
	defer cancel()
	return resolve(ctx, Query{Agent: agent, Session: threadID, Workspace: workspace}).Title
}

func openDB(file string) (*sql.DB, error) {
	if !filepath.IsAbs(file) || !regularFile(file) {
		return nil, os.ErrNotExist
	}
	// Use the existing WAL to see recent titles in an active host. With no
	// sidecars, read the checkpointed database without creating any.
	dsn := url.URL{Scheme: "file", Path: file, RawQuery: "mode=ro"}
	if !regularFile(file+"-wal") || !regularFile(file+"-shm") {
		dsn.RawQuery += "&immutable=1"
	}
	return sql.Open("sqlite", dsn.String())
}

func readTitle(ctx context.Context, file, query, threadID string) (string, string) {
	db, err := openDB(file)
	if err != nil {
		return "", ""
	}
	defer db.Close()
	var name, location sql.NullString
	if err := db.QueryRowContext(ctx, query, threadID).Scan(&name, &location); err != nil {
		return "", ""
	}
	return DisplayText(name.String), location.String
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
	// A historical team's canonical directory can have been removed.
	if path == workspace {
		return true
	}
	path, err := filepath.EvalSymlinks(path)
	return err == nil && path == workspace
}
