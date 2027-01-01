package stagelabels

import (
	"path/filepath"
	"testing"
	"time"
)

// hivecommons/hive#29407: the author's comments and reviews move the ask_idle
// bound on the head the question stands on, only forward, and a new question
// starts it again from the question.
func TestStoreAdoptionAskAuthorActivity(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	st := NewStore(filepath.Join(t.TempDir(), "s.json"), func() time.Time { return now })
	key := Key("hivecommons/hive", 29407)
	since := func(head string) time.Time {
		t.Helper()
		r, _ := st.Get(key)
		at, _ := r.AdoptionAskIdleSince(head)
		return at
	}
	st.Observe(key, ReturnedToContributor, "check-failing:unit")
	st.NoteAdoptionAsked(key, "aaa", now)
	if got := since("aaa"); !got.Equal(now) {
		t.Fatalf("idle bound starts at %s, want the question %s", got, now)
	}
	st.NoteAdoptionAskAuthorActivity(key, "aaa", now.Add(-time.Minute))
	st.NoteAdoptionAskAuthorActivity(key, "bbb", now.Add(time.Hour))
	if got := since("aaa"); !got.Equal(now) {
		t.Fatalf("activity before the question or on another head moved the bound to %s", got)
	}
	st.NoteAdoptionAskAuthorActivity(key, "aaa", now.Add(time.Hour))
	st.NoteAdoptionAskAuthorActivity(key, "aaa", now.Add(30*time.Minute))
	if got := since("aaa"); !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("idle bound = %s, want the author's latest activity %s", got, now.Add(time.Hour))
	}
	st.NoteAdoptionAsked(key, "bbb", now.Add(2*time.Hour))
	if r, _ := st.Get(key); !r.AdoptAskAuthorActiveAt.IsZero() {
		t.Fatalf("a new question kept the old activity: %+v", r)
	}
	st.NoteAdoptionAskAuthorActivity(key, "bbb", now.Add(3*time.Hour))
	st.DropAdoptionAsk(key)
	if r, _ := st.Get(key); !r.AdoptAskAuthorActiveAt.IsZero() {
		t.Fatalf("dropping the question kept the activity: %+v", r)
	}
}
