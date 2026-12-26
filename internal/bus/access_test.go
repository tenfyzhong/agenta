package bus

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestDesktopCredentials(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	b, err := Open(filepath.Join(dir, "test.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	a := Access{Session: "session:mine"}
	bind := func(access Access) string {
		t.Helper()
		token, err := b.Grant(ctx, access)
		if err != nil || token == "" {
			t.Fatalf("grant: %v", err)
		}
		return token
	}
	x, y := bind(a), bind(a)
	z := bind(Access{})
	if x == y || x == z {
		t.Fatal("credentials must be independent")
	}
	if _, err = b.Grant(ctx, Access{Directory: "relative"}); err == nil {
		t.Fatal("accepted relative workspace")
	}
	if _, ok := b.Resolve(ctx, "unknown"); ok {
		t.Fatal("accepted unknown credential")
	}
	if got, ok := b.Resolve(ctx, x); !ok || got != a {
		t.Fatal("incorrect desktop credential scope")
	}
	var n int
	if err = b.db.QueryRow("SELECT COUNT(*) FROM mcp_clients WHERE digest=?", x).Scan(&n); err != nil || n != 0 {
		t.Fatal("stored raw bearer token", err)
	}
	if _, err := b.Grant(ctx, Access{Token: "worker"}); err == nil {
		t.Fatal("issued a desktop credential for a worker")
	}
	if got, ok := b.Resolve(ctx, z); !ok || got != (Access{}) {
		t.Fatal("global access should not depend on a workspace or session")
	}
}

func TestDesktopAuthenticationDoesNotWaitForTheScheduler(t *testing.T) {
	workspace := t.TempDir()
	b, err := Open(filepath.Join(workspace, "test.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	token, err := b.Grant(t.Context(), Access{})
	if err != nil {
		t.Fatal(err)
	}
	// A running scheduling transaction holds the broker's one SQLite connection.
	tx, err := b.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if got, ok := b.Resolve(ctx, token); !ok || got != (Access{}) {
		t.Fatal("desktop authentication waited for an unrelated database transaction")
	}
}
