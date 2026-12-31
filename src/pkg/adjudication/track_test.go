package adjudication

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

var trackStart = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func after(minutes int) time.Time { return trackStart.Add(time.Duration(minutes) * time.Minute) }

func open(t *testing.T) *Track {
	t.Helper()
	tr, err := OpenTrack("")
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func observe(t *testing.T, tr *Track, at time.Time, ended string, ids ...string) {
	t.Helper()
	var asks []Ask
	for _, id := range ids {
		asks = append(asks, Ask{Repo: "o/r", ID: id, Revision: "r1"})
	}
	if err := tr.Observe(asks, at, func(string, string) string { return ended }); err != nil {
		t.Fatal(err)
	}
}

func recommendAt(t *testing.T, tr *Track, id string, what Recommendation, at time.Time, refused ...Refusal) {
	t.Helper()
	rec := Record{Repo: "o/r", ID: id, Type: TypeChange, Recommendation: what, Revision: "r1", At: at}
	rec.Refuse(refused)
	if err := tr.Recommended(rec, Kind{Type: TypeChange, Ask: "Approve?"}); err != nil {
		t.Fatal(err)
	}
}

func decide(t *testing.T, tr *Track, id string, means Recommendation, at time.Time) {
	t.Helper()
	if err := tr.Decided("O/R", id, Outcome{By: "sam", Decision: "x", Means: means, At: at}); err != nil {
		t.Fatal(err)
	}
}

func TestTrackReport(t *testing.T) {
	tr := open(t)
	ids := []string{"1", "2", "3", "4", "5", "6"}
	observe(t, tr, after(0), "", append(ids, "7")...)
	recommendAt(t, tr, "1", Approve, after(2))
	recommendAt(t, tr, "2", Approve, after(4))
	recommendAt(t, tr, "3", Approve, after(6), Refusal{Fact: FactCheckFailed}, Refusal{Fact: FactReviewUnfinished})
	recommendAt(t, tr, "4", Close, after(8))
	recommendAt(t, tr, "5", Hold, after(10))
	recommendAt(t, tr, "6", NeedsOwner, after(12))
	decide(t, tr, "1", Approve, after(20))
	decide(t, tr, "2", SendBack, after(20))
	decide(t, tr, "3", Approve, after(20))
	decide(t, tr, "5", "", after(20)) // handed on: nothing to agree with
	decide(t, tr, "7", Approve, after(20))
	decide(t, tr, "1", SendBack, after(60)) // taken back
	decide(t, tr, "1", SendBack, after(61)) // counted once

	got := tr.Report(after(90), 1)
	tot := got.Total
	if tot.Made != 6 || tot.Accepted != 1 || tot.Overridden != 1 || tot.LeftToOwner != 1 || tot.NoDecision != 1 || tot.Pending != 2 || tot.Reversed != 1 {
		t.Fatalf("totals = %+v", tot)
	}
	if tot.Agreement == nil || *tot.Agreement != 0.5 {
		t.Fatalf("agreement = %v, want 0.5", tot.Agreement)
	}
	if tot.Refused != 1 || tot.RefusedApproved != 1 || tot.RefusedFacts[FactCheckFailed] != 1 || tot.RefusedFacts[FactReviewUnfinished] != 1 {
		t.Fatalf("refused = %d, approved %d, facts %v", tot.Refused, tot.RefusedApproved, tot.RefusedFacts)
	}
	if tot.MedianWaitMinutes == nil || *tot.MedianWaitMinutes != 7 {
		t.Fatalf("median wait = %v, want 7", tot.MedianWaitMinutes)
	}
	if len(got.Days) != 1 || got.Days[0].Unanswered != 1 || len(got.Days[0].Kinds) != 1 || got.Kinds[0].Made != 6 {
		t.Fatalf("days = %+v, kinds = %+v", got.Days, got.Kinds)
	}
	if later := tr.Report(after(0).AddDate(0, 0, 3), 2); later.Total.Made != 0 || later.Total.Agreement != nil {
		t.Fatalf("a window without cases counts %+v", later.Total)
	}
}

// An item that leaves the board without a recorded decision ends its case, and
// a person's decision that arrives later still counts.
func TestTrackItemStopsAsking(t *testing.T) {
	tr := open(t)
	observe(t, tr, after(0), "", "1", "2")
	recommendAt(t, tr, "1", Approve, after(1))
	recommendAt(t, tr, "2", Approve, after(1))
	observe(t, tr, after(5), DecisionMerged, "2")
	if got := tr.Report(after(6), 1).Total; got.NoDecision != 1 || got.Pending != 1 {
		t.Fatalf("totals = %+v, want one ended and one pending", got)
	}
	decide(t, tr, "1", Approve, after(7))
	if got := tr.Report(after(8), 1).Total; got.Accepted != 1 || got.NoDecision != 0 {
		t.Fatalf("totals = %+v, want the late decision counted", got)
	}
}

func TestTrackAsksOncePerRevision(t *testing.T) {
	tr := open(t)
	fresh := tr.Fresh()
	observe(t, tr, after(0), "", "1")
	select {
	case <-fresh:
	default:
		t.Fatal("a new ask woke nobody")
	}
	fresh = tr.Fresh()
	observe(t, tr, after(1), "", "1")
	select {
	case <-fresh:
		t.Fatal("the same ask woke a waiter again")
	default:
	}
	for range MaxHandOuts {
		if _, spent := tr.Asked("o/r", "1", after(2)); spent {
			t.Fatal("spent before its last turn")
		}
		if err := tr.HandOut("o/r", "1", after(2)); err != nil {
			t.Fatal(err)
		}
	}
	since, spent := tr.Asked("o/r", "1", after(3))
	if !spent || !since.Equal(after(0)) {
		t.Fatalf("after %d turns: spent %v, since %v", MaxHandOuts, spent, since)
	}
	if _, spent := tr.Asked("o/r", "1", after(2).Add(handOutReset)); spent {
		t.Fatal("still spent after the reset")
	}
	if err := tr.Observe([]Ask{{Repo: "o/r", ID: "1", Revision: "r2"}}, after(4), nil); err != nil {
		t.Fatal(err)
	}
	if since, spent := tr.Asked("o/r", "1", after(4)); spent || !since.Equal(after(0)) {
		t.Fatalf("a new revision: spent %v, since %v, want new turns on the old clock", spent, since)
	}
}

func TestTrackSurvivesRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "track.json")
	tr, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	observe(t, tr, after(0), "", "1")
	recommendAt(t, tr, "1", Hold, after(3))
	decide(t, tr, "1", Hold, after(5))
	again, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Report(after(6), 1).Total; got.Accepted != 1 || got.MedianWaitMinutes == nil || *got.MedianWaitMinutes != 3 {
		t.Fatalf("after a restart = %+v", got)
	}
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTrack(file); err == nil {
		t.Fatal("a damaged record was read as an empty one")
	}
}

// Two writers sharing one record file keep both counts: every mutation takes
// the record's cross-process file lock and re-reads under it, the claim
// ledger's rule, so the second writer's save cannot erase the first's.
func TestTrackSharedBetweenWriters(t *testing.T) {
	file := filepath.Join(t.TempDir(), "track.json")
	first, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	second, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	recommendAt(t, first, "1", Hold, after(3))
	recommendAt(t, second, "2", Close, after(4))
	decide(t, second, "2", Close, after(5))
	again, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Report(after(6), 1).Total; got.Made != 2 || got.Accepted != 1 {
		t.Fatalf("after two writers = made %d accepted %d, want both records and the one decision", got.Made, got.Accepted)
	}
}

// A lock another holder keeps makes a mutation process-local: it neither
// fails nor writes over the shared file.
func TestTrackLockBusyStaysProcessLocal(t *testing.T) {
	file := filepath.Join(t.TempDir(), "track.json")
	tr, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	filelock.MarkBusyForTest(file + ".lock")
	t.Cleanup(filelock.ResetForTest)
	recommendAt(t, tr, "1", Hold, after(3))
	if got := tr.Report(after(4), 1).Total; got.Made != 1 {
		t.Fatalf("in memory = made %d, want the process-local record", got.Made)
	}
	again, err := OpenTrack(file)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Report(after(4), 1).Total; got.Made != 0 {
		t.Fatalf("on disk = made %d, want nothing written through a busy lock", got.Made)
	}
}

// A decision read from the forge counts only on an item the record knows:
// whole repositories merge and close every hour, and a decision on an item
// the adjudicator was never offered changes nothing (hivecommons/hive#28820).
func TestTrackDecidedKnown(t *testing.T) {
	tr := open(t)
	observe(t, tr, after(0), "", "1", "2")
	recommendAt(t, tr, "1", Approve, after(2))
	merge := Outcome{By: "sam", Decision: DecisionMerged, Means: Approve, At: after(3)}
	if err := tr.DecidedKnown("O/R", "9", merge); err != nil {
		t.Fatal(err)
	}
	got := tr.Report(after(4), 1)
	if got.Total.Made != 1 || got.Total.Pending != 1 || len(got.Days) != 1 || got.Days[0].Unanswered != 0 {
		t.Fatalf("a merge of an unknown item counted: %+v %+v", got.Total, got.Days)
	}
	if err := tr.DecidedKnown("O/R", "2", merge); err != nil {
		t.Fatal(err)
	}
	if err := tr.DecidedKnown("O/R", "1", merge); err != nil {
		t.Fatal(err)
	}
	got = tr.Report(after(5), 1)
	if got.Total.Accepted != 1 || got.Days[0].Unanswered != 1 {
		t.Fatalf("an asking item's merge is its decision, an unanswered one counted: %+v %+v", got.Total, got.Days)
	}
}

// A revert of a merged change marks the case taken back, within the same
// week a changed decision counts in, and only once (hivecommons/hive#28820).
func TestTrackReverted(t *testing.T) {
	tr := open(t)
	observe(t, tr, after(0), "", "1", "2")
	recommendAt(t, tr, "1", Approve, after(2))
	decide(t, tr, "1", Approve, after(3))
	if err := tr.Reverted("O/R", "9", after(4)); err != nil {
		t.Fatal(err)
	}
	if err := tr.Reverted("O/R", "1", after(2)); err != nil {
		t.Fatal(err)
	}
	if err := tr.Reverted("O/R", "1", after(3).Add(reversalWindow+time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := tr.Report(after(4), 1).Total; got.Reversed != 0 {
		t.Fatalf("a revert of an unknown item, before the decision or past the week counted: %+v", got)
	}
	if err := tr.Reverted("O/R", "1", after(4)); err != nil {
		t.Fatal(err)
	}
	if err := tr.Reverted("O/R", "1", after(5)); err != nil {
		t.Fatal(err)
	}
	if got := tr.Report(after(6), 1).Total; got.Reversed != 1 || got.Accepted != 1 {
		t.Fatalf("a revert within the week marks the case taken back once: %+v", got)
	}
}
