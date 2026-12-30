package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/transport"
)

func startStatusServer(t *testing.T, reply func() daemonStatus) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "home")
	local, err := resolveLocalPaths(home)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- transport.Serve(ctx, local.socket, func(ctx context.Context, q transport.Request) (any, error) {
			if q.Method == daemonStatusMethod {
				return reply(), nil
			}
			return nil, nil
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-served
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := local.status(ctx); err == nil {
			return home
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("status server did not become ready")
	return ""
}

func withLocalZone(t *testing.T, loc *time.Location) {
	t.Helper()
	prev := time.Local
	time.Local = loc
	t.Cleanup(func() {
		time.Local = prev
	})
}

func TestShowDaemonStatusFormatsLocalTime(t *testing.T) {
	const rawStarted = "2026-12-30T13:59:24.896646Z"
	wantInstant, err := time.Parse(time.RFC3339Nano, rawStarted)
	if err != nil {
		t.Fatal(err)
	}
	home := startStatusServer(t, func() daemonStatus {
		return daemonStatus{
			Running:     true,
			PID:         1234,
			Version:     "0.2.0",
			Started:     rawStarted,
			IdleTimeout: "30m0s",
		}
	})

	for _, tc := range []struct {
		name     string
		loc      *time.Location
		wantText string
		wantJSON string
	}{
		{
			name:     "positive offset",
			loc:      time.FixedZone("CST", 8*3600),
			wantText: "Started       2026-12-30 21:59:24 +08:00\n",
			wantJSON: "2026-12-30T21:59:24.896646+08:00",
		},
		{
			name:     "negative offset",
			loc:      time.FixedZone("EST", -5*3600),
			wantText: "Started       2026-12-30 08:59:24 -05:00\n",
			wantJSON: "2026-12-30T08:59:24.896646-05:00",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withLocalZone(t, tc.loc)

			var textOut bytes.Buffer
			if err := showDaemonStatus(t.Context(), home, false, &textOut); err != nil {
				t.Fatalf("showDaemonStatus text: %v", err)
			}
			if !strings.Contains(textOut.String(), tc.wantText) {
				t.Fatalf("text output = %q, want substring %q", textOut.String(), tc.wantText)
			}

			var jsonOut bytes.Buffer
			if err := showDaemonStatus(t.Context(), home, true, &jsonOut); err != nil {
				t.Fatalf("showDaemonStatus json: %v", err)
			}
			var got daemonStatus
			if err := json.Unmarshal(jsonOut.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal json %q: %v", jsonOut.String(), err)
			}
			if got.Started != tc.wantJSON {
				t.Fatalf("json started = %q, want %q", got.Started, tc.wantJSON)
			}
			parsed, err := time.Parse(time.RFC3339Nano, got.Started)
			if err != nil {
				t.Fatalf("parse json started %q: %v", got.Started, err)
			}
			if !parsed.Equal(wantInstant) {
				t.Fatalf("parsed instant = %v, want %v", parsed, wantInstant)
			}
		})
	}
}

func TestShowDaemonStatusPreservesInvalidOrEmptyStarted(t *testing.T) {
	withLocalZone(t, time.FixedZone("CST", 8*3600))
	for _, raw := range []string{"not-a-timestamp", ""} {
		t.Run("raw="+raw, func(t *testing.T) {
			home := startStatusServer(t, func() daemonStatus {
				return daemonStatus{
					Running:     true,
					PID:         42,
					Version:     "0.2.0",
					Started:     raw,
					IdleTimeout: "30m0s",
				}
			})

			var textOut bytes.Buffer
			if err := showDaemonStatus(t.Context(), home, false, &textOut); err != nil {
				t.Fatalf("showDaemonStatus text: %v", err)
			}
			wantLine := "Started       " + raw + "\n"
			if !strings.Contains(textOut.String(), wantLine) {
				t.Fatalf("text output = %q, want substring %q", textOut.String(), wantLine)
			}

			var jsonOut bytes.Buffer
			if err := showDaemonStatus(t.Context(), home, true, &jsonOut); err != nil {
				t.Fatalf("showDaemonStatus json: %v", err)
			}
			var got daemonStatus
			if err := json.Unmarshal(jsonOut.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal json %q: %v", jsonOut.String(), err)
			}
			if got.Started != raw {
				t.Fatalf("json started = %q, want %q", got.Started, raw)
			}
		})
	}
}
