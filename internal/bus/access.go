package bus

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"strings"
)

// Access identifies a desktop client or a managed worker. Only legacy
// desktop credentials have a fixed Directory. Workers always use Token.
type Access struct {
	Directory, Session, Token string
}

const (
	clientPrefix = "client_"
	workerPrefix = "credential"
)

func workerKey(token string) string { return "member:" + hash(token) }

// Only the daemon holding the service lock can grant access.
// Load the digest index once so authentication never queues behind scheduler
// transactions on the single SQLite connection.
func (b *Broker) loadClients() error {
	rows, err := b.db.Query("SELECT digest,directory,session FROM mcp_clients")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key string
		var a Access
		if err := rows.Scan(&key, &a.Directory, &a.Session); err != nil {
			return err
		}
		b.clients[key] = a
	}
	return rows.Err()
}

// Grant issues a desktop credential. Only the digest is stored.
func (b *Broker) Grant(ctx context.Context, a Access) (string, error) {
	if a.Token != "" || (a.Directory != "" && !filepath.IsAbs(a.Directory)) {
		return "", errors.New("invalid desktop access")
	}
	token := clientPrefix + rand.Text()
	key := hash(token)
	b.accessMu.Lock()
	defer b.accessMu.Unlock()
	_, err := b.db.ExecContext(ctx, "INSERT INTO mcp_clients VALUES(?,?,?)", key, a.Directory, a.Session)
	if err != nil {
		return "", err
	}
	b.clients[key] = a
	return token, nil
}

// Resolve checks the current credential on every HTTP request, including
// requests made on previously initialized sessions.
func (b *Broker) Resolve(ctx context.Context, token string) (Access, bool) {
	if strings.HasPrefix(token, clientPrefix) {
		b.accessMu.RLock()
		defer b.accessMu.RUnlock()
		a, ok := b.clients[hash(token)]
		return a, ok
	}
	if !strings.HasPrefix(token, workerPrefix) {
		return Access{}, false
	}
	var actor string
	err := b.db.QueryRowContext(ctx, "SELECT actor FROM identities WHERE key=?", workerKey(token)).Scan(&actor)
	return Access{Token: token}, err == nil
}
