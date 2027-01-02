package scheduler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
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
	holdReviewerLaneRows(reviewerLaneKickRows(), "adjudicator", now)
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
	holdReviewerLaneRows(reviewerLaneKickRows(), "adjudicator", later)
	reviewerLaneInPodOffers.mu.Lock()
	n := len(reviewerLaneInPodOffers.at)
	reviewerLaneInPodOffers.mu.Unlock()
	if n != 1 || !ReviewerLaneInPodOffered("acme/widget", 5, later) {
		t.Fatalf("after a later kick the record holds %d rows, want only #5", n)
	}
	// An unreadable work file records nothing and does not panic.
	ciFailingPath = filepath.Join(t.TempDir(), "missing.json")
	holdReviewerLaneRows(reviewerLaneKickRows(), "adjudicator", later)
}

// hivecommons/hive#28782: building the adjudicator's kick holds nothing. The
// hold starts when the kick is delivered, and only for the rows it carried.
func TestReviewerLaneHoldStartsAtDelivery(t *testing.T) {
	farmLaneFile(t, farmLaneRow(1, 2*time.Hour), farmLaneRow(2, time.Hour))
	level := reviewerLaneMinACMMLevel
	s := New(&config.Config{ACMMLevel: &level, Agents: map[string]config.AgentConfig{"adjudicator": {Enabled: true, Role: RoleReviewer}}}, slog.Default())
	now := time.Now()
	msgs := s.BuildKickMessages(&github.ActionableResult{}, []string{"adjudicator"})
	if len(msgs) != 1 || len(msgs[0].reviewerLaneRows) != 2 {
		t.Fatalf("messages = %+v, want one kick carrying two rows", msgs)
	}
	if ReviewerLaneInPodOffered("acme/widget", 1, now) {
		t.Fatal("a kick that was only built holds its rows")
	}
	RecordReviewerLaneKick(KickMessage{Agent: "adjudicator", Message: "review this"}, now)
	if ReviewerLaneInPodOffered("acme/widget", 1, now) {
		t.Fatal("a review kick to the same agent holds the adjudication rows")
	}
	RecordReviewerLaneKick(msgs[0], now)
	if !ReviewerLaneInPodOffered("acme/widget", 1, now) || !ReviewerLaneInPodOffered("acme/widget", 2, now) {
		t.Fatal("a delivered kick does not hold its rows")
	}
}

// hivecommons/hive#29507: a failover release ends a hold only for the
// delivery that created it and only once that delivery's turn is over. A
// withheld or failed kick holds nothing itself (#28782), so releasing the
// very message that was just delivered is the one shape where row-keyed
// deletion looks correct — the harmful shapes (a live turn's holds, another
// agent's holds) must keep them.
func TestReleaseReviewerLaneKickEndsOnlyItsOwnEndedHolds(t *testing.T) {
	farmLaneFile(t, farmLaneRow(1, 2*time.Hour), farmLaneRow(2, time.Hour))
	now := time.Now()
	rows := []string{"acme/widget#1", "acme/widget#2"}
	askAPerson := []ReviewerLaneYourTurnItem{{Repo: "acme/widget", Number: 3, ID: "turn-3"}}

	// A delivered adjudicator kick holds its rows and the items that ask a
	// person; a provider gate withholds the next one (#29504's headline
	// trigger) while the delivered turn is still working them.
	RecordReviewerLaneKick(KickMessage{Agent: "adjudicator", reviewerLaneRows: rows, reviewerLaneYourTurnItems: askAPerson}, now)
	withheld := KickMessage{Agent: "adjudicator", reviewerLaneRows: rows, reviewerLaneYourTurnItems: askAPerson}
	ReleaseReviewerLaneKick(withheld, func(string, time.Time) bool { return false })
	if !ReviewerLaneInPodOffered("acme/widget", 1, now) || !ReviewerLaneInPodOffered("acme/widget", 2, now) || !ReviewerLaneInPodOffered("acme/widget", 3, now) {
		t.Fatal("a withheld kick released the holds of a turn still working them")
	}
	// No turn-ended evidence at all (no governor outcome record wired) keeps
	// them too: the hold window alone decides, the fail-safe side of #26216.
	ReleaseReviewerLaneKick(withheld, nil)
	if !ReviewerLaneInPodOffered("acme/widget", 1, now) {
		t.Fatal("a withheld kick without turn evidence released a hold")
	}
	// Once the creating delivery's turn is over, the release ends its holds
	// so the direct adjudicator lane may claim the rows.
	ReleaseReviewerLaneKick(withheld, func(agent string, deliveredAt time.Time) bool {
		return agent == "adjudicator" && deliveredAt.Equal(now)
	})
	if ReviewerLaneInPodOffered("acme/widget", 1, now) || ReviewerLaneInPodOffered("acme/widget", 2, now) || ReviewerLaneInPodOffered("acme/widget", 3, now) {
		t.Fatal("a withheld kick kept a finished delivery's holds from the direct adjudicator lane")
	}

	// A replica's failed kick never touches the base lane's holds, ended or
	// not: one down lane says nothing about a turn another agent's pane is
	// still working.
	RecordReviewerLaneKick(KickMessage{Agent: "reviewer", reviewerLaneRows: rows}, now)
	ReleaseReviewerLaneKick(KickMessage{Agent: "reviewer-2", reviewerLaneRows: rows}, func(string, time.Time) bool { return true })
	if !ReviewerLaneInPodOffered("acme/widget", 1, now) || !ReviewerLaneInPodOffered("acme/widget", 2, now) {
		t.Fatal("a replica's failed kick released another agent's holds")
	}
}
