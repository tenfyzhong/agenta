package main

import (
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
	"github.com/tenfyzhong/agenta/internal/transport"
)

const (
	endpointMethod = "mcp.endpoint"
	setupMethod    = "mcp.setup"
)

func ownerMethod(method string) bool {
	return method == stopMethod || strings.HasPrefix(method, "mcp.")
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
		return requestOrigin{}, errors.New("this credential is restricted to another workspace. Run agenta mcp setup to configure global access")
	}
	o.directory = directory
	return o, nil
}

func serveMCP(ctx context.Context, listener net.Listener, b *bus.Broker) error {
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
			o, err := mcpOrigin(access, call)
			if err != nil {
				return nil, err
			}
			ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
			defer cancel()
			return dispatch(ctx, b, o.request(call.ThreadID, call.RequestID, method, call.Params))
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

func dispatch(ctx context.Context, b *bus.Broker, q transport.Request) (any, error) {
	return b.Handle(ctx, bus.Request{
		Token: q.Token, Root: q.Root, Directory: q.Directory, Anchor: q.Anchor,
		Method: q.Method, RequestID: q.RequestID, Params: q.Params,
	})
}
