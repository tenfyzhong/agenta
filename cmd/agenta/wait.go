package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/tenfyzhong/agenta/internal/board"
	"github.com/tenfyzhong/agenta/internal/bus"
	"github.com/tenfyzhong/agenta/internal/paths"
	"github.com/tenfyzhong/agenta/internal/transport"
)

const (
	waitUsage      = "agenta wait [--team ID] [--after SEQ] [--until any|all_done] [--stream] [--timeout DURATION]"
	waitPollMethod = "wait.poll"
)

type waitPollParams struct {
	Team   string `json:"team,omitempty"`
	After  int64  `json:"after,omitempty"`
	Until  string `json:"until,omitempty"`
	WaitMS int    `json:"wait_ms,omitempty"`
	Stream bool   `json:"stream,omitempty"`
}

func waitMethod(method string) bool {
	return method == waitPollMethod
}

func waitRequest(ctx context.Context, b *bus.Broker, q transport.Request) (any, error) {
	if q.Method != waitPollMethod {
		return nil, errors.New("unknown wait operation")
	}
	var p waitPollParams
	if len(q.Params) > 0 {
		if err := json.Unmarshal(q.Params, &p); err != nil {
			return nil, errors.New("invalid wait parameters")
		}
	}
	if p.WaitMS < 0 || p.WaitMS > 25000 {
		p.WaitMS = 25000
	}
	return b.WaitEvents(ctx, bus.WaitRequest{
		Team:  p.Team,
		Token: q.Token,
		Root:  q.Root, Directory: q.Directory, MainAgent: q.MainAgent, MainSession: q.MainSession,
		After:  p.After,
		Until:  p.Until,
		Stream: p.Stream,
		Wait:   time.Duration(p.WaitMS) * time.Millisecond,
	})
}

type waitOptions struct {
	team    string
	after   int64
	until   string
	stream  bool
	timeout time.Duration
	help    bool
}

func parseWaitArgs(args []string) (waitOptions, error) {
	var opts waitOptions
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.team, "team", "", "")
	fs.Int64Var(&opts.after, "after", 0, "")
	fs.StringVar(&opts.until, "until", "any", "")
	fs.BoolVar(&opts.stream, "stream", false, "")
	fs.DurationVar(&opts.timeout, "timeout", 4*time.Hour, "")
	fs.BoolVar(&opts.help, "h", false, "")
	fs.BoolVar(&opts.help, "help", false, "")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if opts.help {
		return opts, nil
	}
	if fs.NArg() != 0 {
		return opts, errors.New("usage: " + waitUsage)
	}
	if opts.after < 0 {
		return opts, errors.New("--after must be nonnegative")
	}
	if opts.until != "any" && opts.until != "all_done" {
		return opts, errors.New("--until must be any or all_done")
	}
	if opts.timeout < 0 {
		return opts, errors.New("--timeout must be nonnegative")
	}
	return opts, nil
}

func runWait(ctx context.Context, args []string, out io.Writer) error {
	opts, err := parseWaitArgs(args)
	if err != nil {
		return err
	}
	if opts.help {
		_, err := fmt.Fprintln(out, "Usage: "+waitUsage+"\nWait for queued Agenta events without acknowledging them. Exits 0 when ready.")
		return err
	}
	home, err := paths.DataDir()
	if err != nil {
		return err
	}
	local, err := resolveLocalPaths(home)
	if err != nil {
		return err
	}
	source, err := readOrigin()
	if err != nil {
		return err
	}
	teamID := strings.TrimSpace(opts.team)
	if teamID == "" {
		teamID = source.team
	}
	if source.token == "" && teamID == "" {
		if err := local.ensureDaemon(ctx, true, local.start); err != nil {
			return err
		}
		teamID, err = inferWaitTeam(ctx, local.socket)
		if err != nil {
			return err
		}
	}

	var deadline time.Time
	if opts.timeout > 0 {
		deadline = time.Now().Add(opts.timeout)
	}
	after := opts.after
	backoff := 250 * time.Millisecond
	enc := json.NewEncoder(out)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		waitSlice := 25 * time.Second
		if opts.timeout == 0 {
			waitSlice = 0
		} else {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return context.DeadlineExceeded
			}
			if remaining < waitSlice {
				waitSlice = remaining
			}
		}

		pollUntil := opts.until
		if opts.stream {
			pollUntil = "any"
		}
		params, err := json.Marshal(waitPollParams{
			Team:   teamID,
			After:  after,
			Until:  pollUntil,
			Stream: opts.stream,
			WaitMS: int(waitSlice / time.Millisecond),
		})
		if err != nil {
			return err
		}
		raw, err := local.call(ctx, source.request("", waitPollMethod, params))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isRetryableWaitError(err) && (opts.timeout == 0 || time.Now().Before(deadline)) {
				sleep := backoff
				if opts.timeout > 0 {
					if rem := time.Until(deadline); rem < sleep {
						sleep = rem
					}
				}
				if sleep <= 0 {
					return context.DeadlineExceeded
				}
				timer := time.NewTimer(sleep)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
				backoff = min(backoff*2, 2*time.Second)
				continue
			}
			return err
		}
		backoff = 250 * time.Millisecond

		var res bus.WaitResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return fmt.Errorf("decode wait response: %w", err)
		}
		if opts.stream {
			// Root extensions stop watching on all_done. Announce it only
			// after every queued page has been emitted.
			if res.More {
				res.AllDone = false
			}
			if len(res.Events) > 0 || res.AllDone {
				if err := enc.Encode(res); err != nil {
					return err
				}
				after = max(after, res.Cursor)
			}
			if res.AllDone || opts.timeout == 0 && !res.More {
				return nil
			}
			continue
		}

		if (opts.until == "any" && len(res.Events) > 0) || (opts.until == "all_done" && res.AllDone) || opts.timeout == 0 {
			return enc.Encode(res)
		}
	}
}

func isRetryableWaitError(err error) bool {
	if errors.Is(err, transport.ErrUnavailable) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "broken pipe") || strings.Contains(msg, "connection reset")
}

func inferWaitTeam(ctx context.Context, socket string) (string, error) {
	origin, err := readOrigin()
	if err != nil {
		return "", errors.New("specify --team ID")
	}
	raw, err := transport.CallSnapshot(ctx, socket, transport.Request{Method: dashboardList})
	if err != nil {
		if errors.Is(err, transport.ErrUnavailable) {
			return "", errDashboardUnavailable
		}
		return "", err
	}
	var teams []board.Summary
	if err := json.Unmarshal(raw, &teams); err != nil {
		return "", err
	}
	var matches []string
	for _, t := range teams {
		if t.Active() && t.Directory == origin.directory {
			matches = append(matches, t.ID)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", errors.New("no active team found for this directory; specify --team ID")
	default:
		return "", errors.New("multiple active teams found for this directory; specify --team ID")
	}
}
