package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/tenfyzhong/agenta/internal/transport"
)

const (
	stopMethod    = "stop"
	stopTokenName = "stop.token"
)

func publishStopCredential(home string) (string, error) {
	secret := rand.Text()
	temp, err := os.CreateTemp(home, ".stop-")
	if err != nil {
		return "", fmt.Errorf("create daemon stop credential: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	_, err = io.WriteString(temp, secret)
	if err := errors.Join(err, temp.Close()); err != nil {
		return "", fmt.Errorf("write daemon stop credential: %w", err)
	}
	if err := os.Rename(temp.Name(), filepath.Join(home, stopTokenName)); err != nil {
		return "", fmt.Errorf("publish daemon stop credential: %w", err)
	}
	return secret, nil
}

func authorizeStop(token, secret string, cancel func()) (any, error) {
	if subtle.ConstantTimeCompare([]byte(token), []byte(secret)) != 1 {
		return nil, errors.New("invalid daemon stop credential")
	}
	return transport.AfterResponse("stopped", cancel), nil
}

func (p localPaths) stop(ctx context.Context, output io.Writer) error {
	if _, err := os.Lstat(p.socket); errors.Is(err, os.ErrNotExist) {
		_, err := fmt.Fprintln(output, "Agenta daemon is not running.")
		return err
	} else if err != nil {
		return fmt.Errorf("inspect Agenta daemon socket: %w", err)
	}

	token, err := readStopCredential(filepath.Join(p.home, stopTokenName))
	if err != nil {
		return err
	}
	err = p.requestStop(ctx, token)
	if errors.Is(err, transport.ErrUnavailable) {
		_, err := fmt.Fprintln(output, "Agenta daemon is not running.")
		return err
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(output, "Agenta daemon stop acknowledged.")
	return err
}

func (p localPaths) requestStop(ctx context.Context, token string) error {
	_, err := transport.Call(ctx, p.socket, transport.Request{Method: stopMethod, Token: token})
	return err
}

func readStopCredential(path string) (string, error) {
	const maxStopCredentialSize = 128
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("open Agenta daemon stop credential: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("inspect Agenta daemon stop credential: %w", err)
	}
	if !info.Mode().IsRegular() || !privateOwner(info) {
		return "", errors.New("the Agenta daemon stop credential must be a private regular file owned by the current user")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStopCredentialSize+1))
	if err != nil {
		return "", fmt.Errorf("read Agenta daemon stop credential: %w", err)
	}
	if len(data) == 0 || len(data) > maxStopCredentialSize {
		return "", errors.New("invalid Agenta daemon stop credential")
	}
	return string(data), nil
}
