// Package transport carries one local request per Unix socket connection.
// The socket restricts access to the current user. The handler authorizes
// individual requests and should return when its context is canceled.
package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const (
	maxFrameBytes      = 1 << 20
	maxSnapshotBytes   = 32 << 20
	maxConnections     = 64
	ioTimeout          = 5 * time.Second
	handlerTimeout     = 35 * time.Second
	requestTimeout     = handlerTimeout + 2*ioTimeout
	staleSocketTimeout = 250 * time.Millisecond
)

// ErrUnavailable means that no server accepted the connection. The request
// was not sent. A caller may start a local server and try again.
var ErrUnavailable = errors.New("agenta transport unavailable")

type Request struct {
	Team          string          `json:"team,omitempty"`
	Token         string          `json:"token,omitempty"`
	CodexThread   string          `json:"codex_thread,omitempty"`
	ClaudeSession string          `json:"claude_session,omitempty"`
	Root          string          `json:"root,omitempty"`
	Directory     string          `json:"directory,omitempty"`
	Anchor        string          `json:"anchor,omitempty"`
	MainAgent     string          `json:"main_agent,omitempty"`
	MainSession   string          `json:"main_session,omitempty"`
	SessionTitle  string          `json:"session_title,omitempty"`
	Method        string          `json:"method"`
	RequestID     string          `json:"request_id,omitempty"`
	Params        json.RawMessage `json:"params,omitempty"`
}

type Handler func(context.Context, Request) (any, error)

// SnapshotResult opts a read-only response into the larger snapshot limit.
// Requests, errors and ordinary responses retain the original frame limit.
type SnapshotResult struct{ Value any }

type deferredResponse struct {
	result any
	after  func()
}

// AfterResponse runs the callback after the server writes the successful result.
// The callback must return promptly.
func AfterResponse(result any, after func()) any {
	return deferredResponse{result: result, after: after}
}

type response struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Serve handles requests until ctx is canceled. The socket must be an absolute
// path inside an existing directory owned exclusively by the current user.
func Serve(ctx context.Context, socket string, handle Handler) error {
	return ServeUntilIdle(ctx, socket, handle, nil)
}

// ServeUntilIdle consults nextCheck on startup and after each accept timeout.
// A zero delay ends the accept loop only when no connections are in flight.
func ServeUntilIdle(ctx context.Context, socket string, handle Handler, nextCheck func() time.Duration) error {
	if handle == nil {
		return errors.New("transport handler is required")
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := checkSocketDirectory(socket); err != nil {
		return err
	}
	lock, err := lockSocket(socket)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := clearStaleSocket(ctx, socket); err != nil {
		return err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen on transport socket: %w", err)
	}
	listener.SetUnlinkOnClose(false)
	defer func() { _ = listener.Close() }()
	info, err := socketInfo(socket)
	if err != nil {
		return err
	}
	defer func() { _ = removeSameSocket(socket, info) }()
	if err := os.Chmod(socket, 0o600); err != nil {
		return fmt.Errorf("make transport socket private: %w", err)
	}

	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	return acceptRequests(ctx, listener, handle, nextCheck)
}

func acceptRequests(ctx context.Context, listener *net.UnixListener, handle Handler, nextCheck func() time.Duration) error {
	// Check the same context that closes the listener. Its callback can run
	// before cancellation has reached the workers' child context.
	workerCtx, cancel := context.WithCancel(ctx)
	slots := make(chan struct{}, maxConnections)
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()
	var deadline time.Time
	for {
		if nextCheck != nil && (deadline.IsZero() || !time.Now().Before(deadline)) {
			delay := 100 * time.Millisecond
			if len(slots) == 0 {
				delay = nextCheck()
				if delay <= 0 {
					return nil
				}
			}
			deadline = time.Now().Add(delay)
			if err := listener.SetDeadline(deadline); err != nil && ctx.Err() == nil {
				return err
			}
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if nextCheck != nil && errors.Is(err, os.ErrDeadlineExceeded) {
				<-slots
				continue
			}
			return fmt.Errorf("accept transport request: %w", err)
		}
		workers.Go(func() {
			defer func() { <-slots }()
			serveRequest(workerCtx, conn, handle)
		})
	}
}

func serveRequest(serverCtx context.Context, conn net.Conn, handle Handler) {
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(serverCtx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetReadDeadline(time.Now().Add(ioTimeout))
	reader := bufio.NewReader(conn)
	frame, err := readFrame(reader, maxFrameBytes)
	if err != nil {
		if !errors.Is(err, io.EOF) {
			writeResponse(conn, nil, err)
		}
		return
	}
	var req Request
	if err := json.Unmarshal(frame, &req); err != nil || req.Method == "" {
		writeResponse(conn, nil, errors.New("invalid transport request"))
		return
	}

	ctx, cancel := context.WithTimeout(serverCtx, handlerTimeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	_ = conn.SetReadDeadline(deadline)
	// A client keeps both directions open while it waits. A peer close or
	// extra input here ends the request, even while the handler waits.
	go func() {
		_, _ = reader.ReadByte()
		cancel()
	}()
	result, err := handle(ctx, req)
	if err == nil {
		err = ctx.Err()
	}
	if pending, ok := result.(deferredResponse); ok && err == nil {
		if writeResponse(conn, pending.result, nil) && pending.after != nil {
			pending.after()
		}
		return
	}
	writeResponse(conn, result, err)
}

func writeResponse(conn net.Conn, result any, callErr error) bool {
	var reply response
	limit := maxFrameBytes
	if callErr != nil {
		reply.Error = callErr.Error()
		if reply.Error == "" {
			reply.Error = "transport handler failed"
		}
	} else {
		if snapshot, ok := result.(SnapshotResult); ok {
			result, limit = snapshot.Value, maxSnapshotBytes
		}
		data, err := json.Marshal(result)
		if err != nil {
			reply.Error = "cannot encode transport result"
		} else {
			reply.Result = data
		}
	}
	frame, err := encodeFrame(reply, limit)
	if err != nil {
		reply = response{Error: "transport response exceeds the frame limit"}
		frame, _ = encodeFrame(reply, maxFrameBytes)
	}
	_ = conn.SetWriteDeadline(time.Now().Add(ioTimeout))
	n, err := conn.Write(frame)
	return reply.Error == "" && err == nil && n == len(frame)
}

// Call sends one request and returns its raw JSON result. An error after
// connection establishment does not establish whether a request was handled.
func Call(ctx context.Context, socket string, req Request) (json.RawMessage, error) {
	return call(ctx, socket, req, maxFrameBytes)
}

// CallSnapshot allows an atomic view of a team with many completed assignments.
func CallSnapshot(ctx context.Context, socket string, req Request) (json.RawMessage, error) {
	return call(ctx, socket, req, maxSnapshotBytes)
}

func call(ctx context.Context, socket string, req Request, responseLimit int) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	frame, err := encodeFrame(req, maxFrameBytes)
	if err != nil {
		return nil, err
	}
	if err := checkSocketDirectory(socket); err != nil {
		return nil, connectError(err)
	}
	// ListenUnix publishes the socket just before chmod. Wait briefly for
	// startup to finish, without dialing a non-private socket or replaying
	// any request that may already have reached a handler.
	for attempt := 0; ; attempt++ {
		info, err := socketInfo(socket)
		if err != nil {
			return nil, connectError(err)
		}
		if info.Mode().Perm()&0077 == 0 {
			break
		}
		if attempt >= 5 {
			return nil, errors.New("transport socket permissions must be private")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	dialer := net.Dialer{Timeout: ioTimeout}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, callError(ctx, connectError(err))
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if _, err := conn.Write(frame); err != nil {
		return nil, callError(ctx, fmt.Errorf("write transport request: %w", err))
	}
	frame, err = readFrame(bufio.NewReader(conn), responseLimit)
	if err != nil {
		return nil, callError(ctx, fmt.Errorf("read transport response: %w", err))
	}
	var reply response
	if err := json.Unmarshal(frame, &reply); err != nil || (len(reply.Result) == 0) == (reply.Error == "") {
		return nil, errors.New("invalid transport response")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if reply.Error != "" {
		return nil, errors.New(reply.Error)
	}
	return reply.Result, nil
}

func connectError(err error) error {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return err
}

func callError(ctx context.Context, err error) error {
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return err
}

func encodeFrame(value any, limit int) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode transport frame: %w", err)
	}
	if len(data) > limit {
		return nil, errors.New("transport frame exceeds the size limit")
	}
	return append(data, '\n'), nil
}

func readFrame(reader *bufio.Reader, limit int) ([]byte, error) {
	var frame []byte
	for {
		part, err := reader.ReadSlice('\n')
		size := len(frame) + len(part)
		if err == nil {
			size--
		}
		if size > limit {
			return nil, errors.New("transport frame exceeds the size limit")
		}
		switch {
		case err == nil:
			return append(frame, part[:len(part)-1]...), nil
		case errors.Is(err, bufio.ErrBufferFull):
			frame = append(frame, part...)
		case errors.Is(err, io.EOF) && size != 0:
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

func checkSocketDirectory(socket string) error {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || socket == string(filepath.Separator) {
		return errors.New("transport socket path must be absolute and clean")
	}
	info, err := os.Lstat(filepath.Dir(socket))
	if err != nil {
		return fmt.Errorf("inspect transport socket directory: %w", err)
	}
	if !info.IsDir() || !ownedByUser(info) || info.Mode().Perm()&0o077 != 0 {
		return errors.New("transport socket directory must be private and owned by the current user")
	}
	return nil
}

func socketInfo(socket string) (os.FileInfo, error) {
	info, err := os.Lstat(socket)
	if err != nil {
		return nil, fmt.Errorf("inspect transport socket: %w", err)
	}
	if info.Mode().Type() != os.ModeSocket || !ownedByUser(info) {
		return nil, errors.New("transport socket path must name a socket owned by the current user")
	}
	return info, nil
}

func ownedByUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

func lockSocket(socket string) (*os.File, error) {
	path := socket + ".lock"
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open transport lock: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = file.Close()
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect transport lock: %w", err)
	}
	if !info.Mode().IsRegular() || !ownedByUser(info) || info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("transport lock must be a private regular file owned by the current user")
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("acquire transport lock: %w", err)
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) {
		return nil, errors.New("transport lock changed during startup")
	}
	// Keep the lock file on disk across shutdowns so all starters lock the
	// same inode, including starters that already opened the file.
	keep = true
	return file, nil
}

func clearStaleSocket(ctx context.Context, socket string) error {
	info, err := socketInfo(socket)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: staleSocketTimeout}
	conn, err := dialer.DialContext(ctx, "unix", socket)
	if err == nil {
		_ = conn.Close()
		return errors.New("transport socket is already serving")
	}
	// Connection refusal is the only evidence that permits removal. Timeouts,
	// permission errors and replaced paths leave the path intact.
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("cannot verify stale transport socket: %w", err)
	}
	return removeSameSocket(socket, info)
}

func removeSameSocket(socket string, expected os.FileInfo) error {
	current, err := socketInfo(socket)
	if err != nil {
		return err
	}
	if !os.SameFile(expected, current) {
		return errors.New("transport socket changed before removal")
	}
	return os.Remove(socket)
}
