package hub

// channel_digest_verify.go — the digest-verifiable channel verdict (#26127).
// The acceptance states, one test each:
//
//   - match            → ChannelDigestVerified;
//   - drift            → ChannelDigestDrifted with a reason naming both digests;
//   - unresolved channel / unreported digest → UNKNOWN, never drift;
//   - plus the two non-states that must also stay silent: a hive tracking no
//     release channel, and a digest-pinned hive (the pin path already
//     compares digests).
//
// and the sanitizeImageDigest shape gate that everything upstream of the
// verdict depends on: only a canonical sha256 digest survives, so a mangled
// heartbeat value can never be compared as truth.
//
// The drifted reason renders both digests through shortDigestForDisplay, so
// its truncation is pinned here too: an operator-facing hover that quoted a
// full 64-hex digest would wrap and hide the sentence around it.

import (
	"strings"
	"testing"
	"time"
)

// stubChannelTargets installs a resolved channel cache for the test and
// restores the previous state afterwards.
func stubChannelTargets(t *testing.T, targets []ChannelTarget) {
	t.Helper()
	channelTargetMu.Lock()
	origCache, origAt := channelTargetCache, channelTargetCachedAt
	channelTargetCache = targets
	channelTargetCachedAt = time.Now()
	channelTargetMu.Unlock()
	t.Cleanup(func() {
		channelTargetMu.Lock()
		channelTargetCache, channelTargetCachedAt = origCache, origAt
		channelTargetMu.Unlock()
	})
}

func digestFor(prefix string) string {
	pad := strings.Repeat("0", 64-len(prefix))
	return "sha256:" + prefix + pad
}

func TestChannelDigestVerdictMatchIsVerified(t *testing.T) {
	d := digestFor("a1b2c3d")
	verdict, reason := channelDigestVerdict(ReleaseChannelStable, d, nil,
		[]ChannelTarget{{Channel: ReleaseChannelStable, Digest: d}})
	if verdict != ChannelDigestVerified {
		t.Fatalf("verdict = %q, want %q", verdict, ChannelDigestVerified)
	}
	if reason != "" {
		t.Fatalf("a verified verdict needs no reason, got %q", reason)
	}
}

func TestChannelDigestVerdictDriftIsExplained(t *testing.T) {
	running := digestFor("a1b2c3d")
	channel := digestFor("feedbee")
	verdict, reason := channelDigestVerdict(ReleaseChannelStable, running, nil,
		[]ChannelTarget{{Channel: ReleaseChannelStable, Digest: channel}})
	if verdict != ChannelDigestDrifted {
		t.Fatalf("verdict = %q, want %q", verdict, ChannelDigestDrifted)
	}
	// The reason must name BOTH digests (short form) and the channel, so the
	// pill's hover answers "drifted from what to what" without a click.
	for _, want := range []string{"a1b2c3d", "feedbee", ReleaseChannelStable} {
		if !strings.Contains(reason, want) {
			t.Errorf("drift reason %q does not name %q", reason, want)
		}
	}
}

func TestChannelDigestVerdictUnknownStates(t *testing.T) {
	resolved := digestFor("feedbee")
	targets := []ChannelTarget{{Channel: ReleaseChannelStable, Digest: resolved}}
	running := digestFor("a1b2c3d")
	cases := []struct {
		name          string
		channel       string
		reported      string
		pin           *DigestPin
		targets       []ChannelTarget
		wantSubstring string
	}{
		{"unreported digest", ReleaseChannelStable, "", nil, targets, "does not report"},
		{"unresolved channel", ReleaseChannelStable, running, nil,
			[]ChannelTarget{{Channel: ReleaseChannelStable}}, "not currently resolved"},
		{"cold channel cache", ReleaseChannelStable, running, nil, nil, "not currently resolved"},
		{"no tracked channel", "v4", running, nil, targets, ""},
		{"digest-pinned hive", ReleaseChannelStable, running,
			&DigestPin{Digest: digestFor("0000000")}, targets, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdict, reason := channelDigestVerdict(tc.channel, tc.reported, tc.pin, tc.targets)
			if verdict != "" {
				t.Fatalf("verdict = %q, want unknown (\"\")", verdict)
			}
			if tc.wantSubstring != "" && !strings.Contains(reason, tc.wantSubstring) {
				t.Fatalf("reason = %q, want it to contain %q", reason, tc.wantSubstring)
			}
		})
	}
}

// A drifted verdict must be impossible for a spoke whose channel moved while
// its digest is merely STALE-but-matching an older channel entry — the
// verdict compares against the channel row the DASHBOARD renders, so the
// test pins that the lookup keys on the channel name, not slice position.
func TestChannelDigestVerdictKeysOnChannelName(t *testing.T) {
	running := digestFor("a1b2c3d")
	targets := []ChannelTarget{
		{Channel: ReleaseChannelStable, Digest: digestFor("feedbee")},
		{Channel: ReleaseChannelCandidate, Digest: running},
	}
	if verdict, _ := channelDigestVerdict(ReleaseChannelStable, running, nil, targets); verdict != ChannelDigestDrifted {
		t.Fatalf("stable row must be compared, verdict = %q", verdict)
	}
	if verdict, _ := channelDigestVerdict(ReleaseChannelCandidate, running, nil, targets); verdict != ChannelDigestVerified {
		t.Fatalf("candidate row must be compared, verdict = %q", verdict)
	}
}

func TestChannelTargetDigestReadsResolvedCache(t *testing.T) {
	stubChannelTargets(t, []ChannelTarget{
		{Channel: ReleaseChannelStable, Digest: digestFor("feedbee")},
	})
	if got := channelTargetDigest(ReleaseChannelStable); got != digestFor("feedbee") {
		t.Fatalf("channelTargetDigest(stable) = %q", got)
	}
	if got := channelTargetDigest(ReleaseChannelEdge); got != "" {
		t.Fatalf("an unresolved channel must yield \"\", got %q", got)
	}
	if got := channelTargetDigest("v4"); got != "" {
		t.Fatalf("a non-channel must yield \"\", got %q", got)
	}
}

// The drift hover names digests in the same short form a git SHA uses — the
// first 7 hex characters — whatever their length, because a full 64-hex
// digest wraps the tooltip and hides the sentence around it (#26127).
func TestShortDigestForDisplayTruncatesToSeven(t *testing.T) {
	full := strings.TrimPrefix(digestFor("a1b2c3d"), "sha256:") // 64 hex
	cases := []struct {
		name, in, want string
	}{
		{"canonical digest", digestFor("a1b2c3d"), "a1b2c3d"},
		{"padded digest", "  " + digestFor("a1b2c3d") + "\n", "a1b2c3d"},
		{"bare hex", full, "a1b2c3d"},
		{"exactly seven hex", "sha256:abcdef9", "abcdef9"},
		{"shorter than seven", "sha256:abc", "abc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := shortDigestForDisplay(tc.in); got != tc.want {
				t.Fatalf("shortDigestForDisplay(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeImageDigest(t *testing.T) {
	good := digestFor("a1b2c3d")
	cases := []struct {
		name, in, want string
	}{
		{"canonical", good, good},
		{"pullable form", "ghcr.io/hivecommons/hive@" + good, good},
		{"uppercase normalized", strings.ToUpper(good), good},
		{"padded", " " + good + "\n", good},
		{"empty", "", ""},
		{"truncated", "sha256:a1b2c3d", ""},
		{"too long", good + "ff", ""},
		{"non-hex", "sha256:" + strings.Repeat("z", 64), ""},
		{"wrong algorithm", "sha512:" + strings.Repeat("a", 64), ""},
		{"junk", "not a digest", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeImageDigest(tc.in); got != tc.want {
				t.Fatalf("sanitizeImageDigest(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
