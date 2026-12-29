package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tenfyzhong/agenta/internal/transport"
	"golang.org/x/mod/semver"
)

func (p localPaths) call(ctx context.Context, request transport.Request) (json.RawMessage, error) {
	return p.callWithAutostart(ctx, request, p.start)
}

type startDaemon func(ctx context.Context, replace bool) error

func (p localPaths) callWithAutostart(ctx context.Context, request transport.Request, start startDaemon) (json.RawMessage, error) {
	// Workers never upgrade the daemon. Avoid writing the owner's startup
	// lock unless no server accepted the connection and startup is needed.
	if request.Token != "" {
		result, err := transport.Call(ctx, p.socket, request)
		if !errors.Is(err, transport.ErrUnavailable) {
			return result, err
		}
	}
	for attempt := 0; ; attempt++ {
		if err := p.ensureDaemon(ctx, request.Token == "", start); err != nil {
			return nil, err
		}
		// An idle shutdown can race the probe. Only retry if no server
		// accepted the connection, never after sending a business request.
		result, err := transport.Call(ctx, p.socket, request)
		if attempt > 0 || !errors.Is(err, transport.ErrUnavailable) {
			return result, err
		}
	}
}

// Serialize the probe and any replacement across CLI processes, but release
// the lock before sending potentially long-running requests (wait, receive).
func (p localPaths) ensureDaemon(ctx context.Context, owner bool, start startDaemon) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	lock, err := os.OpenFile(filepath.Join(p.home, "startup.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return fmt.Errorf("open daemon startup lock: %w", err)
	}
	defer lock.Close()
	if err := lockDaemonFile(ctx, lock, ""); err != nil {
		return fmt.Errorf("lock daemon startup: %w", err)
	}
	state, err := p.status(ctx)
	if err != nil && !errors.Is(err, transport.ErrUnavailable) {
		return err
	}
	replace := err == nil
	if replace && (!owner || !needsUpgrade(state, version)) {
		return nil
	}
	if err := start(ctx, replace); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for Agenta daemon. See daemon.log in the Agenta home directory: %w", ctx.Err())
		case <-time.After(30 * time.Millisecond):
			state, err = p.status(ctx)
			if errors.Is(err, transport.ErrUnavailable) {
				continue
			}
			if err == nil && owner && needsUpgrade(state, version) {
				return fmt.Errorf("Agenta daemon still runs %s after starting %s", state.Version, version)
			}
			return err
		}
	}
}

func classifyVersion(version string) (canonical string, dev bool) {
	v := "v" + strings.TrimPrefix(version, "v")
	return v, version == "dev" || strings.HasPrefix(semver.Build(v), "+dev.")
}

func needsUpgrade(state daemonStatus, client string) bool {
	current, currentDev := classifyVersion(state.Version)
	target, targetDev := classifyVersion(client)
	if currentDev != targetDev {
		return false
	}
	if targetDev {
		// Commit IDs do not indicate build order, and the same commit can be rebuilt.
		started, err := time.Parse(time.RFC3339Nano, state.Started)
		if err != nil {
			return false
		}
		binary, err := os.Executable()
		if err != nil {
			return false
		}
		info, err := os.Stat(binary)
		return err == nil && info.ModTime().After(started) && !info.ModTime().After(time.Now())
	}
	return semver.IsValid(current) && semver.IsValid(target) && semver.Compare(target, current) > 0
}

// Older clients do not participate in startup.lock. Pin the stop credential
// before rechecking the version so we cannot stop a newer replacement.
func (p localPaths) stopForUpgrade(ctx context.Context) (launch bool, err error) {
	token, err := readStopCredential(filepath.Join(p.home, stopTokenName))
	if err != nil {
		return false, err
	}
	state, err := p.status(ctx)
	if errors.Is(err, transport.ErrUnavailable) {
		return true, nil
	}
	if err != nil || !needsUpgrade(state, version) {
		return false, err
	}
	previous, err := os.Lstat(p.socket)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if err := p.requestStop(ctx, token); err != nil && !errors.Is(err, transport.ErrUnavailable) {
		return false, err
	}
	// The stop reply precedes cancellation. Let the old listener unlink
	// its socket before starting a successor, which waits for service.lock.
	for {
		current, err := os.Lstat(p.socket)
		if errors.Is(err, os.ErrNotExist) || err == nil && !os.SameFile(previous, current) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
