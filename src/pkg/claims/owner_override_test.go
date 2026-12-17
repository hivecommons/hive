package claims

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/issueclaim"
)

// hivecommons/hive#24823: an owner override is recorded with the owner as the
// actor, and the ledger comment it produces carries the release marker (not
// the claim marker) so every reader sees the issue free.
func TestOwnerUnclaimReasonRoundTrips(t *testing.T) {
	reason := OwnerUnclaimReason("andy")
	if !IsOwnerOverride(reason) {
		t.Fatalf("OwnerUnclaimReason(andy) = %q, want an owner override", reason)
	}
	for in, want := range map[string]string{
		reason: "/unclaim comment by andy",
		"stale (owner override) (owner override)": "stale",
		"released by andy":                        "released by andy",
		"":                                        "",
	} {
		if got := StripOwnerOverride(in); got != want || IsOwnerOverride(got) {
			t.Fatalf("StripOwnerOverride(%q) = %q, want %q", in, got, want)
		}
	}
	if got := OwnerOverrideReason(OwnerOverrideReason("stale")); got != "stale (owner override)" {
		t.Fatalf("OwnerOverrideReason is not idempotent: %q", got)
	}
}

func TestOwnerOverrideReleaseLedgerCommentCarriesReleaseMarker(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 16, 21, 0, 0, time.UTC)
	relay := ledgerTestClaim("kellyaa", KindContributor, t0)
	body := LedgerComment("", LedgerEvent{Claim: relay, At: t0})
	if !strings.Contains(body, UnclaimHint) {
		t.Fatalf("claim ledger comment must say who can /unclaim: %q", body)
	}
	if strings.Contains(body, "Reply `/unclaim` to release, or") {
		t.Fatalf("claim ledger comment still invites every reader to /unclaim: %q", body)
	}
	released := LedgerComment(body, LedgerEvent{Claim: relay, Released: true, Reason: OwnerUnclaimReason("andy"), At: t0.Add(time.Hour)})
	if strings.Contains(released, issueclaim.MarkerPrefix) {
		t.Fatalf("owner-released ledger must carry no claim marker: %q", released)
	}
	if n := strings.Count(released, issueclaim.ReleaseMarkerPrefix); n != 1 {
		t.Fatalf("owner-released ledger must carry exactly one release marker, got %d: %q", n, released)
	}
	if _, ok := issueclaim.Latest([]string{released}, 0); ok {
		t.Fatalf("owner-released ledger must read as no claim: %q", released)
	}
	history := ParseLedgerHistory(released)
	if len(history) != 2 || !strings.Contains(history[1], "/unclaim comment by andy (owner override)") {
		t.Fatalf("history = %q, want the owner override with the owner named", history)
	}
	if !LedgerHumanReleased(released) {
		t.Fatalf("a contributor released by an owner reads as released: %q", released)
	}
}

// ForceReleaseClaim releases exactly the claim it was given: a renewal or a
// takeover that landed after the owner's comment was read survives.
func TestForceReleaseClaimOnlyReleasesTheSameClaim(t *testing.T) {
	var released, overrides []string
	l, err := New(filepath.Join(t.TempDir(), "claims.json"), DefaultPolicy(), Hooks{
		OnReleased:      func(c Claim, reason string) { released = append(released, c.Holder+"|"+reason) },
		OnOwnerOverride: func(c Claim, actor, _ string) { overrides = append(overrides, c.Holder+"|"+actor) },
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Claim(Request{Repo: "o/r", Issue: 7, Holder: "kellyaa", HolderID: "c-1", Kind: KindContributor})
	if err != nil || res.Outcome != OutcomeClaimed {
		t.Fatalf("claim = %+v, %v", res, err)
	}
	stale := res.Claim
	if _, err := l.Claim(Request{Repo: "o/r", Issue: 7, Holder: "andy", Kind: KindHuman}); err != nil {
		t.Fatal(err)
	}
	if l.ForceReleaseClaim(stale, "andy", OwnerUnclaimReason("andy")) {
		t.Fatal("ForceReleaseClaim released a claim that was taken over after the snapshot")
	}
	current, ok := l.Lookup("o/r", 7)
	if !ok || current.Holder != "andy" {
		t.Fatalf("takeover claim = %+v (held=%v), want andy's", current, ok)
	}
	if !l.ForceReleaseClaim(current, "bob", OwnerUnclaimReason("bob")) {
		t.Fatal("ForceReleaseClaim did not release the current claim")
	}
	if _, ok := l.Lookup("o/r", 7); ok {
		t.Fatal("claim survived ForceReleaseClaim")
	}
	if len(released) != 1 || released[0] != "andy|"+OwnerUnclaimReason("bob") {
		t.Fatalf("release hooks = %q", released)
	}
	if len(overrides) != 1 || overrides[0] != "andy|bob" {
		t.Fatalf("owner override hooks = %q, want the actor passed in", overrides)
	}
}
