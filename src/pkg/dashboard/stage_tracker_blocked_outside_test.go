package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// A `blocked` issue whose enumeration reason is outside-event reads
// "Waiting on an outside event" with the reason, is nobody's turn — not
// Needs human, unlike the owner-action form — and names its recheck date.
func TestStageTrackerBlockedOutsideIsNobodysTurn(t *testing.T) {
	it := StageTrackerItem{Repo: "quorum-companion/quorum-companion", Number: 1, Kind: "issue", Stage: 10, Caption: "Actionable", Modifiers: []string{modBlocked}}
	body := github.BlockedOutsideEventMarker("the first outside usage report", time.Date(2027, 6, 15, 0, 0, 0, 0, time.UTC))
	stageTrackerBlockedOnPR(&it, body, "blocked outside-event: the first outside usage report", "", nil)
	const wantLine = "waiting on an outside event: the first outside usage report"
	if it.BlockedOutsideReason != wantLine {
		t.Fatalf("BlockedOutsideReason = %q, want %q", it.BlockedOutsideReason, wantLine)
	}
	if !strings.Contains(it.Caption, "Waiting on an outside event: the first outside usage report") {
		t.Fatalf("caption = %q", it.Caption)
	}
	if !strings.Contains(it.Caption, "re-checked 2027-06-15") {
		t.Fatalf("caption names no recheck date: %q", it.Caption)
	}
	if it.BlockedOwnerReason != "" || it.BlockedOnPR != nil || len(it.BlockedOn) != 0 {
		t.Fatalf("outside block must not name a person, PR or issue: %+v", it)
	}
	if it.Actor == "owner" {
		t.Fatalf("outside block is nobody's turn, actor = %q", it.Actor)
	}
	if stageTrackerNeedsHuman(it) {
		t.Fatal("outside-event block is Needs human")
	}
	items := []StageTrackerItem{it}
	if n, _, _ := stageTrackerHumanCounts(items); n != 0 || items[0].NeedsHuman {
		t.Fatalf("needs human count = %d, flag = %v", n, items[0].NeedsHuman)
	}
	// A reasonless marker keeps the bare phrase and still no date.
	bare := StageTrackerItem{Repo: "o/r", Number: 2, Kind: "issue", Stage: 0, Modifiers: []string{modBlocked}}
	stageTrackerBlockedOnPR(&bare, github.BlockedOutsideEventMarker("", time.Time{}), "blocked outside-event:", "", nil)
	if bare.BlockedOutsideReason != stageTrackerBlockedOutsidePrefix || bare.Caption != "Waiting on an outside event" {
		t.Fatalf("bare = %q / %q", bare.BlockedOutsideReason, bare.Caption)
	}
	// An issue with no blocked label is untouched.
	plain := StageTrackerItem{Repo: "o/r", Number: 3, Kind: "issue"}
	stageTrackerBlockedOnPR(&plain, "", "blocked outside-event: x", "", nil)
	if plain.BlockedOutsideReason != "" {
		t.Fatal("unblocked row picked up an outside reason")
	}
}

// The owner-action reason keeps its own reading; the two forms do not
// take each other.
func TestStageTrackerBlockedOutsideDoesNotTakeOwnerReason(t *testing.T) {
	owner := StageTrackerItem{Repo: "o/r", Number: 1, Kind: "issue", Stage: 0, Modifiers: []string{modBlocked}}
	stageTrackerBlockedOnPR(&owner, "", "blocked owner-action: grant a permission", "", nil)
	if owner.BlockedOutsideReason != "" || owner.BlockedOwnerReason == "" {
		t.Fatalf("owner reason misread: %+v", owner)
	}
	outside := StageTrackerItem{Repo: "o/r", Number: 2, Kind: "issue", Stage: 0, Modifiers: []string{modBlocked}}
	stageTrackerBlockedOnPR(&outside, "", "blocked outside-event: a date", "", nil)
	if outside.BlockedOwnerReason != "" || outside.BlockedOutsideReason == "" {
		t.Fatalf("outside reason misread: %+v", outside)
	}
}
