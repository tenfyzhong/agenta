package main

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/tenfyzhong/agenta/internal/transport"
)

func TestManagedCLIDelegationsNeedTitles(t *testing.T) {
	if !busRequest(t.Context(), transport.Request{Method: "delegate", Token: "worker"}).RequireTitle {
		t.Fatal("managed worker could submit untitled work")
	}
	if busRequest(t.Context(), transport.Request{Method: "delegate"}).RequireTitle {
		t.Fatal("legacy local caller required to supply title")
	}
}

func TestLocalIdentityReachesDashboardOnlyFromRoot(t *testing.T) {
	q := transport.Request{Method: "delegate", Root: "workspace", Directory: t.TempDir(),
		MainAgent: "Pi", MainSession: "pi-local", SessionTitle: "Build dashboard"}
	req := busRequest(t.Context(), q)
	if req.MainAgent != q.MainAgent || req.MainSession != q.MainSession || req.SessionTitle != q.SessionTitle {
		t.Fatalf("missing local session identity: %+v", req)
	}
	q.Token = "worker"
	req = busRequest(t.Context(), q)
	if req.MainAgent != "" || req.MainSession != "" || req.SessionTitle != "" {
		t.Fatalf("worker supplied main session identity: %+v", req)
	}
}

func TestLocalCodexDelegateReadsSavedConversationTitle(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", home)
	const id = "11111111-2222-4333-8444-555555555555"
	db, err := sql.Open("sqlite", filepath.Join(home, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE threads (id TEXT, name TEXT, cwd TEXT); INSERT INTO threads VALUES (?,?,?)", id, "Dashboard design", project); err != nil {
		t.Fatal(err)
	}
	q := transport.Request{Method: "delegate", Root: "workspace", Directory: project, MainAgent: "Codex", MainSession: id}
	if req := busRequest(t.Context(), q); req.SessionTitle != "Dashboard design" {
		t.Fatalf("missing saved title: %q", req.SessionTitle)
	}
}
