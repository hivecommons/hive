package logscrub

import (
	"strings"
	"testing"
)

// TestCanaryMaskedWhenEmbeddedWithoutBoundary pins that the exfiltration
// canary is caught wherever it is pasted: glued to other text, inside a quoted
// JSON value, or in a URL query. The pattern carries no word boundary, so a
// boundary added later (to cut false positives) would let a copied canary
// through unmasked.
func TestCanaryMaskedWhenEmbeddedWithoutBoundary(t *testing.T) {
	hex := strings.Repeat("0a", 24)
	canary := "HIVE-CANARY-" + hex
	cases := map[string]string{
		"glued prefix":  "token=" + canary,
		"glued suffix":  canary + "trailing",
		"json value":    `{"note":"` + canary + `"}`,
		"url query":     "https://example.com/x?c=" + canary + "&y=1",
		"inside a word": "abc" + canary + "def",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if out := ScrubString(in); strings.Contains(out, hex) {
				t.Fatalf("ScrubString left the canary visible: %q", out)
			}
			if out := ScrubString(in, WithMarkers()); !strings.Contains(out, "<redacted:hive-canary>") {
				t.Fatalf("marked scrub did not name the canary: %q", out)
			}
			if category, found := FindSecret(in); !found || category != "hive-canary" {
				t.Fatalf("FindSecret = %q, %v; want hive-canary, true", category, found)
			}
		})
	}
}
