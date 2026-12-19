package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// projectbluefin/chairlift#1084: a row promoted to 020 from the claim record
// kept the 010 caption "waiting for the scanner to pick it up" although a
// holder has the issue.
func TestStageTrackerPromoteLiveClaimRewritesTheCaption(t *testing.T) {
	it := StageTrackerItem{
		Kind: "issue", Repo: "projectbluefin/chairlift", Number: 1084, Author: "reporter",
		Stage: trackerNumberActionable, StageSlug: stagelabels.Actionable.Slug(), StageLabel: stagelabels.Actionable.Label(),
		Caption: "Triaged and eligible; waiting for the scanner to pick it up", Actor: "scanner",
	}
	c := &claims.Claim{Holder: "maintainer", ClaimedAt: time.Date(2026, 12, 19, 11, 43, 12, 0, time.UTC)}
	if !stageTrackerPromoteLiveClaim(&it, c) {
		t.Fatal("a live claim on a 010 row was not promoted")
	}
	if it.Stage != stagelabels.Claimed.Number() || it.Reason != stageTrackerLiveClaimReason {
		t.Fatalf("stage = %d reason = %q, want the claimed stage and the live-claim reason", it.Stage, it.Reason)
	}
	if strings.Contains(it.Caption, "waiting for the scanner") {
		t.Errorf("caption still reads as unclaimed: %q", it.Caption)
	}
	if !strings.HasPrefix(it.Caption, "Claimed; work is about to start") {
		t.Errorf("caption = %q, want the claimed-stage caption", it.Caption)
	}
	if it.Actor != "claimant" {
		t.Errorf("actor = %q, want claimant", it.Actor)
	}

	// A row the promotion declines keeps what it had.
	parked := StageTrackerItem{Kind: "issue", Stage: trackerNumberActionable, Modifiers: []string{modNeedsHuman},
		Caption: "Triaged and eligible; waiting for the scanner to pick it up", Actor: "scanner"}
	if stageTrackerPromoteLiveClaim(&parked, c) {
		t.Fatal("a needs-human row was promoted")
	}
	if parked.Caption != "Triaged and eligible; waiting for the scanner to pick it up" || parked.Actor != "scanner" {
		t.Errorf("declined row changed: caption=%q actor=%q", parked.Caption, parked.Actor)
	}
}
