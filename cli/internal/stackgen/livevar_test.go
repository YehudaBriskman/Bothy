package stackgen

import "testing"

// A checkout live-state path (${BOTHY_X:-./rel}, scripts/lib/paths.tsv) is read
// as its default; anything else is left exactly as written.
func TestStripLiveVar(t *testing.T) {
	cases := map[string]string{
		"${BOTHY_WEB_DATA:-./data}:/usr/share/nginx/html/data:ro": "./data:/usr/share/nginx/html/data:ro",
		"${BOTHY_FILES_AUDIT:-./audit}:/audit:rw":                 "./audit:/audit:rw",
		"./data:/x:ro": "./data:/x:ro",
		"${STATE_ROOT:-${HOME}/.local/state}/x:/y": "${STATE_ROOT:-${HOME}/.local/state}/x:/y",
		"${BOTHY_X:-${HOME}/y}:/z":                 "${BOTHY_X:-${HOME}/y}:/z",
		"${OTHER:-./data}:/x":                      "${OTHER:-./data}:/x",
	}
	for in, want := range cases {
		if got := stripLiveVar(in); got != want {
			t.Errorf("stripLiveVar(%q) = %q, want %q", in, got, want)
		}
	}
}
