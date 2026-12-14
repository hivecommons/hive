package prgate

import (
	"strings"
	"testing"
)

// TestEveryAcceptedPRTypeIndicator pins the accepted set to prTypes itself:
// every spelling must pass in its emoji and its :shortcode: form, and a title
// outside the table must fail with the accepted set named in full. A
// `🔒 security:` title used to fail with an opaque "no matching PR type"
// even though the change it describes is a ⚠ (breaking) one.
func TestEveryAcceptedPRTypeIndicator(t *testing.T) {
	if len(prTypes) < 8 {
		t.Fatalf("prTypes carries %d spellings, want every accepted one", len(prTypes))
	}
	for _, entry := range prTypes {
		for _, prefix := range []string{entry.emoji, entry.code} {
			v := PRTypeVerdict(prefix + " describe the change")
			if v.Conclusion != ConclusionSuccess {
				t.Errorf("%q (%s) rejected: %s", prefix, entry.kind, v.Summary)
				continue
			}
			if want := "Final title:\n\n\tdescribe the change\n"; v.Text != want {
				t.Errorf("%q (%s) text = %q, want %q", prefix, entry.kind, v.Text, want)
			}
		}
	}
}

// TestRejectedPRTypeIndicatorNamesTheAcceptedSet is the failure-path half: a
// title with a rejected or no indicator fails, and the text prints every
// accepted emoji and shortcode so the author can fix it without guessing.
func TestRejectedPRTypeIndicatorNamesTheAcceptedSet(t *testing.T) {
	accepted, seen := []string{}, map[string]bool{}
	for _, entry := range prTypes {
		if !seen[entry.emoji] {
			seen[entry.emoji] = true
			accepted = append(accepted, entry.emoji)
		}
	}
	for _, title := range []string{"💥 unknown emoji", ":tada: unknown shortcode", "no indicator at all"} {
		v := PRTypeVerdict(title)
		if v.Conclusion != ConclusionFailure {
			t.Errorf("%q accepted, want failure", title)
			continue
		}
		if !strings.Contains(v.Text, "Your PR title must start with one of: ") {
			t.Errorf("%q: failure text does not enumerate the accepted set: %q", title, v.Text)
		}
		for _, emoji := range accepted {
			if !strings.Contains(v.Text, emoji) {
				t.Errorf("%q: failure text omits %s", title, emoji)
			}
		}
		for _, entry := range prTypes {
			if !strings.Contains(v.Text, entry.code) {
				t.Errorf("%q: failure text omits %s", title, entry.code)
			}
		}
	}
}

// TestSecuritySpellingIsAWarningChange pins the normalization: a `🔒` or
// `:lock:` title passes as the ⚠ (breaking) type and reports the warning
// glyph, not the lock.
func TestSecuritySpellingIsAWarningChange(t *testing.T) {
	for _, prefix := range []string{"🔒", ":lock:"} {
		v := PRTypeVerdict(prefix + " security: rotate the signing key")
		if v.Conclusion != ConclusionSuccess {
			t.Fatalf("%q rejected: %s", prefix, v.Summary)
		}
		if want := "Found ⚠ PR (breaking)"; v.Summary != want {
			t.Errorf("%q summary = %q, want %q", prefix, v.Summary, want)
		}
		if want := "Final title:\n\n\tsecurity: rotate the signing key\n"; v.Text != want {
			t.Errorf("%q text = %q, want %q", prefix, v.Text, want)
		}
	}
}
