package delivery

import "testing"

func TestParse(t *testing.T) {
	for _, tc := range []struct{ prompt, id, title string }{
		{"Agenta delivery m123. Receive.", "m123", ""},
		{"Optimize Re-Import & SQL\nAgenta delivery m123. Receive.", "m123", "Optimize Re-Import & SQL"},
		{"user\nnotes\nAgenta delivery m123.", "", ""},
		{"bad\x1b[0m\nAgenta delivery m123.", "", ""},
		{"Review\nAgenta delivery m1234", "", ""},
		{"Review\nAgenta delivery m12-34.", "", ""},
		{"Agenta delivery worker. Cleanup\nAgenta delivery m123.", "m123", "Agenta delivery worker. Cleanup"},
		{"Manual prompt", "", ""},
	} {
		if id, title := Parse(tc.prompt); id != tc.id || title != tc.title {
			t.Errorf("Parse(%q) = %q, %q", tc.prompt, id, title)
		}
	}
}
