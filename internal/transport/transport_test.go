package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testTimeout = 3 * time.Second

func testSocket(t *testing.T) string {
	t.Helper()
	// Darwin limits Unix socket paths to 103 bytes. The default temporary
	// directory can already consume much of that space.
	dir, err := os.MkdirTemp("/tmp", "agenta-ipc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "agenta.sock")
}

func runServer(t *testing.T, socket string, handler Handler) context.CancelFunc {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, socket, handler) }()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(testTimeout):
			t.Error("Serve did not stop")
		}
	})

	deadline := time.Now().Add(testTimeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("unix", socket, 25*time.Millisecond)
		if err == nil {
			info, statErr := os.Lstat(socket)
			_ = conn.Close()
			if statErr == nil && info.Mode().Perm() == 0o600 {
				return stop
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("socket did not become ready")
	return stop
}

func TestCallRoundTrip(t *testing.T) {
	socket := testSocket(t)
	req := Request{
		Token: "worker-token", Root: "root-id", Directory: "/project/",
		Anchor: "rex-block", Method: "inbox", RequestID: "request-id",
		Params: json.RawMessage(`{"after":3}`),
	}
	runServer(t, socket, func(_ context.Context, got Request) (any, error) {
		if got.Token != req.Token || got.Root != req.Root ||
			got.Directory != req.Directory || got.Anchor != req.Anchor ||
			got.Method != req.Method || got.RequestID != req.RequestID ||
			string(got.Params) != string(req.Params) {
			return nil, fmt.Errorf("request fields changed: %+v", got)
		}
		return map[string]int{"next": 4}, nil
	})
	got, err := Call(t.Context(), socket, req)
	if err != nil || string(got) != `{"next":4}` {
		t.Fatalf("Call = %s, %v", got, err)
	}
}

func TestClientCancellationReachesHandler(t *testing.T) {
	socket := testSocket(t)
	started := make(chan struct{})
	canceled := make(chan error, 1)
	runServer(t, socket, func(ctx context.Context, _ Request) (any, error) {
		close(started)
		<-ctx.Done()
		canceled <- ctx.Err()
		return nil, ctx.Err()
	})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := Call(ctx, socket, Request{Method: "wait"})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(testTimeout):
		t.Fatal("handler did not start")
	}
	stop()
	for _, check := range []struct {
		name string
		err  <-chan error
	}{{"Call", done}, {"handler", canceled}} {
		select {
		case err := <-check.err:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s returned %v; want context cancellation", check.name, err)
			}
		case <-time.After(testTimeout):
			t.Errorf("%s did not stop", check.name)
		}
	}
}

func TestHandlerErrorsAreNotConnectionErrors(t *testing.T) {
	socket := testSocket(t)
	runServer(t, socket, func(context.Context, Request) (any, error) {
		return nil, errors.New("authorization failed")
	})
	_, err := Call(t.Context(), socket, Request{Method: "inbox"})
	if err == nil || err.Error() != "authorization failed" || errors.Is(err, ErrUnavailable) {
		t.Fatalf("Call error = %v", err)
	}
}

func TestMissingSocketIsUnavailable(t *testing.T) {
	_, err := Call(t.Context(), testSocket(t), Request{Method: "inbox"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Call error = %v; want ErrUnavailable", err)
	}
}

func TestSocketSymlinkIsRejectedAndPreserved(t *testing.T) {
	socket := testSocket(t)
	link := socket + ".link"
	runServer(t, socket, func(context.Context, Request) (any, error) {
		return "ok", nil
	})
	if err := os.Symlink(socket, link); err != nil {
		t.Fatal(err)
	}
	_, err := Call(t.Context(), link, Request{Method: "inbox"})
	if err == nil || errors.Is(err, ErrUnavailable) {
		t.Fatalf("Call error = %v; want an unsafe path error", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	if err := Serve(ctx, link, func(context.Context, Request) (any, error) { return nil, nil }); err == nil {
		t.Fatal("Serve accepted a socket symlink")
	}
	if target, err := os.Readlink(link); err != nil || target != socket {
		t.Fatalf("Readlink = %q, %v", target, err)
	}
}

func TestStartupRejectsSymlinkLock(t *testing.T) {
	socket := testSocket(t)
	target := socket + ".data"
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, socket+".lock"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	if err := Serve(ctx, socket, func(context.Context, Request) (any, error) { return nil, nil }); err == nil {
		t.Fatal("Serve followed a lock file symlink")
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "keep" {
		t.Fatalf("file content = %q, %v", got, err)
	}
}

func TestShutdownPreservesReplacementFile(t *testing.T) {
	socket := testSocket(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, socket, func(context.Context, Request) (any, error) { return "ready", nil })
	}()
	callCtx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	for {
		result, err := Call(callCtx, socket, Request{Method: "inbox"})
		if err == nil && string(result) == `"ready"` {
			break
		}
		if callCtx.Err() != nil {
			t.Fatalf("server was unavailable: %s, %v", result, err)
		}
		time.Sleep(time.Millisecond)
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("server did not stop")
	}
	got, err := os.ReadFile(socket)
	if err != nil || string(got) != "replacement" {
		t.Fatalf("replacement content = %q, %v", got, err)
	}
}

func TestInsecureParentIsRejected(t *testing.T) {
	socket := testSocket(t)
	if err := os.Chmod(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	if err := Serve(ctx, socket, func(context.Context, Request) (any, error) { return nil, nil }); err == nil {
		t.Fatal("Serve accepted a shared socket directory")
	}
	_, err := Call(t.Context(), socket, Request{Method: "inbox"})
	if err == nil || errors.Is(err, ErrUnavailable) {
		t.Fatalf("Call error = %v; want an unsafe directory error", err)
	}
}

func TestActiveUnmanagedSocketIsPreserved(t *testing.T) {
	socket := testSocket(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	before, err := os.Lstat(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	if err := Serve(ctx, socket, func(context.Context, Request) (any, error) { return nil, nil }); err == nil {
		t.Fatal("Serve replaced an active socket")
	}
	after, err := os.Lstat(socket)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("active socket changed: %v", err)
	}
}

func TestRegularFileAtSocketPathIsPreserved(t *testing.T) {
	socket := testSocket(t)
	if err := os.WriteFile(socket, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	if err := Serve(ctx, socket, func(context.Context, Request) (any, error) { return nil, nil }); err == nil {
		t.Fatal("Serve replaced a regular file")
	}
	got, err := os.ReadFile(socket)
	if err != nil || string(got) != "keep" {
		t.Fatalf("file content = %q, %v", got, err)
	}
}

func TestAcceptRequestsReportsUnexpectedListenerClose(t *testing.T) {
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: testSocket(t), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	err = acceptRequests(t.Context(), listener, func(context.Context, Request) (any, error) {
		return nil, errors.New("unexpected request")
	}, nil)
	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("acceptRequests with an active context returned %v, want net.ErrClosed", err)
	}
}

func TestConcurrentStartupReclaimsStaleSocketOnce(t *testing.T) {
	socket := testSocket(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := os.Chmod(socket, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Call(t.Context(), socket, Request{Method: "inbox"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Call on stale socket = %v; want ErrUnavailable", err)
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	launch := make(chan struct{})
	results := make(chan error, 2)
	var servers sync.WaitGroup
	for range 2 {
		servers.Go(func() {
			<-launch
			results <- Serve(ctx, socket, func(context.Context, Request) (any, error) { return "ready", nil })
		})
	}
	defer servers.Wait()
	defer stop()
	close(launch)
	select {
	case err := <-results:
		if err == nil {
			t.Fatal("competing server did not report the socket conflict")
		}
	case <-time.After(testTimeout):
		t.Fatal("both competing servers are still running")
	}
	callCtx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	for {
		response, err := Call(callCtx, socket, Request{Method: "inbox"})
		if err == nil && string(response) == `"ready"` {
			break
		}
		if callCtx.Err() != nil {
			t.Fatalf("winning server was unavailable: %s, %v", response, err)
		}
		time.Sleep(time.Millisecond)
	}
	stop()
	select {
	case err := <-results:
		if err != nil {
			t.Errorf("winning server did not stop cleanly: %v", err)
		}
	case <-time.After(testTimeout):
		t.Fatal("winning server did not stop")
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stopped socket was not cleaned up: %v", err)
	}
}

func TestOversizeRequestIsRejectedBeforeHandler(t *testing.T) {
	socket := testSocket(t)
	runServer(t, socket, func(context.Context, Request) (any, error) {
		t.Error("oversize request reached the handler")
		return nil, nil
	})
	conn, err := net.DialTimeout("unix", socket, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(conn, `{"method":"inbox","params":"%s"}`+"\n", strings.Repeat("x", 1024*1024))
	var reply struct {
		Error string
	}
	if err := json.NewDecoder(conn).Decode(&reply); err != nil || reply.Error == "" {
		t.Fatalf("oversize request reply = %+v, %v", reply, err)
	}
}

func TestOversizeResponseReturnsError(t *testing.T) {
	socket := testSocket(t)
	runServer(t, socket, func(context.Context, Request) (any, error) {
		return strings.Repeat("x", 1024*1024), nil
	})
	got, err := Call(t.Context(), socket, Request{Method: "inbox"})
	if err == nil || len(got) != 0 || errors.Is(err, ErrUnavailable) {
		t.Fatalf("Call = %s, %v; want a response size error", got, err)
	}
}

func TestLargeSnapshotRequiresExplicitOptInOnBothSides(t *testing.T) {
	socket := testSocket(t)
	body := strings.Repeat("x", maxFrameBytes+10)
	runServer(t, socket, func(_ context.Context, req Request) (any, error) {
		if req.Method == "large" {
			return SnapshotResult{Value: body}, nil
		}
		return body, nil
	})
	if _, err := Call(t.Context(), socket, Request{Method: "large"}); err == nil {
		t.Fatal("normal client accepted a large response")
	}
	if _, err := CallSnapshot(t.Context(), socket, Request{Method: "normal"}); err == nil {
		t.Fatal("normal method wrote a large response")
	}
	raw, err := CallSnapshot(t.Context(), socket, Request{Method: "large"})
	if err != nil || string(raw) != `"`+body+`"` {
		t.Fatalf("snapshot length %d, err %v", len(raw), err)
	}
}

func TestClientWaitsForPrivateSocketAtStartup(t *testing.T) {
	socket := testSocket(t)
	runServer(t, socket, func(context.Context, Request) (any, error) { return "ready", nil })
	if err := os.Chmod(socket, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := Call(t.Context(), socket, Request{Method: "check"}); err == nil || errors.Is(err, ErrUnavailable) {
		t.Fatalf("permission check: %v", err)
	}
	// Reproduce the mode before the server finishes chmod after ListenUnix.
	done := make(chan error, 1)
	go func() {
		time.Sleep(10 * time.Millisecond)
		done <- os.Chmod(socket, 0600)
	}()
	got, err := Call(t.Context(), socket, Request{Method: "check"})
	if chmodErr := <-done; chmodErr != nil {
		t.Fatal(chmodErr)
	}
	if err != nil || string(got) != "\"ready\"" {
		t.Fatalf("startup: %s %v", got, err)
	}
}

func TestIdleCheckDrainsActiveRequests(t *testing.T) {
	socket := testSocket(t)
	ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
	defer cancel()
	done := make(chan error, 1)
	entered := make(chan struct{})
	finish := make(chan struct{})
	active := false
	go func() {
		done <- ServeUntilIdle(ctx, socket, func(c context.Context, q Request) (any, error) {
			close(entered)
			select {
			case <-finish:
				return "done", nil
			case <-c.Done():
				return nil, c.Err()
			}
		}, func() time.Duration {
			if active {
				return 0
			}
			active = true
			return 100 * time.Millisecond
		})
	}()
	result := make(chan error, 1)
	go func() {
		for {
			_, err := Call(ctx, socket, Request{Method: "wait"})
			if errors.Is(err, ErrUnavailable) && ctx.Err() == nil {
				time.Sleep(time.Millisecond)
				continue
			}
			result <- err
			return
		}
	}()
	select {
	case <-entered:
	case err := <-result:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-done:
		t.Fatalf("shutdown during request: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(finish)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || ctx.Err() != nil {
		t.Fatal(err, ctx.Err())
	}
}
