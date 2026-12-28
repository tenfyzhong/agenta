package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/config"
	mcptool "github.com/tenfyzhong/agenta/internal/mcp"
	"github.com/tenfyzhong/agenta/internal/origin"
	"github.com/tenfyzhong/agenta/internal/transport"
)

const (
	endpointMethod = "mcp.endpoint"
	setupMethod    = "mcp.setup"
	originMethod   = "mcp.origin"
)

func dashboardMethod(method string) bool {
	return strings.HasPrefix(method, "dashboard.")
}

func ownerMethod(method string) bool {
	return method == stopMethod || strings.HasPrefix(method, "mcp.") || dashboardMethod(method) || waitMethod(method)
}

// Credentials are provisioned only through the private Unix socket.
func handleMCPControl(ctx context.Context, b *bus.Broker, url string, q transport.Request) (any, error) {
	if q.Token != "" {
		return nil, errors.New("worker credentials do not grant access to MCP configuration")
	}
	switch q.Method {
	case endpointMethod:
		return map[string]string{"url": url}, nil
	case setupMethod:
		access := bus.Access{Session: q.Root}
		var previous string
		if len(q.Params) > 0 {
			if err := json.Unmarshal(q.Params, &previous); err != nil {
				return nil, errors.New("invalid credential request")
			}
			// Never promote a previously issued workspace credential to global access.
			if a, ok := b.Resolve(ctx, previous); ok && a == access {
				return map[string]string{"url": url, "token": previous}, nil
			}
		}
		token, err := b.Grant(ctx, access)
		if err != nil {
			return nil, err
		}
		return map[string]string{"url": url, "token": token}, nil
	default:
		return nil, fmt.Errorf("unknown MCP control method %q", q.Method)
	}
}

func listenMCP() (net.Listener, error) {
	port, err := config.MCPPort()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, fmt.Errorf("listen for MCP (set mcp_port in Agenta's config.toml or AGENTA_MCP_PORT): %w", err)
	}
	return listener, nil
}

func mcpOrigin(access bus.Access, call mcptool.Call) (requestOrigin, error) {
	if access.Token != "" {
		return requestOrigin{token: access.Token}, nil
	}
	o := requestOrigin{directory: access.Directory, fallback: access.Session}
	if o.fallback == "" {
		o.fallback = "http:" + call.SessionID
	}
	if call.Method == "help" || (o.directory != "" && call.Workspace == "") {
		return o, nil
	}
	if !filepath.IsAbs(call.Workspace) {
		return requestOrigin{}, errors.New("set the top-level workspace field to the absolute path of the project directory")
	}
	directory, err := canonicalWorkspace(call.Workspace)
	if err != nil {
		return requestOrigin{}, err
	}
	if o.directory != "" && o.directory != directory {
		return requestOrigin{}, errors.New("this credential is restricted to another workspace. Run agenta setup to configure global access")
	}
	o.directory = directory
	return o, nil
}

func recordOrigin(receipts *origin.Receipts, q transport.Request) (any, error) {
	var r origin.Receipt
	if q.Token != "" || json.Unmarshal(q.Params, &r) != nil {
		return nil, errors.New("invalid origin receipt")
	}
	return struct{}{}, receipts.Add(r)
}

func mcpRequest(ctx context.Context, access bus.Access, call mcptool.Call, receipts *origin.Receipts) (bus.Request, error) {
	o, err := mcpOrigin(access, call)
	if err != nil {
		return bus.Request{}, err
	}
	thread := call.ThreadID
	if o.token == "" && call.Antigravity && call.Method != "help" {
		id, err := receipts.TakeCall(o.directory, call.Method, call.Params, call.SessionID, call.RequestID)
		if err != nil {
			return bus.Request{}, err
		}
		if id != "" {
			if thread != "" && thread != id {
				return bus.Request{}, errors.New("Antigravity conversation does not match the tool request")
			}
			thread = id
		}
	}
	q := o.request(thread, call.RequestID, call.Method, call.Params)
	q.MainAgent, q.MainSession, q.SessionTitle = call.MainAgent, cmp.Or(thread, call.NativeSession), call.SessionTitle
	req := busRequest(ctx, q)
	req.RequireTitle = true
	return req, nil
}

func serveMCP(ctx context.Context, listener net.Listener, b *bus.Broker, receipts *origin.Receipts) error {
	handler := mcptool.NewHandler(func(ctx context.Context, token string) mcptool.Handler {
		access, ok := b.Resolve(ctx, token)
		if !ok {
			return nil
		}
		return func(ctx context.Context, call mcptool.Call) (any, error) {
			method := call.Method
			if ownerMethod(method) || method == "event" || method == "offline" || method == "next" {
				return nil, fmt.Errorf("%q is reserved for local control operations", method)
			}
			req, err := mcpRequest(ctx, access, call, receipts)
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
			defer cancel()
			return b.Handle(ctx, req)
		}
	})
	server := &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	defer handler.Close()
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	err := server.Serve(listener)
	_ = server.Close()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func busRequest(ctx context.Context, q transport.Request) bus.Request {
	req := bus.Request{
		Token: q.Token, Root: q.Root, Directory: q.Directory, Anchor: q.Anchor, RequireTitle: q.Token != "",
		Method: q.Method, RequestID: q.RequestID, Params: q.Params,
	}
	if q.Token == "" {
		req.MainAgent, req.MainSession, req.SessionTitle = q.MainAgent, q.MainSession, q.SessionTitle
		if req.SessionTitle == "" && q.Method == "delegate" && q.MainSession != "" && (q.MainAgent != "" || strings.HasPrefix(q.Root, "thread:")) {
			req.SessionTitle = origin.Title(ctx, q.MainAgent, q.MainSession, q.Directory)
		}
	}
	return req
}
