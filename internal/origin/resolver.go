package origin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

// Query identifies a root conversation by native ID, or by the first
// delegation receipt when a client omits its ID. Since is in Unix seconds.
type Query struct {
	Agent, Session, Workspace string
	Task, Queue               string
	Since                     int64
}

// Identity is display metadata. It must never authorize a request or change
// the root the MCP client uses to address an existing team.
type Identity struct{ Agent, Session, Title string }

type cachedIdentity struct {
	identity Identity
	expires  time.Time
	recheck  time.Time
}

// Resolver caches only display metadata, never host messages or tool inputs.
// Its zero value is usable by a service serving multiple dashboard clients.
type Resolver struct {
	mu      sync.Mutex
	entries map[Query]cachedIdentity
	now     func() time.Time
}

// Resolve returns the unique local match, or an empty identity.
func (r *Resolver) Resolve(ctx context.Context, q Query) Identity {
	if !filepath.IsAbs(q.Workspace) || q.Session == "" && (q.Task == "" || q.Queue == "") {
		return Identity{}
	}
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	r.mu.Lock()
	cached := r.entries[q]
	r.mu.Unlock()
	if now.Before(cached.expires) || ctx.Err() != nil {
		return cached.identity
	}

	// Refresh names by ID between full checks. A later fork or delayed log
	// can invalidate an earlier match, so never pin inferred IDs forever.
	next := q
	recheck := cached.recheck
	if cached.identity.Session != "" && now.Before(recheck) {
		next.Agent, next.Session = cached.identity.Agent, cached.identity.Session
	} else {
		recheck = now.Add(time.Minute)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	id := resolve(ctx, next)
	ttl := 2 * time.Second
	if id.Session != "" {
		ttl = 8 * time.Second
	} else if ctx.Err() != nil || q.Since > 0 && now.Unix()-q.Since > 60 {
		ttl = 30 * time.Second
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil || len(r.entries) >= 1024 {
		r.entries = make(map[Query]cachedIdentity)
	}
	r.entries[q] = cachedIdentity{id, now.Add(ttl), recheck}
	return id
}

var sources = []struct {
	name string
	find func(context.Context, Query, func(Identity)) error
}{
	{"Codex", lookupCodex},
	{"Antigravity", lookupAntigravity},
	{"OpenCode", lookupOpenCode},
	{"Pi", lookupPi},
	{"OMP", lookupOMP},
	{"Claude Code", lookupClaude},
}

func resolve(ctx context.Context, q Query) Identity {
	workspace, err := filepath.EvalSymlinks(q.Workspace)
	if err == nil {
		q.Workspace = workspace
	} else if !errors.Is(err, os.ErrNotExist) || q.Task == "" || filepath.Clean(q.Workspace) != q.Workspace {
		return Identity{}
	}
	var found Identity
	ambiguous := false
	add := func(m Identity) {
		session := DisplayText(m.Session)
		if session == "" || session != m.Session || q.Session != "" && session != q.Session {
			return
		}
		m.Title = DisplayText(m.Title)
		if found.Session != "" && found != m {
			ambiguous = true
			return
		}
		found = m
	}
	for _, src := range sources {
		if q.Agent != "" && src.name != q.Agent {
			continue
		}
		if err := src.find(ctx, q, add); err != nil || ctx.Err() != nil || ambiguous {
			return Identity{}
		}
	}
	return found
}

// DisplayText rejects control codes and oversized host labels.
func DisplayText(s string) string {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > 120 || strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029'
	}) {
		return ""
	}
	return strings.TrimSpace(s)
}
