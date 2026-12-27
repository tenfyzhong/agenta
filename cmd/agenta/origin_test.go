package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tenfyzhong/agenta/internal/bus"
	mcptool "github.com/tenfyzhong/agenta/internal/mcp"
	"github.com/tenfyzhong/agenta/internal/origin"
	"github.com/tenfyzhong/agenta/internal/transport"
)

type agyTestHeaders map[string]string

func (h agyTestHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for key, value := range h {
		req.Header.Set(key, value)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func testAntigravityHTTP(t *testing.T, ctx context.Context, binary, home, workspace string, reference *protocol.ClientSession) {
	t.Helper()
	user := t.TempDir()
	env := []string{"HOME=" + user, "AGENTA_HOME=" + home, "AGENTA_MCP_PORT=0", "PATH=" + os.Getenv("PATH")}
	setup := exec.CommandContext(ctx, binary, "mcp", "setup", "agy")
	setup.Env = env
	if out, err := setup.CombinedOutput(); err != nil {
		t.Fatalf("setup agy: %v %s", err, out)
	}
	var cfg struct {
		MCPServers map[string]struct {
			ServerURL string
			Headers   agyTestHeaders
		}
	}
	data, err := os.ReadFile(filepath.Join(user, ".gemini", "config", "mcp_config.json"))
	if err != nil || json.Unmarshal(data, &cfg) != nil {
		t.Fatal("missing setup config", err)
	}
	s := cfg.MCPServers["agenta"]
	client := protocol.NewClient(&protocol.Implementation{Name: "antigravity-fixture", Version: "test"}, nil)
	session, err := client.Connect(ctx, &protocol.StreamableClientTransport{Endpoint: s.ServerURL, HTTPClient: &http.Client{Transport: s.Headers}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

	// Two native conversations share one desktop connection for the same project.
	for _, id := range []string{"aaaa1111-2222-4333-8444-555555555555", "bbbb1111-2222-4333-8444-555555555555"} {
		transcript := filepath.Join(user, ".gemini", "antigravity", "brain", id, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(transcript, nil, 0600); err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(map[string]any{
			"conversationId": id, "workspacePaths": []string{workspace}, "transcriptPath": transcript,
			"toolCall": map[string]any{"name": "call_mcp_tool", "args": map[string]any{
				"ServerName": "agenta", "ToolName": "agenta", "Arguments": map[string]any{
					"workspace": workspace, "method": "read", "params": map[string]string{"ref": "team"},
				},
			}},
		})
		hook := exec.CommandContext(ctx, binary, "hook", "agy-origin")
		hook.Env = env
		hook.Stdin = bytes.NewReader(payload)
		if out, err := hook.CombinedOutput(); err != nil || string(out) != "{}\n" {
			t.Fatal("hook failed", err, string(out))
		}
		got := testMCPTeam(t, ctx, session, "", workspace)
		want := testMCPTeam(t, ctx, reference, id, workspace)
		if got != want {
			t.Fatal("Antigravity request did not reach the team of its native conversation")
		}
	}
}

func TestAntigravityConversationRoute(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	const title = "Query performance review 🚀"
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	agy := filepath.Join(home, ".gemini", "antigravity")
	transcript := filepath.Join(agy, "brain", id, "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(agy, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	u := url.URL{Scheme: "file", Path: project}
	uris, _ := json.Marshal([]string{u.String()})
	if _, err := db.Exec("CREATE TABLE conversation_summaries (conversation_id TEXT, title TEXT, workspace_uris TEXT); INSERT INTO conversation_summaries VALUES (?,?,?)", id, title, string(uris)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var receipts origin.Receipts
	for _, method := range []string{"plan.create", "delegate", "receive"} {
		call := mcptool.Call{Antigravity: true, SessionID: "transport-" + method, Method: method, Workspace: project, Params: json.RawMessage(`{"title":"Optimize SQL"}`)}
		raw, _ := json.Marshal(map[string]any{
			"conversationId": id, "transcriptPath": transcript, "workspacePaths": []string{project},
			"toolCall": map[string]any{"name": "call_mcp_tool", "args": map[string]any{"ServerName": "agenta", "ToolName": "agenta", "Arguments": call}},
		})
		r, err := origin.ReadReceipt(bytes.NewReader(raw))
		if err != nil || r.ID != id {
			t.Fatal(err, r)
		}
		payload, _ := json.Marshal(r)
		q := transport.Request{Method: originMethod, Params: payload, Token: "worker"}
		if _, err := recordOrigin(&receipts, q); err == nil {
			t.Fatal("worker can bind a parent")
		}
		q.Token = ""
		if _, err := recordOrigin(&receipts, q); err != nil {
			t.Fatal(err)
		}

		call.Antigravity = false
		got, err := mcpRequest(t.Context(), bus.Access{}, call, &receipts)
		if err != nil || got.Root != "http:"+call.SessionID {
			t.Fatal(got, err)
		}
		call.Antigravity = true
		call.RequestID = "call-" + method
		got, err = mcpRequest(t.Context(), bus.Access{Token: "worker"}, call, &receipts)
		if err != nil || got.Token != "worker" || got.Root != "" || got.SessionTitle != "" {
			t.Fatal(got, err)
		}
		got, err = mcpRequest(t.Context(), bus.Access{}, call, &receipts)
		if err != nil || got.Root != "thread:"+id || !got.RequireTitle || method == "delegate" && got.SessionTitle != title {
			t.Fatal(got, err)
		}
		got, err = mcpRequest(t.Context(), bus.Access{}, call, &receipts)
		if err != nil || got.Root != "thread:"+id {
			t.Fatal("lost team on transport retry", got, err)
		}
		call.RequestID = ""
		got, err = mcpRequest(t.Context(), bus.Access{}, call, &receipts)
		if err != nil || got.Root != "http:"+call.SessionID {
			t.Fatal("reused receipt", got, err)
		}
	}
}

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

func TestOpenCodeRootReadsNativeTitleOnDelegate(t *testing.T) {
	home, workspace := t.TempDir(), t.TempDir()
	path := filepath.Join(home, "opencode.db")
	t.Setenv("OPENCODE_DB", path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE session_v2(id TEXT, title TEXT, directory TEXT); INSERT INTO session_v2 VALUES ('ses_root', 'Native planning', ?)", workspace); err != nil {
		t.Fatal(err)
	}
	call := mcptool.Call{Method: "delegate", Workspace: workspace, MainAgent: "OpenCode", NativeSession: "ses_root", SessionID: "transport"}
	req, err := mcpRequest(t.Context(), bus.Access{}, call, &origin.Receipts{})
	if err != nil || req.Root != "http:transport" || req.MainSession != "ses_root" || req.SessionTitle != "Native planning" {
		t.Fatalf("native delegate = %+v, %v", req, err)
	}
	req, err = mcpRequest(t.Context(), bus.Access{Session: "session:named"}, call, &origin.Receipts{})
	if err != nil || req.Root != "session:named" || req.MainSession != "ses_root" {
		t.Fatalf("named route lost: %+v, %v", req, err)
	}
	call.SessionTitle = "Newer metadata"
	req, err = mcpRequest(t.Context(), bus.Access{}, call, &origin.Receipts{})
	if err != nil || req.SessionTitle != call.SessionTitle {
		t.Fatalf("host title lost: %+v, %v", req, err)
	}
}

func TestHostMetadataPreservesWorkerIdentity(t *testing.T) {
	call := mcptool.Call{Workspace: t.TempDir(), Method: "delegate", ThreadID: "thread", SessionTitle: "Source Conversation", MainAgent: "Codex"}
	var receipts origin.Receipts
	got, err := mcpRequest(t.Context(), bus.Access{}, call, &receipts)
	if err != nil || got.SessionTitle != call.SessionTitle || got.MainAgent != call.MainAgent || got.Root != "thread:thread" {
		t.Fatal(got, err)
	}
	got, err = mcpRequest(t.Context(), bus.Access{Token: "worker"}, call, &receipts)
	if err != nil || got.SessionTitle != "" || got.MainAgent != "" || got.Root != "" || got.Token != "worker" {
		t.Fatal(got, err)
	}
}
