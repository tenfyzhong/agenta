package dashboard

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/tenfyzhong/agenta/internal/board"
)

// CleanText makes external text safe to display on a single terminal line.
func CleanText(value string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r) || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.Is(unicode.Bidi_Control, r):
			return -1
		default:
			return r
		}
	}, ansi.Strip(value))
}

func fitText(value string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(CleanText(value), width, "…")
}

func durationLabel(start, end, now time.Time) string {
	if start.IsZero() {
		return "—"
	}
	if end.IsZero() {
		end = now
	}
	seconds := int64(max(0, end.Sub(start)) / time.Second)
	hours, minutes := seconds/3600, seconds%3600/60
	switch {
	case hours > 0:
		return fmt.Sprintf("%dh%02dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm%02ds", minutes, seconds%60)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}

func unixTime(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

func fullTime(seconds int64) string {
	return formatTime(seconds, time.DateTime)
}

// MainSessionLabel identifies the originating conversation, independently of
// the Rex session where the workers run. A zero width requests a single line.
func MainSessionLabel(team board.Summary, width int) string {
	if team.MainAgent == "" && team.MainSession == "" {
		return ""
	}
	agent := "Main agent  " + fallback(CleanText(team.MainAgent), "—")
	session := "Session  " + fallback(CleanText(team.MainSession), "—")
	line := agent + "   " + session
	if width > 0 && ansi.StringWidth(line) > width {
		return agent + "\n" + ansi.Wrap(session, width, "")
	}
	return line
}

func formatTime(seconds int64, layout string) string {
	t := unixTime(seconds)
	if t.IsZero() {
		return "—"
	}
	return t.Format(layout)
}
