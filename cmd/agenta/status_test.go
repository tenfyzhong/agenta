package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tenfyzhong/agenta/internal/transport"
)

func startStatusServer(t *testing.T, reply func() daemonStatus) string {
	t.Helper()
	// Keep the socket path short enough to avoid the /tmp fallback so cleanup
	// removes bus.sock.lock along with the test directory.
	root, err := os.MkdirTemp("/tmp", "agenta-st-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(root)
	})
	home := filepath.Join(root, "h")
	local, err := resolveLocalPaths(home)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(local.socket) != local.home {
		t.Fatalf("socket %q escaped test home %q", local.socket, local.home)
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

func TestFormatDaemonStarted(t *testing.T) {
	const rawUTC = "2026-12-30T13:59:24.896646Z"
	wantInstant, err := time.Parse(time.RFC3339Nano, rawUTC)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		raw      string
		loc      *time.Location
		wantText string
		wantJSON string
	}{
		{
			name:     "positive offset",
			raw:      rawUTC,
			loc:      time.FixedZone("CST", 8*3600),
			wantText: "2026-12-30 21:59:24 +08:00",
			wantJSON: "2026-12-30T21:59:24.896646+08:00",
		},
		{
			name:     "negative offset",
			raw:      rawUTC,
			loc:      time.FixedZone("EST", -5*3600),
			wantText: "2026-12-30 08:59:24 -05:00",
			wantJSON: "2026-12-30T08:59:24.896646-05:00",
		},
		{
			name:     "utc zone",
			raw:      rawUTC,
			loc:      time.UTC,
			wantText: "2026-12-30 13:59:24 +00:00",
			wantJSON: "2026-12-30T13:59:24.896646Z",
		},
		{
			name:     "offset input to another offset",
			raw:      "2026-12-30T21:59:24.896646+08:00",
			loc:      time.FixedZone("EST", -5*3600),
			wantText: "2026-12-30 08:59:24 -05:00",
			wantJSON: "2026-12-30T08:59:24.896646-05:00",
		},
		{
			name:     "nil location uses time.Local",
			raw:      rawUTC,
			loc:      nil,
			wantText: wantInstant.In(time.Local).Format(statusTimeLayout),
			wantJSON: wantInstant.In(time.Local).Format(time.RFC3339Nano),
		},
		{
			name:     "invalid timestamp preserved",
			raw:      "not-a-timestamp",
			loc:      time.FixedZone("CST", 8*3600),
			wantText: "not-a-timestamp",
			wantJSON: "not-a-timestamp",
		},
		{
			name:     "empty timestamp preserved",
			raw:      "",
			loc:      time.FixedZone("CST", 8*3600),
			wantText: "",
			wantJSON: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatDaemonStarted(tc.raw, statusTimeLayout, tc.loc); got != tc.wantText {
				t.Fatalf("text format = %q, want %q", got, tc.wantText)
			}
			gotJSON := formatDaemonStarted(tc.raw, time.RFC3339Nano, tc.loc)
			if gotJSON != tc.wantJSON {
				t.Fatalf("json format = %q, want %q", gotJSON, tc.wantJSON)
			}
			if tc.raw == rawUTC {
				parsed, err := time.Parse(time.RFC3339Nano, gotJSON)
				if err != nil {
					t.Fatalf("parse json %q: %v", gotJSON, err)
				}
				if !parsed.Equal(wantInstant) {
					t.Fatalf("parsed instant = %v, want %v", parsed, wantInstant)
				}
			}
		})
	}
}

func TestShowDaemonStatusFormatsLocalTime(t *testing.T) {
	const rawStarted = "2026-12-30T13:59:24.896646Z"
	wantInstant, err := time.Parse(time.RFC3339Nano, rawStarted)
	if err != nil {
		t.Fatal(err)
	}
	wantText := "Started       " + wantInstant.In(time.Local).Format(statusTimeLayout) + "\n"
	wantJSON := wantInstant.In(time.Local).Format(time.RFC3339Nano)

	home := startStatusServer(t, func() daemonStatus {
		return daemonStatus{
			Running:     true,
			PID:         1234,
			Version:     "0.2.0",
			Started:     rawStarted,
			IdleTimeout: "30m0s",
		}
	})

	var textOut bytes.Buffer
	if err := showDaemonStatus(t.Context(), home, false, &textOut); err != nil {
		t.Fatalf("showDaemonStatus text: %v", err)
	}
	if !strings.Contains(textOut.String(), wantText) {
		t.Fatalf("text output = %q, want substring %q", textOut.String(), wantText)
	}

	var jsonOut bytes.Buffer
	if err := showDaemonStatus(t.Context(), home, true, &jsonOut); err != nil {
		t.Fatalf("showDaemonStatus json: %v", err)
	}
	var got daemonStatus
	if err := json.Unmarshal(jsonOut.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal json %q: %v", jsonOut.String(), err)
	}
	if got.Started != wantJSON {
		t.Fatalf("json started = %q, want %q", got.Started, wantJSON)
	}
	parsed, err := time.Parse(time.RFC3339Nano, got.Started)
	if err != nil {
		t.Fatalf("parse json started %q: %v", got.Started, err)
	}
	if !parsed.Equal(wantInstant) {
		t.Fatalf("parsed instant = %v, want %v", parsed, wantInstant)
	}
}

func TestShowDaemonStatusPreservesInvalidOrEmptyStarted(t *testing.T) {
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
