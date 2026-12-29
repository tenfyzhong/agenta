package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tenfyzhong/agenta/internal/adapter/extensions"
	"github.com/tenfyzhong/agenta/internal/adapter/native"
	"github.com/tenfyzhong/agenta/internal/adapter/options"
	"github.com/tenfyzhong/agenta/internal/adapter/rex"
	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/config"
	"github.com/tenfyzhong/agenta/internal/delivery"
	"github.com/tenfyzhong/agenta/internal/origin"
	"github.com/tenfyzhong/agenta/internal/transport"
	"github.com/tenfyzhong/agenta/internal/workspace"
)

type host struct {
	home, binary, socket string
	launch               func(context.Context, rex.Launch) (string, string, error)
	dashboard            func(ctx context.Context, session, team, dir, executable, home string) error
}

func (h host) Prepare(ctx context.Context, l bus.Launch, commits []string) (string, string, error) {
	dir, err := workspace.PrepareNamed(ctx, l.Root, l.Team, l.Member, l.Mode, l.Title)
	if err != nil {
		return "", "", err
	}
	if l.Mode == "read" {
		if len(commits) == 0 {
			baseline, err := workspace.ReadBaseline(ctx, dir)
			return dir, baseline, err
		}
		head, err := workspace.Check(ctx, dir, l.Mode, commits)
		if err != nil {
			return "", "", err
		}
		baseline, err := workspace.ReadBaseline(ctx, dir)
		if err != nil {
			return "", "", err
		}
		current, err := workspace.Check(ctx, dir, l.Mode, nil)
		if err != nil {
			return "", "", err
		}
		if current != head {
			return "", "", errors.New("checkout changed while preparing the read task")
		}
		return dir, baseline, nil
	}
	if l.SyncFrom != "" {
		if err := workspace.SyncWorker(ctx, l.Root, dir, l.SyncBranch, l.SyncFrom, l.SyncTo); err != nil {
			return "", "", err
		}
	}
	base, err := workspace.Check(ctx, dir, l.Mode, commits)
	return dir, base, err
}
func (host) Target(ctx context.Context, dir string) (string, string, error) {
	return workspace.WriteTarget(ctx, dir)
}
func (host) Integrate(ctx context.Context, dir, branch, base string, commits []string) (workspace.Integration, error) {
	return workspace.Rebase(ctx, dir, branch, base, commits)
}
func (host) Contains(ctx context.Context, dir, branch, base, commit string) error {
	return workspace.Contains(ctx, dir, branch, base, commit)
}

func (h host) Verify(ctx context.Context, dir, mode, base string) (string, error) {
	if mode == "read" {
		return "", workspace.VerifyRead(ctx, dir, base)
	}
	return workspace.Verify(ctx, dir, mode, base)
}
func (h host) Wake(ctx context.Context, provider, session, prompt string) error {
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return native.Wake(bounded, provider, session, prompt)
}
func (h host) WakeRoot(ctx context.Context, agent, session, prompt string) error {
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return native.WakeRoot(bounded, agent, session, prompt)
}
func (h host) Alive(ctx context.Context, block string) (bool, error) { return rex.Alive(ctx, block) }

func (host) WorkerPaneSession(ctx context.Context, block string, pid int, previousSession string) (string, error) {
	return rex.WorkerPaneSession(ctx, block, pid, previousSession)
}

type ticketData struct {
	Provider, Mode, Token, Prompt, Socket, Dir string
	PaneProof                                  string
	Model, Effort, Profile                     string
}

func (host) CloseWorker(ctx context.Context, session, block string) error {
	err := rex.CloseWorker(ctx, session, block)
	if errors.Is(err, rex.ErrWorkerMoved) {
		// The pane no longer belongs to this session. Never chase it.
		return nil
	}
	return err
}

// The scheduler serializes Start and CleanupSession, but dashboard opens
// run asynchronously. Register each open before returning from Start so a
// fast worker exit cannot let cleanup overtake it.
var dashboardOpens sync.Map // Rex session ID -> chan struct{}

func (host) CleanupSession(ctx context.Context, session, team string, workers []string) (bool, error) {
	if done, ok := dashboardOpens.Load(session); ok {
		select {
		case <-done.(chan struct{}):
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return rex.CleanupSession(ctx, session, team, workers)
}

func (host) DestroyEmptySession(ctx context.Context, session string) (bool, error) {
	return rex.DestroyEmptySession(ctx, session)
}

func (h host) Rename(ctx context.Context, block, title string) error {
	return rex.Rename(ctx, block, title)
}

// Start transfers the provider name and credential in a one-shot ticket.
// Let the worker's shell resolve the name, even when it is on the service PATH.
func (h host) Start(ctx context.Context, l bus.Launch) (string, string, error) {
	data, err := json.Marshal(ticketData{
		Provider: l.Provider, Mode: l.Mode, Token: l.Token,
		PaneProof: l.PaneProof,
		Model:     l.Model, Effort: l.Effort, Profile: l.Profile,
		Prompt: l.Prompt, Socket: h.socket, Dir: l.Dir,
	})
	if err != nil {
		return "", "", err
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	key := hex.EncodeToString(nonce[:])
	path := filepath.Join(h.home, "ticket-"+key)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", "", err
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err = errors.Join(err, closeErr); err != nil {
		_ = os.Remove(path)
		return "", "", err
	}
	args := []string{"/usr/bin/env", "AGENTA_HOME=" + h.home, h.binary, "worker", key}
	bounded, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	block, session, err := h.launch(bounded, rex.Launch{
		Team: cmp.Or(l.TeamTitle, l.SessionTitle), Member: l.Title, Dir: l.Dir, Session: l.RexSession, Anchor: l.Anchor, Index: l.Index, Argv: args,
	})
	if err != nil {
		_ = os.Remove(path)
	} else if (l.Index == 0 || l.RexSession != session) && h.dashboard != nil {
		// A new round can reuse a session that still has user tabs. Never delay
		// recording the worker's block or retry its launch on a viewer error.
		h.queueDashboard(ctx, session, l.Team, l.Root)
	}
	return block, session, err
}

func (h host) queueDashboard(ctx context.Context, session, team, dir string) {
	done := make(chan struct{})
	previous, queued := dashboardOpens.Swap(session, done)
	go func() {
		defer dashboardOpens.CompareAndDelete(session, done)
		defer close(done)
		if queued {
			<-previous.(chan struct{})
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := h.dashboard(ctx, session, team, dir, h.binary, h.home); err != nil && ctx.Err() != context.Canceled {
			log.Printf("open dashboard: %v", err)
		}
	}()
}

func claim(home, key string) (ticketData, error) {
	var t ticketData
	if _, e := hex.DecodeString(key); len(key) != 32 || e != nil {
		return t, errors.New("invalid launch ticket")
	}
	path := filepath.Join(home, "ticket-"+key)
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return t, e
	}
	defer func() { _ = f.Close() }()
	if err := os.Remove(path); err != nil {
		return t, err
	}
	info, e := f.Stat()
	if e != nil {
		return t, e
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || time.Since(info.ModTime()) > time.Minute {
		return t, errors.New("expired or insecure launch ticket")
	}
	e = json.NewDecoder(f).Decode(&t)
	return t, e
}
func runWorker(ctx context.Context, home, key string) error {
	t, err := claim(home, key)
	if err != nil {
		return err
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = transport.Call(c, t.Socket, transport.Request{Token: t.Token, Method: "offline"})
	}()
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	cmd, err := workerCommand(t, binary)
	if err != nil {
		return err
	}
	cleanup, err := prepareWorkerSettings(cmd, home, t.Provider, t.Dir)
	if err != nil {
		return err
	}
	defer cleanup()
	// Rex hangs up the terminal on block.close. Let the wrapper reap its
	// shell and remove temporary settings even when the pane disappears.
	hangup := make(chan os.Signal, 1)
	signal.Notify(hangup, syscall.SIGHUP)
	defer signal.Stop(hangup)
	if block := os.Getenv("REX_BLOCK"); block != "" && t.PaneProof != "" {
		registration, cancel := context.WithCancel(ctx)
		defer cancel()
		go registerRexWorkerPane(registration, t, block)
	}
	return runInShell(cmd, t, binary, home)
}

// Start can finish while the wrapper comes up. Wait asynchronously for the
// recorded pane, asking Rex to verify it only if the daemon lost the reply.
func registerRexWorkerPane(ctx context.Context, t ticketData, block string) {
	ctx, stop := context.WithTimeout(ctx, 45*time.Second)
	defer stop()
	raw, err := json.Marshal(struct {
		Block string `json:"block"`
		PID   int    `json:"pid"`
		Proof string `json:"proof"`
	}{Block: block, PID: os.Getpid(), Proof: t.PaneProof})
	if err != nil {
		return
	}
	req := transport.Request{Token: t.Token, Method: "worker.pane", Params: raw}
	for delay := 100 * time.Millisecond; ; delay = min(delay*2, 5*time.Second) {
		bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
		data, err := transport.Call(bounded, t.Socket, req)
		cancel()
		if err != nil {
			if !errors.Is(err, transport.ErrUnavailable) && !errors.Is(err, context.DeadlineExceeded) &&
				!errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) &&
				!errors.Is(err, syscall.ECONNRESET) && !errors.Is(err, syscall.EPIPE) {
				return
			}
		} else {
			var reply struct{ Status string }
			if err := json.Unmarshal(data, &reply); err != nil || reply.Status != "pending" {
				return
			}
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func prepareWorkerSettings(cmd *providerCommand, home, provider, dir string) (func(), error) {
	if provider != "agy" && provider != "antigravity" {
		return func() {}, nil
	}
	path, err := native.WorkerSettings(home, dir)
	if err != nil {
		return nil, err
	}
	cmd.Args = append([]string{cmd.Args[0], "--settings", path}, cmd.Args[1:]...)
	return func() { _ = os.Remove(path) }, nil
}

type providerCommand struct {
	Args []string
}

func workerCommand(t ticketData, binary string) (*providerCommand, error) {
	var args []string
	var err error
	switch t.Provider {
	case "pi", "omp", "opencode":
		args, err = extensions.Command(t.Provider, t.Provider, t.Prompt, t.Mode)
	default:
		args, err = native.Command(t.Provider, binary, t.Prompt, t.Mode)
		if err == nil && t.Dir != "" {
			var trust []string
			trust, err = native.TrustArgs(t.Provider, t.Dir)
			if err == nil && len(trust) > 0 {
				if sep := slices.Index(args, "--"); sep >= 0 {
					args = slices.Insert(args, sep, trust...)
				} else {
					args = slices.Insert(args, 1, trust...)
				}
			}
		}
	}
	if err != nil {
		return nil, err
	}
	flags, err := options.Args(args[0], t.Model, t.Effort, t.Profile)
	if err != nil {
		return nil, err
	}
	return &providerCommand{Args: slices.Insert(args, 1, flags...)}, nil
}

func hook(provider string, input io.Reader, out io.Writer, send func(string, json.RawMessage) (json.RawMessage, error)) error {
	if os.Getenv("AGENTA_TOKEN") == "" {
		return nil
	}
	var reply struct{ Status string }
	err := relay(provider, input, func(method string, params json.RawMessage) error {
		raw, err := send(method, params)
		if err != nil {
			return err
		}
		if provider == "agy" {
			return json.Unmarshal(raw, &reply)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if reply.Status == "continue" {
		return json.NewEncoder(out).Encode(map[string]string{"decision": "continue", "reason": "Finish this Agenta delivery. Run agenta call receive if needed. Pass the event id as delivery to agenta call complete with summary and verification, or to agenta call block with text. Reuse any verified work from this delivery."})
	}
	_, err = fmt.Fprintln(out, "{}")
	return err
}
func relay(provider string, input io.Reader, send func(string, json.RawMessage) error) error {
	var ev native.Event
	var err error
	if provider == "event" {
		err = json.NewDecoder(io.LimitReader(input, 2<<20)).Decode(&ev)
	} else {
		ev, err = native.Decode(provider, input)
	}
	if err != nil {
		return err
	}
	if ev.Kind == "ignore" {
		return nil
	}
	// No manual input, private transcript or unrelated hook fields are persisted.
	if id, _ := delivery.Parse(ev.Text); ev.Kind == "start" && id == "" {
		ev.Text = ""
	}
	fields := map[string]any{"kind": ev.Kind, "session": ev.Session, "turn": ev.Turn, "text": ev.Text}
	if ev.ContinuationActive {
		fields["continuation_active"] = true
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return send("event", raw)
}

// CLI callers wait for the entire startup. A competing daemon can give up
// early if a listener exists, but must allow for SQLite closing after unlink.
func lockDaemonFile(ctx context.Context, file *os.File, socket string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !privateOwner(info) {
		return errors.New("the Agenta lock must be a private regular file owned by the current user")
	}
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		if socket != "" {
			if _, statErr := os.Lstat(socket); !errors.Is(statErr, os.ErrNotExist) {
				return fmt.Errorf("service already running: %w", err)
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func serve(ctx context.Context, home, socket string) error {
	// Lock before opening SQLite so concurrent auto-starters never run recovery.
	f, err := os.OpenFile(filepath.Join(home, "service.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	lockCtx, cancelLock := context.WithTimeout(ctx, 3*time.Second)
	err = lockDaemonFile(lockCtx, f, socket)
	cancelLock()
	if err != nil {
		return fmt.Errorf("acquire service lock: %w", err)
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	settings, err := config.Load()
	if err != nil {
		return err
	}
	timeout := cmp.Or(settings.IdleTimeout, config.DefaultIdleTimeout)
	started := time.Now()
	h := host{home: home, binary: binary, socket: socket, launch: rex.Start}
	if !settings.DisableDashboard {
		h.dashboard = rex.OpenDashboard
	}
	engine, err := bus.Open(filepath.Join(home, "bus.sqlite"), h)
	if err != nil {
		return err
	}
	defer func() { _ = engine.Close() }()
	stopToken, err := publishStopCredential(home)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(filepath.Join(home, stopTokenName)) }()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		engine.Run(ctx, func(err error) {
			if ctx.Err() == nil {
				log.Printf("scheduler: %v", err)
			}
		})
	}()
	err = transport.ServeUntilIdle(ctx, socket, func(ctx context.Context, q transport.Request) (any, error) {
		if q.Method == stopMethod {
			return authorizeStop(q.Token, stopToken, cancel)
		}
		if q.Method == daemonStatusMethod {
			if q.Token != "" {
				return nil, errWorkerDashboard
			}
			return daemonStatus{Running: true, PID: os.Getpid(), Version: version, Started: started.UTC().Format(time.RFC3339Nano), IdleTimeout: timeout.String()}, nil
		}
		defer engine.Touch()
		if dashboardMethod(q.Method) {
			return dashboardRequest(ctx, engine, q)
		}
		if waitMethod(q.Method) {
			return waitRequest(ctx, engine, q)
		}
		return engine.Handle(ctx, busRequest(ctx, q))
	}, func() time.Duration { return engine.IdleDelay(ctx, timeout) })
	cancel()
	<-stopped
	return err
}

func dashboardMethod(method string) bool {
	return strings.HasPrefix(method, "dashboard.")
}

func ownerMethod(method string) bool {
	return method == stopMethod || method == daemonStatusMethod || dashboardMethod(method) || waitMethod(method)
}

func busRequest(ctx context.Context, q transport.Request) bus.Request {
	req := bus.Request{
		Token: q.Token, CodexThread: q.CodexThread, ClaudeSession: q.ClaudeSession,
		Root: q.Root, Directory: q.Directory, Anchor: q.Anchor, RequireTitle: q.Token != "",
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
