package hub

// assets/dashboard.html — the My Hives version pill's digest verdict chip
// (#26127). The acceptance states, one rendering each:
//
//   - verified: a green "✓ verified" chip on the SHA line whose hover names
//     the running digest, the channel and the digest the hub resolved;
//   - drifted: an orange "✗ drifted" chip whose hover carries the hub's
//     reason (running digest ≠ resolved channel digest);
//   - every unknown state: NO chip — the hub omits channelDigestVerdict and
//     the pill renders exactly as before, so an old spoke or an unresolved
//     channel can never read as drift.
//
// The chip joins the SHA line (beside the current/behind glyph and the
// behind badge), not the status line, because "what commit does this hive
// run, and is it proven" is one thought.

import (
	"strings"
	"testing"
)

// The chip is derived ONLY from h.channelDigestVerdict; every other shape of
// the row (old spoke, unresolved channel, digest pin) sends nothing and must
// render nothing.
func TestVersionPillDigestChipRendersEachVerdict(t *testing.T) {
	body := funcBody(t, "var buildRow = function(")

	for _, want := range []string{
		// The verdict gate: unknown renders no chip.
		"var digestChip = '';",
		"h.channelDigestVerdict === 'verified'",
		"h.channelDigestVerdict === 'drifted'",
		// The two chips themselves.
		">✓ verified</span>",
		">✗ drifted</span>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the version pill is missing %q; the digest verdict chip must render each state", want)
		}
	}

	// The chip rides the SHA line so "which commit, and is it proven" is one
	// glance; losing it from the identity line orphans the verdict from the
	// SHA it is a verdict about.
	if !strings.Contains(body, "behindBadge + digestChip") {
		t.Error("the digest verdict chip no longer rides the SHA line beside the behind badge")
	}

	// The drifted hover must explain itself with the hub's reason, not a
	// generic label: "drifted" without from-what-to-what is unanswerable.
	if !strings.Contains(body, "h.channelDigestReason") {
		t.Error("the drifted chip's hover does not carry the hub's channelDigestReason")
	}
}

// The verified hover names the channel's digest by reading the SAME
// _channelTargets the channel block renders — a second digest source would
// let the pill and the channel block disagree about what the channel points
// at.
func TestVersionPillVerifiedHoverUsesChannelTargets(t *testing.T) {
	body := funcBody(t, "var buildRow = function(")
	idx := strings.Index(body, "h.channelDigestVerdict === 'verified'")
	if idx < 0 {
		t.Fatal("the verified arm of the digest chip is gone")
	}
	segment := body[idx:]
	if end := strings.Index(segment, "drifted"); end >= 0 {
		segment = segment[:end]
	}
	if !strings.Contains(segment, "_channelTargets") {
		t.Error("the verified hover does not read _channelTargets; its channel digest can disagree with the channel block")
	}
}
