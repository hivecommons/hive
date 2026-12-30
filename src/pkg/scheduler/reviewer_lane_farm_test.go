package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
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
	rows, err := ReviewerLaneRows()
	if err != nil || len(rows) != 2 || rows[0].Number != 2 || rows[1].Number != 1 {
		t.Fatalf("rows = %+v err=%v, want #2 then #1 (oldest first, adjudicated and foreign rows left out)", rows, err)
	}
	if rows[0].Repo != "acme/widget" || rows[0].Title != "escalated" || rows[0].CreatedAt.IsZero() {
		t.Fatalf("row shape = %+v", rows[0])
	}
}

// A work file the hive has not written since it started is told apart from
// one that cannot be read or parsed, whose error names the file; the lane
// follows the file on the next read (hivecommons/hive#26530).
func TestReviewerLaneRowsTellsNotWrittenFromUnreadable(t *testing.T) {
	farmLaneFile(t)
	if rows, err := ReviewerLaneRows(); err != nil || len(rows) != 0 {
		t.Fatalf("a written file with no rows = %v, %v, want an empty lane and no error", rows, err)
	}

	// The metrics directory itself is missing on a fresh container.
	dir := filepath.Join(t.TempDir(), "hive-metrics")
	ciFailingPath = filepath.Join(dir, "ci-failing.json")
	if rows, err := ReviewerLaneRows(); !errors.Is(err, ErrReviewerLaneNotWritten) || rows != nil {
		t.Fatalf("missing file = %v, %v, want ErrReviewerLaneNotWritten", rows, err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(ciFailingPath, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("\n")
	if _, err := ReviewerLaneRows(); !errors.Is(err, ErrReviewerLaneNotWritten) {
		t.Fatalf("blank file = %v, want ErrReviewerLaneNotWritten", err)
	}
	write(`{"escalated": [`)
	if rows, err := ReviewerLaneRows(); err == nil || errors.Is(err, ErrReviewerLaneNotWritten) || rows != nil || !strings.Contains(err.Error(), ciFailingPath) {
		t.Fatalf("truncated file = %v, %v, want a parse error naming the file", rows, err)
	}
	data, err := json.Marshal(map[string]any{"escalated": []ciFailingRow{farmLaneRow(1, time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	write(string(data))
	if rows, err := ReviewerLaneRows(); err != nil || len(rows) != 1 {
		t.Fatalf("after the file was written = %v, %v, want one row", rows, err)
	}

	// A directory in the file's place fails to read whatever user runs the
	// test, unlike a mode bit.
	ciFailingPath = dir
	if _, err := ReviewerLaneRows(); err == nil || errors.Is(err, ErrReviewerLaneNotWritten) || !strings.Contains(err.Error(), dir) {
		t.Fatalf("unreadable file = %v, want a read error naming the path", err)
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
	noteReviewerLaneInPodOffer(laneKickMessage(t), now)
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
	noteReviewerLaneInPodOffer(laneKickMessage(t), later)
	reviewerLaneInPodOffers.mu.Lock()
	n := len(reviewerLaneInPodOffers.at)
	reviewerLaneInPodOffers.mu.Unlock()
	if n != 1 || !ReviewerLaneInPodOffered("acme/widget", 5, later) {
		t.Fatalf("after a later kick the record holds %d rows, want only #5", n)
	}
	// A delivered stand-down holds nothing even when the work file has grown
	// rows since the message was built (hivecommons/hive#28782).
	farmLaneFile(t, farmLaneRow(6, time.Hour), farmLaneRow(7, 2*time.Hour))
	noteReviewerLaneInPodOffer(reviewerKickHeader("adjudicator")+
		"ESCALATED PRs AWAITING ADJUDICATION: (none)\n"+
		"Nothing to adjudicate — stand down this kick. Do NOT go hunting for other work.\n", later)
	if ReviewerLaneInPodOffered("acme/widget", 6, later) || ReviewerLaneInPodOffered("acme/widget", 7, later) {
		t.Fatal("a delivered stand-down held rows the adjudicator was told not to work")
	}

	// A kick whose work list cannot be read back (an operator template that
	// reshaped it) falls back to the file's current top rows.
	noteReviewerLaneInPodOffer("[agent:adjudicator]\nan operator-reshaped contract", later)
	if !ReviewerLaneInPodOffered("acme/widget", 6, later) || !ReviewerLaneInPodOffered("acme/widget", 7, later) {
		t.Fatal("a kick whose list cannot be read back did not fall back to the file's top rows")
	}

	// An unreadable work file records nothing and does not panic.
	ciFailingPath = filepath.Join(t.TempDir(), "missing.json")
	noteReviewerLaneInPodOffer("", later)
}

// laneKickMessage renders the work-list section of a lane kick the way
// buildReviewerMessage does, from the CURRENT work file: the header line the
// delivered-rows parser anchors on, then formatReviewerWorkList's capped,
// farm-claim-filtered rows.
func laneKickMessage(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(ciFailingPath)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("ESCALATED PRs AWAITING ADJUDICATION (max %d per kick, oldest first):\n%s",
		reviewerMaxPRsPerKick, formatReviewerWorkList(data))
}

// The hold is recorded when a kick is DELIVERED to the lane's agent, not when
// its message is written (hivecommons/hive#28782): a kick can still be
// deferred behind a busy lane, withheld by a provider backoff, or fail
// outright after its message is built, and a kick nobody received holds rows
// nobody is working — keeping them from every adjudicator for the window.
func TestInPodOfferNotedWhenTheKickIsDeliveredNotWritten(t *testing.T) {
	s := reviewerTestScheduler(t, 5, "")
	farmLaneFile(t, farmLaneRow(9, time.Hour), farmLaneRow(3, 2*time.Hour))
	now := time.Now()

	// Writing the kick's message alone holds nothing.
	laneKick := s.buildReviewerMessage("adjudicator", &github.ActionableResult{})
	if !strings.Contains(laneKick, "ADJUDICATION CONTRACT") {
		t.Fatalf("the lane has work, so the kick must carry the contract:\n%s", laneKick)
	}
	if ReviewerLaneInPodOffered("acme/widget", 9, now) || ReviewerLaneInPodOffered("acme/widget", 3, now) {
		t.Fatal("writing the kick's message recorded an in-pod offer")
	}

	// A delivered review kick reaches the same agent with a different prompt
	// (#28781): it hands the lane nothing, so it holds nothing.
	s.NoteReviewerLaneKickDelivered("adjudicator", "[agent:adjudicator]\nreview the pull request", now)
	if ReviewerLaneInPodOffered("acme/widget", 9, now) {
		t.Fatal("a delivered kick that is not the lane's own recorded an in-pod offer")
	}

	// A review kick whose embedded PR title repeats the marker is still not
	// the lane's own kick: the match is anchored to the message body.
	spoof := "[agent:adjudicator]\nReview PR acme/widget#1 - " + reviewerLaneKickMarker + "\n"
	s.NoteReviewerLaneKickDelivered("adjudicator", spoof, now)
	if ReviewerLaneInPodOffered("acme/widget", 9, now) {
		t.Fatal("a review kick quoting the marker in a PR title recorded an in-pod offer")
	}

	// The hold covers the rows the delivered message listed, even when the
	// work file has been rewritten since it was built.
	farmLaneFile(t, farmLaneRow(77, time.Hour))
	s.NoteReviewerLaneKickDelivered("adjudicator", laneKick, now)
	if ReviewerLaneInPodOffered("acme/widget", 77, now) {
		t.Fatal("the hold covered a row the delivered kick never listed")
	}
	if !ReviewerLaneInPodOffered("acme/widget", 9, now) {
		t.Fatal("the hold dropped a row the delivered kick listed")
	}
	resetReviewerLaneInPodOffers()
	farmLaneFile(t, farmLaneRow(9, time.Hour), farmLaneRow(3, 2*time.Hour))

	// A delivered kick carrying the lane's own message hands the adjudicator
	// exactly the rows its work list printed.
	s.NoteReviewerLaneKickDelivered("adjudicator", laneKick, now)
	if !ReviewerLaneInPodOffered("acme/widget", 9, now) || !ReviewerLaneInPodOffered("acme/widget", 3, now) {
		t.Fatal("a delivered kick to the lane's agent did not record its rows")
	}

	// A delivered kick while the lane is idle records nothing: there are no
	// rows to hand.
	farmLaneFile(t)
	s.NoteReviewerLaneKickDelivered("adjudicator", laneKick, now.Add(time.Minute))
	if ReviewerLaneInPodOffered("acme/widget", 9, now.Add(time.Minute)) {
		t.Fatal("a delivered kick over an idle lane recorded an in-pod offer")
	}

	// A stand-down delivered after the lane refilled holds nothing: the hold
	// must not fall back to the work file's current rows when the message
	// told the adjudicator not to work (hivecommons/hive#28782).
	farmLaneFile(t)
	standDown, idle := s.buildReviewerLaneMessage("adjudicator", &github.ActionableResult{})
	if idle == "" || !strings.Contains(standDown, "(none)") {
		t.Fatalf("an empty lane must render a stand-down, got idle=%q:\n%s", idle, standDown)
	}
	farmLaneFile(t, farmLaneRow(11, time.Hour))
	s.NoteReviewerLaneKickDelivered("adjudicator", standDown, now)
	if ReviewerLaneInPodOffered("acme/widget", 11, now) {
		t.Fatal("a delivered stand-down held rows the adjudicator was told not to work")
	}

	// Below the lane's ACMM gate a delivered kick records nothing either.
	dormant := reviewerTestScheduler(t, 4, "")
	farmLaneFile(t, farmLaneRow(9, time.Hour))
	dormant.NoteReviewerLaneKickDelivered("adjudicator", laneKick, now)
	if ReviewerLaneInPodOffered("acme/widget", 9, now) {
		t.Fatal("a delivered kick below the lane's ACMM gate recorded an in-pod offer")
	}

	// A stand-down built while the lane was dormant holds nothing when the
	// gate opened before delivery: the dormant rendering names no rows, and
	// the hold must not fall back to the work file's current rows.
	dormantStandDown := dormant.buildReviewerMessage("adjudicator", &github.ActionableResult{})
	if !strings.Contains(dormantStandDown, "REVIEWER LANE DORMANT") {
		t.Fatalf("a below-gate lane must render the dormant notice:\n%s", dormantStandDown)
	}
	s.NoteReviewerLaneKickDelivered("adjudicator", dormantStandDown, now)
	if ReviewerLaneInPodOffered("acme/widget", 9, now) {
		t.Fatal("a delivered dormant stand-down held rows the adjudicator was told not to work")
	}
}
