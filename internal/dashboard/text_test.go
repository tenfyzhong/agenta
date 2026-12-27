package dashboard

import (
	"strings"
	"testing"
	"time"
)

func TestTerminalTextUsesCellWidthsAndRemovesControls(t *testing.T) {
	const input = "你好\x1b]0;untrusted\x07\n\r\t\u202eXY"
	got := CleanText(input)
	if strings.ContainsAny(got, "\x1b\x07\n\r\t\u202e") {
		t.Fatalf("cleaned text contains terminal or direction controls: %q", got)
	}
	if cropped := fitText("你好 worker", 5); cropped != "你好…" {
		t.Fatalf("crop = %q, want %q", cropped, "你好…")
	}
	if cropped := fitText("你好", 1); cropped != "…" {
		t.Fatalf("crop = %q, want ellipsis", cropped)
	}
}

func TestDurationLabelDistinguishesUnknownAndActive(t *testing.T) {
	start := time.Unix(200, 0)
	now := start.Add(10 * time.Minute)
	finished := start.Add(68 * time.Second)
	for _, test := range []struct {
		name            string
		start, end, now time.Time
		want            string
	}{
		{"unknown", time.Time{}, time.Time{}, now, "—"},
		{"running", start, time.Time{}, now, "10m00s"},
		{"finished", start, finished, now, "1m08s"},
		{"clock drift", now, time.Time{}, start, "0s"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := durationLabel(test.start, test.end, test.now); got != test.want {
				t.Fatalf("duration = %s, want %s", got, test.want)
			}
		})
	}
}
