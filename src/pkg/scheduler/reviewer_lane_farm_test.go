package scheduler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// farmLaneFile points the lane at a work file holding rows and restores the
// package state the farm seams touch.
func farmLaneFile(t *testing.T, rows ...ciFailingRow) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ci-failing.json")
	data, err := json.Marshal(map[string]any{"escalated": rows})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	orig := ciFailingPath
	ciFailingPath = path
	resetReviewerLaneInPodOffers()
	t.Cleanup(func() {
		ciFailingPath = orig
		SetReviewerLaneFarmClaimed(nil)
		resetReviewerLaneInPodOffers()
	})
}

func farmLaneRow(number int, age time.Duration, labels ...string) ciFailingRow {
	return ciFailingRow{
		Number: number, Repo: "acme/widget", Title: "escalated", Labels: labels,
		Escalated: true, HiveBotAuthored: true, CreatedAt: time.Now().Add(-age),
	}
}

// The exported lane is exactly the in-pod adjudicator's rows (escalated,
// hive-authored, no verdict label yet), oldest first, and tells an unreadable
// work file from an empty lane.
func TestReviewerLaneRowsMatchTheInPodLane(t *testing.T) {
	notEscalated := farmLaneRow(5, time.Hour)
	notEscalated.Escalated = false
	notHive := farmLaneRow(6, time.Hour)
	notHive.HiveBotAuthored = false
	farmLaneFile(t,
		farmLaneRow(1, time.Hour),
		farmLaneRow(2, 3*time.Hour),
		farmLaneRow(3, 2*time.Hour, ReviewerPassedLabel),
		farmLaneRow(4, 2*time.Hour, ReviewerHandoffLabel),
		farmLaneRow(7, 2*time.Hour, ReviewerRecommendCloseLabel),
		notEscalated, notHive,
	)
	rows, ok := ReviewerLaneRows()
	if !ok || len(rows) != 2 || rows[0].Number != 2 || rows[1].Number != 1 {
		t.Fatalf("rows = %+v ok=%v, want #2 then #1 (oldest first, adjudicated and foreign rows left out)", rows, ok)
	}
	if rows[0].Repo != "acme/widget" || rows[0].Title != "escalated" || rows[0].CreatedAt.IsZero() {
		t.Fatalf("row shape = %+v", rows[0])
	}
	ciFailingPath = filepath.Join(t.TempDir(), "missing.json")
	if rows, ok := ReviewerLaneRows(); ok || rows != nil {
		t.Fatalf("an unreadable work file returned rows=%v ok=%v, want nil and false", rows, ok)
	}
}

// A row carries the head the work file lists, and the file's own write time is
// readable, so a verdict can be told from a later escalation.
func TestReviewerLaneRowsCarryTheListedHead(t *testing.T) {
	row := farmLaneRow(1, time.Hour)
	row.HeadSHA = "aaa"
	farmLaneFile(t, row)
	rows, _ := ReviewerLaneRows()
	if len(rows) != 1 || rows[0].HeadSHA != "aaa" {
		t.Fatalf("rows = %+v, want the listed head aaa", rows)
	}
	if ReviewerLaneListedAt().IsZero() {
		t.Fatal("a written work file has no write time")
	}
	ciFailingPath = filepath.Join(t.TempDir(), "missing.json")
	if at := ReviewerLaneListedAt(); !at.IsZero() {
		t.Fatalf("a missing work file was written at %v", at)
	}
}

// A row a farm adjudicator holds is left out of the in-pod work list and its
// count, and comes back when the claim is gone. The farm's own listing still
// shows it.
func TestInPodLaneLeavesOutFarmClaimedRows(t *testing.T) {
	farmLaneFile(t, farmLaneRow(1, 3*time.Hour), farmLaneRow(2, 2*time.Hour))
	data, err := os.ReadFile(ciFailingPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := reviewerWorkRows(data); len(got) != 2 {
		t.Fatalf("in-pod rows with no farm = %d, want 2", len(got))
	}
	SetReviewerLaneFarmClaimed(func(repo string, number int) bool { return repo == "acme/widget" && number == 1 })
	got := reviewerWorkRows(data)
	if len(got) != 1 || got[0].Number != 2 {
		t.Fatalf("in-pod rows = %+v, want only #2 while a farm worker holds #1", got)
	}
	if list := formatReviewerWorkList(data); strings.Contains(list, "#1 ") || !strings.Contains(list, "#2") {
		t.Fatalf("in-pod work list = %q, want #2 and not #1", list)
	}
	if rows, _ := ReviewerLaneRows(); len(rows) != 2 {
		t.Fatalf("farm listing = %d rows, want both (the listing shows who holds a row)", len(rows))
	}
	SetReviewerLaneFarmClaimed(nil)
	if got := reviewerWorkRows(data); len(got) != 2 {
		t.Fatalf("in-pod rows after the claim is gone = %d, want 2", len(got))
	}
}

// A kick hands the in-pod adjudicator the oldest rows up to its cap; exactly
// those are withheld from the farm, for the hold window and no longer, and a
// row a farm worker holds is never handed to the in-pod adjudicator.
func TestInPodOfferHoldsOnlyItsOwnRowsForTheWindow(t *testing.T) {
	farmLaneFile(t,
		farmLaneRow(1, 5*time.Hour), farmLaneRow(2, 4*time.Hour), farmLaneRow(3, 3*time.Hour),
		farmLaneRow(4, 2*time.Hour), farmLaneRow(5, time.Hour),
	)
	now := time.Now()
	if ReviewerLaneInPodOffered("acme/widget", 1, now) {
		t.Fatal("a row is held before any kick offered it")
	}
	SetReviewerLaneFarmClaimed(func(_ string, number int) bool { return number == 2 })
	noteReviewerLaneInPodOffer(now)
	want := map[int]bool{1: true, 2: false, 3: true, 4: true, 5: false}
	for number, held := range want {
		if got := ReviewerLaneInPodOffered("Acme/Widget", number, now.Add(time.Minute)); got != held {
			t.Fatalf("#%d held = %v, want %v (cap %d, oldest first, farm-claimed #2 skipped)", number, got, held, reviewerMaxPRsPerKick)
		}
	}
	if !ReviewerLaneInPodOffered("acme/widget", 1, now.Add(ReviewerLaneInPodHoldWindow-time.Second)) {
		t.Fatal("the hold ended before its window")
	}
	if ReviewerLaneInPodOffered("acme/widget", 1, now.Add(ReviewerLaneInPodHoldWindow)) {
		t.Fatal("the hold outlived its window")
	}
	// A later kick drops expired entries and records its own.
	later := now.Add(2 * ReviewerLaneInPodHoldWindow)
	SetReviewerLaneFarmClaimed(func(_ string, number int) bool { return number != 5 })
	noteReviewerLaneInPodOffer(later)
	reviewerLaneInPodOffers.mu.Lock()
	n := len(reviewerLaneInPodOffers.at)
	reviewerLaneInPodOffers.mu.Unlock()
	if n != 1 || !ReviewerLaneInPodOffered("acme/widget", 5, later) {
		t.Fatalf("after a later kick the record holds %d rows, want only #5", n)
	}
	// An unreadable work file records nothing and does not panic.
	ciFailingPath = filepath.Join(t.TempDir(), "missing.json")
	noteReviewerLaneInPodOffer(later)
}
