package stagelabels

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// moveWords is the log as "key from>to" words, in order.
func moveWords(moves []Move) string {
	var out []string
	for _, m := range moves {
		w := m.Key + " " + m.From.String() + ">" + m.To.String()
		if m.Regressed {
			w += "!"
		}
		out = append(out, w)
	}
	return strings.Join(out, ", ")
}

// Every move is kept, however often an item flaps, also after the item has
// left the store and after a restart.
func TestMovesOutliveTheRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	began := now
	clock := func() time.Time { return now }
	st := NewStore(path, clock)
	const key, rounds = "acme/widgets#1", HistoryLimit * 2
	moves := 0
	for range rounds {
		for _, stage := range []Stage{ReviewPending, Fixing} {
			now = now.Add(time.Hour)
			st.ObserveHead(key, now.String(), stage, "ci:red(3 checks)")
			moves++
		}
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Hour)
	st.Observe(key, None, "")
	st.Observe(TrustPromotionKey("someone"), Actionable, "")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Get(key); ok {
		t.Fatal("the record is still there")
	}

	again := NewStore(path, clock)
	got, from := again.Moves(began)
	if len(got) != moves+1 || got[len(got)-1].To != None || got[0].From != None {
		t.Fatalf("%d moves, want %d: %s", len(got), moves+1, moveWords(got))
	}
	if from.Before(began) || from.After(began.Add(3*time.Hour)) {
		t.Errorf("complete from %v", from)
	}
	if got[1].Reason != "ci:red" {
		t.Errorf("reason = %q, want its class", got[1].Reason)
	}
}

// The first log starts with what the records still hold, once.
func TestMovesStartFromTheRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	st := NewStore(path, func() time.Time { return now })
	st.Observe("acme/widgets#1", Claimed, "a")
	now = now.AddDate(0, 1, 0)
	st.Observe("acme/widgets#1", CoveredByPR, "b")
	st.moves = nil // as if an earlier version had recorded them
	for range 2 {
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
		st.Observe("acme/widgets#2", Claimed, "c")
	}
	got, from := st.Moves(time.Time{})
	if w := moveWords(got); len(got) != 3 || !strings.HasPrefix(w, "acme/widgets#1") || !strings.HasSuffix(w, "acme/widgets#2 "+None.String()+">"+Claimed.String()) {
		t.Errorf("moves = %s", w)
	}
	if !from.Equal(time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("complete from %v", from)
	}
	// Only the months asked for, and still from when it is complete.
	if got, again := st.Moves(now); len(got) != 2 || !again.Equal(from) {
		t.Errorf("this month = %s from %v", moveWords(got), again)
	}
}

func TestMovesUndoneAndSeenTwice(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 12, 29, 10, m, 0, 0, time.UTC) }
	got := settleMoves([]Move{
		{Key: "a#1", To: Claimed, At: at(0)},
		{Key: "a#1", From: Claimed, To: ReviewPending, At: at(1)},
		{Key: "a#1", From: Claimed, To: ReviewPending, At: at(2)}, // the other pod
		{Key: "a#2", To: Claimed, At: at(3)},
		{Key: "a#1", From: ReviewPending, To: Fixing, At: at(4)},
		{Key: "a#1", From: Fixing, To: ReviewPending, At: at(5), Undone: true},
		{Key: "a#1", From: ReviewPending, To: Reviewed, At: at(6)},
		{Key: "a#3", From: Fixing, To: ReviewPending, At: at(7), Undone: true}, // of a month no longer kept
	})
	want := moveWords([]Move{{Key: "a#1", To: Claimed}, {Key: "a#1", From: Claimed, To: ReviewPending}, {Key: "a#2", To: Claimed}, {Key: "a#1", From: ReviewPending, To: Reviewed}})
	if moveWords(got) != want {
		t.Errorf("settled = %s\nwant %s", moveWords(got), want)
	}
}

func TestMovesRetentionAndDamage(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	dir := filepath.Join(filepath.Dir(path), movesDir)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if err := appendMoves(dir, []Move{{Key: "a#1", To: Claimed, At: now.AddDate(0, -5, 0)}, {Key: "a#1", To: Fixing, At: now.AddDate(0, -2, 0)}}); err != nil {
		t.Fatal(err)
	}
	month := filepath.Join(dir, "2026-10"+movesExt)
	f, err := os.OpenFile(month, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{torn\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	st := NewStore(path, func() time.Time { return now })
	st.Observe("a#2", Claimed, "")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Moves(time.Time{})
	if len(got) != 2 || got[0].To != Fixing || got[1].Key != "a#2" {
		t.Errorf("moves = %s", moveWords(got))
	}
	SetMoveRetention(20 * 24 * time.Hour)
	t.Cleanup(func() { SetMoveRetention(0) })
	now = now.Add(2 * movesPruneWait)
	st.Observe("a#3", Claimed, "")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Moves(time.Time{}); len(got) != 2 || got[0].Key != "a#2" {
		t.Errorf("with a shorter retention = %s", moveWords(got))
	}
	if _, err := os.Stat(month); !os.IsNotExist(err) {
		t.Errorf("the old month is still there: %v", err)
	}
}

// A closed item the sweep stopped listing left the pipeline when it was last
// seen, not when its record was pruned.
func TestPrunedRecordLeaves(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	seen := now
	st := NewStore(path, func() time.Time { return now })
	st.Observe("a#1", MergeQueue, "")
	now = now.AddDate(0, 0, 20)
	st.Prune(14 * 24 * time.Hour)
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Moves(time.Time{})
	if len(got) != 2 || got[1].To != None || !got[1].At.Equal(seen) {
		t.Errorf("moves = %+v", got)
	}
}

// An item dropped by Forget — its closing PR merged, a tracker
// autoclosed — left the pipeline too: without a move its last stage never
// ends. An unstaged, unseen or trust item notes nothing.
func TestForgottenItemLeaves(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	st := NewStore(path, func() time.Time { return now })
	st.Observe("acme/widgets#1", PRInProgress, "pr:123")
	st.Observe(TrustPromotionKey("someone"), Actionable, "")
	now = now.Add(time.Hour)
	st.Forget("acme/widgets#1")
	st.Forget("acme/widgets#2") // never seen
	st.Forget(TrustPromotionKey("someone"))
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Moves(time.Time{})
	if len(got) != 2 || got[1].To != None || got[1].From != PRInProgress || !got[1].At.Equal(now) {
		t.Errorf("moves = %s", moveWords(got))
	}
}

// A store without a file, as in tests and dry runs, keeps none.
func TestMovesWithoutAFile(t *testing.T) {
	st := NewStore("", nil)
	st.Observe("a#1", Claimed, "")
	if got, from := st.Moves(time.Time{}); got != nil || !from.IsZero() || len(st.moves) != 0 {
		t.Errorf("moves = %v from %v, %d waiting", got, from, len(st.moves))
	}
}

// A log that cannot be written costs no save, and starts whole once it can.
func TestMovesWaitForTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFile)
	dir := filepath.Join(filepath.Dir(path), movesDir)
	if err := os.WriteFile(dir, []byte("in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := NewStore(path, func() time.Time { return time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC) })
	st.Observe("a#1", Claimed, "")
	if err := st.Save(); err != nil {
		t.Fatalf("the store must save: %v", err)
	}
	if !st.Dirty() {
		t.Error("nothing asks for another try")
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil { // and an empty directory is no log yet
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if got, began := st.Moves(time.Time{}); len(got) != 1 || began.IsZero() || st.Dirty() {
		t.Errorf("moves = %+v from %v, dirty %v", got, began, st.Dirty())
	}
}
