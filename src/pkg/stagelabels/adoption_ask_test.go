package stagelabels

import (
	"path/filepath"
	"testing"
	"time"
)

// The question maintainer_policy: ask puts to the owner
// (hivecommons/hive#27329): noted once per head, closed by an answer or a
// later reroute, forgotten when the policy stops asking, kept on a restart.
func TestStoreAdoptionAsk(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "s.json")
	st := NewStore(path, func() time.Time { return now })
	key := Key("hivecommons/hive", 27329)
	get := func() Record {
		r, _ := st.Get(key)
		return r
	}
	wantOpen := func(step, head string, want bool) {
		t.Helper()
		if _, open := get().AdoptionAskOpen(head); open != want {
			t.Fatalf("%s: question on %q open = %v, want %v: %+v", step, head, open, want, get())
		}
	}

	st.NoteAdoptionAsked(key, "aaa", now)
	if _, ok := st.Get(key); ok {
		t.Fatal("a question on an unknown pull request created a record")
	}
	st.Observe(key, ReturnedToContributor, "check-failing:unit")

	// Nothing to answer, nothing to drop, no head to ask about.
	st.NoteAdoptionAsked(key, "", now)
	st.AnswerAdoptionAsk(key)
	st.DropAdoptionAsk(key)
	if r := get(); r.AdoptAskedHead != "" || !r.AdoptAskedAt.IsZero() || r.AdoptAskAnswered {
		t.Fatalf("a call with no question standing recorded one: %+v", r)
	}
	wantOpen("before asking", "", false)

	st.NoteAdoptionAsked(key, "aaa", now)
	wantOpen("asked", "aaa", true)
	wantOpen("asked about another head", "bbb", false)

	// Asking the same head again keeps the time and the answer.
	st.AnswerAdoptionAsk(key)
	st.AnswerAdoptionAsk(key)
	st.NoteAdoptionAsked(key, "aaa", now.Add(time.Hour))
	if r := get(); !r.AdoptAskedAt.Equal(now) || !r.AdoptAskAnswered {
		t.Fatalf("asking the same head again moved the time or lost the answer: %+v", r)
	}
	wantOpen("answered", "aaa", false)

	// A new head is a new question; rerouting after it answers it.
	st.NoteAdoptionAsked(key, "bbb", now.Add(2*time.Hour))
	wantOpen("new head", "bbb", true)
	st.NoteReroute(key, "bbb", "somebody", "operator", "carried-elsewhere", now.Add(3*time.Hour))
	wantOpen("rerouted after the question", "bbb", false)
	st.NoteAdoptionAsked(key, "ccc", now.Add(4*time.Hour))
	wantOpen("rerouted before the question", "ccc", true)

	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	reloaded := NewStore(path, func() time.Time { return now })
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	again, _ := reloaded.Get(key)
	if since, open := again.AdoptionAskOpen("ccc"); !open || !since.Equal(now.Add(4*time.Hour)) {
		t.Fatalf("the question did not survive a reload: %+v", again)
	}

	st.DropAdoptionAsk(key)
	if r := get(); r.AdoptAskedHead != "" || !r.AdoptAskedAt.IsZero() || r.AdoptAskAnswered {
		t.Fatalf("dropping the question left it behind: %+v", r)
	}
}

// The author's word on the pull request while the question stands
// (hivecommons/hive#29407): the bounded wait an ask_wait "0" question gives a
// connected but idle relay counts from the later of it and the question, and
// a new head drops it with the old question's answer.
func TestStoreAdoptionAskProgress(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	st := NewStore("", func() time.Time { return now })
	key := Key("hivecommons/hive", 29407)
	st.Observe(key, ReturnedToContributor, "check-failing:unit")
	get := func() Record {
		r, _ := st.Get(key)
		return r
	}
	wantSince := func(step string, want time.Time) {
		t.Helper()
		if since, open := get().AdoptionAskSince("aaa"); !open || !since.Equal(want) {
			t.Fatalf("%s: ask since = %s, %v; want %s: %+v", step, since, open, want, get())
		}
	}

	// Nothing to note without a question, and only forward.
	st.NoteAdoptionAskProgress(key, now)
	if r := get(); !r.AdoptAskProgressAt.IsZero() {
		t.Fatalf("progress without a question recorded one: %+v", r)
	}
	st.NoteAdoptionAsked(key, "aaa", now)
	wantSince("asked", now)
	st.NoteAdoptionAskProgress(key, now.Add(-time.Hour))
	if r := get(); !r.AdoptAskProgressAt.IsZero() {
		t.Fatalf("a word older than the question moved the clock: %+v", r)
	}

	st.NoteAdoptionAskProgress(key, now.Add(2*time.Hour))
	wantSince("word after the question", now.Add(2*time.Hour))
	st.NoteAdoptionAskProgress(key, now.Add(time.Hour))
	wantSince("older word keeps the newest", now.Add(2*time.Hour))

	// A new head is a new question: the old word does not move its clock.
	st.NoteAdoptionAsked(key, "bbb", now.Add(3*time.Hour))
	if r := get(); !r.AdoptAskProgressAt.IsZero() {
		t.Fatalf("the word survived the new head's question: %+v", r)
	}
	if _, open := get().AdoptionAskSince("bbb"); !open {
		t.Fatalf("the new head's question is not open: %+v", get())
	}

	st.NoteAdoptionAsked(key, "ccc", now.Add(4*time.Hour))
	st.NoteAdoptionAskProgress(key, now.Add(5*time.Hour))
	st.DropAdoptionAsk(key)
	if r := get(); !r.AdoptAskProgressAt.IsZero() {
		t.Fatalf("dropping the question kept the word: %+v", r)
	}
}
