package dashboard

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
)

// Activity Detail renders a live claim from the claim record, not from the
// stage labels alone: a claim whose label write failed (or was rolled back)
// still reads as claimed (hivecommons/hive#24247).
func TestStageTrackerRendersLiveClaimFromRecord_24247(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	ledger.SetNow(func() time.Time { return now })
	if s.deps == nil {
		s.deps = &Dependencies{}
	}
	s.deps.IssueClaims = ledger

	if _, err := ledger.Claim(claims.Request{Repo: "acme/console", Issue: 21, Holder: "hanthor",
		Kind: claims.KindContributor, Session: "a"}); err != nil {
		t.Fatal(err)
	}
	// The ledger stamps its own clock; re-read so the test asserts the real
	// ClaimedAt the row should carry.
	held, ok := ledger.Lookup("acme/console", 21)
	if !ok {
		t.Fatal("ledger claim missing")
	}
	s.statusMu.Lock()
	s.status.Repos[0].ActionableIssues = append(s.status.Repos[0].ActionableIssues,
		// Ledger claim, stage label lost: 010-actionable is the shape a
		// failed claim label write leaves behind.
		github.Issue{Repo: "acme/console", Number: 21, Title: "Governor half", Labels: []string{"stage/010-actionable"}},
		// Claim read off the issue's own claim record (another hive's ledger
		// comment), no ledger claim here, no stage label either.
		github.Issue{Repo: "acme/console", Number: 22, Title: "Read from the marker", Labels: []string{"stage/010-actionable"},
			ClaimedBy: "treyburn", ClaimKind: string(claims.KindContributor), ClaimExpiresAt: timePtr(now.Add(time.Hour))},
		// A claim marker whose expiry has passed is not live.
		github.Issue{Repo: "acme/console", Number: 23, Title: "Lapsed marker", Labels: []string{"stage/010-actionable"},
			ClaimedBy: "treyburn", ClaimKind: string(claims.KindContributor), ClaimExpiresAt: timePtr(now.Add(-time.Minute))},
		// Labels say claimed but no claim record names anyone: the label
		// stage stands, and nothing invents a holder.
		github.Issue{Repo: "acme/console", Number: 24, Title: "Label only", Labels: []string{"stage/020-claimed"}},
		// A held issue stays "Open · on hold" whatever the claim record says.
		github.Issue{Repo: "acme/console", Number: 25, Title: "Held", Labels: []string{"stage/010-actionable", "needs-human"}},
		// A claim the live-claim filter chose not to honour stays actionable.
		github.Issue{Repo: "acme/console", Number: 26, Title: "Cool-off", Labels: []string{"stage/010-actionable"},
			ClaimedBy: "treyburn", ClaimKind: string(claims.KindContributor), ClaimExpiresAt: timePtr(now.Add(time.Hour)),
			ClaimAdvisory: "contributor cool-off"},
	)
	s.statusMu.Unlock()
	if _, err := ledger.Claim(claims.Request{Repo: "acme/console", Issue: 25, Holder: "fixer", Kind: claims.KindAgent}); err != nil {
		t.Fatal(err)
	}

	resp := s.buildStageTracker(s.status, store, now)

	got := trackerItem(t, resp, "issue", 21)
	if got.Stage != trackerNumberClaimed {
		t.Fatalf("ledger-claimed issue renders at stage %d, want %d (claimed)", got.Stage, trackerNumberClaimed)
	}
	if got.Claimant == nil || got.Claimant.Login != "hanthor" || got.Claimant.Source != claimantSourceClaimLedger {
		t.Fatalf("ledger claim not rendered as a claimant: %+v", got.Claimant)
	}
	if got.StageSince == nil || !got.StageSince.Equal(held.ClaimedAt) {
		t.Fatalf("claim since = %v, want %v (the ledger's ClaimedAt)", got.StageSince, held.ClaimedAt)
	}

	marker := trackerItem(t, resp, "issue", 22)
	if marker.Stage != trackerNumberClaimed || marker.Claimant == nil || marker.Claimant.Login != "treyburn" {
		t.Fatalf("issue claim record not rendered: stage=%d claimant=%+v", marker.Stage, marker.Claimant)
	}

	lapsed := trackerItem(t, resp, "issue", 23)
	if lapsed.Stage != trackerNumberActionable || lapsed.Claimant != nil {
		t.Fatalf("lapsed marker rendered as claimed: stage=%d claimant=%+v", lapsed.Stage, lapsed.Claimant)
	}

	labelOnly := trackerItem(t, resp, "issue", 24)
	if labelOnly.Stage != trackerNumberClaimed || labelOnly.Claimant != nil {
		t.Fatalf("label-only row = stage %d claimant %+v, want the label's 020 and no invented holder", labelOnly.Stage, labelOnly.Claimant)
	}

	// A parked row is waiting on a person, not being worked: a stale claim
	// record does not repaint it as claimed.
	advisoryRow := trackerItem(t, resp, "issue", 26)
	if advisoryRow.Stage != trackerNumberActionable || advisoryRow.Claimant != nil {
		t.Fatalf("advisory claim rendered as claimed: stage=%d claimant=%+v", advisoryRow.Stage, advisoryRow.Claimant)
	}

	parkedRow := trackerItem(t, resp, "issue", 25)
	if parkedRow.Stage != trackerNumberActionable || !hasMod(parkedRow, modNeedsHuman) || parkedRow.Claimant != nil {
		t.Fatalf("parked issue = stage %d mods %v claimant %+v, want 010 + needs-human and no claim",
			parkedRow.Stage, parkedRow.Modifiers, parkedRow.Claimant)
	}
}
