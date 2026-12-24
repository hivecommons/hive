package stagelabels

import (
	"reflect"
	"testing"
	"time"
)

// A move the flap guard refuses never reached the label, so undoing it must
// leave the record as it was: same stage, same clock, same history
// (projectbluefin/server#878).
func TestUndoSuppressedMoveLeavesNoTrace(t *testing.T) {
	const key = "acme/widgets#42"
	for _, tc := range []struct {
		name          string
		first, second Stage
	}{
		{"backward move written, forward move refused", Reviewed, ReviewPending},
		{"forward move written, backward move refused", ReviewPending, Reviewed},
	} {
		now := time.Date(2026, 12, 24, 8, 20, 0, 0, time.UTC)
		st := NewStore("", func() time.Time { return now })
		st.ObserveHead(key, "head", tc.first, "first")
		now = now.Add(time.Minute)
		st.ObserveHead(key, "head", tc.second, "second")
		st.NoteActivity(key, Activity{Head: "head", Comments: 1}) // clears the dampener
		want, _ := st.Get(key)
		for range 4 {
			now = now.Add(time.Minute)
			st.ObserveHead(key, "head", tc.first, "first")
			st.UndoSuppressedMove(key, tc.second, "second")
		}
		got, _ := st.Get(key)
		if got.Stage != want.Stage || len(got.History) != len(want.History) {
			t.Errorf("%s: stage %s with %d history entries, want %s with %d", tc.name, got.Stage, len(got.History), want.Stage, len(want.History))
			continue
		}
		want.LastSeen = now
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: record changed:\n got %+v\nwant %+v", tc.name, got, want)
		}
		// Nothing to undo: only the reason is refreshed.
		st.UndoSuppressedMove(key, tc.second, "second again")
		if got, _ = st.Get(key); got.Reason != "second again" || len(got.History) != len(want.History) {
			t.Errorf("%s: nothing to undo: %+v", tc.name, got)
		}
	}
}
