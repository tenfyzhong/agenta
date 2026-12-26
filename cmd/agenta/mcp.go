package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/tenfyzhong/agenta/internal/bus"
	mcptool "github.com/tenfyzhong/agenta/internal/mcp"
	"github.com/tenfyzhong/agenta/internal/transport"
)

const (
	endpointMethod = "mcp.endpoint"
	configMethod   = "mcp.config"
	revokeMethod   = "mcp.revoke"
)

func ownerMethod(method string) bool {
	switch method {
	case stopMethod, endpointMethod, configMethod, revokeMethod:
		return true
	}
	return false
}

// Credentials are provisioned only through the private Unix socket.
func (p localPaths) mcpControl(ctx context.Context, method string, output io.Writer) error {
	q := transport.Request{Method: method}
	if method != endpointMethod {
		o, err := readOrigin()
		if err != nil {
			return err
		}
		if o.token != "" {
			return errors.New("managed workers cannot configure desktop MCP access")
		}
		// The terminal issuing a credential can close before the client connects.
		q.Directory = o.directory
		if strings.HasPrefix(o.fallback, "session:") {
			q.Root = o.fallback
		}
	}
	raw, err := p.call(ctx, q)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(output, string(raw))
	return err
}

func handleMCPControl(ctx context.Context, b *bus.Broker, url string, q transport.Request) (any, error) {
	if q.Token != "" {
		return nil, errors.New("worker credentials do not grant access to MCP configuration")
	}
	switch q.Method {
	case configMethod:
		token, err := b.Grant(ctx, bus.Access{Directory: q.Directory, Session: q.Root})
		if err != nil {
			return nil, err
		}
		return map[string]string{"url": url, "token": token}, nil
	case revokeMethod:
		return map[string]string{"status": "revoked"}, b.Revoke(ctx, q.Directory)
	default:
		return map[string]string{"url": url}, nil
	}
}

func listenMCP() (net.Listener, error) {
	port := os.Getenv("AGENTA_MCP_PORT")
	if port == "" {
		port = "17872"
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, errors.New("AGENTA_MCP_PORT must be a number from 0 to 65535")
	}
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", n))
	if err != nil {
		return nil, fmt.Errorf("listen for MCP (set AGENTA_MCP_PORT to change the port): %w", err)
	}
	return listener, nil
}

func serveMCP(ctx context.Context, listener net.Listener, b *bus.Broker) error {
	handler := mcptool.NewHandler(func(ctx context.Context, token string) mcptool.Handler {
		access, ok := b.Resolve(ctx, token)
		if !ok {
			return nil
		}
		return func(ctx context.Context, sessionID, thread, requestID, method string, params json.RawMessage) (any, error) {
			if ownerMethod(method) || method == "event" || method == "offline" || method == "next" {
				return nil, fmt.Errorf("%q is reserved for local control operations", method)
			}
			o := requestOrigin{token: access.Token, directory: access.Directory, fallback: access.Session}
			if o.token == "" && o.fallback == "" {
				o.fallback = "http:" + sessionID
			}
			ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
			defer cancel()
			return dispatch(ctx, b, o.request(thread, requestID, method, params))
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
