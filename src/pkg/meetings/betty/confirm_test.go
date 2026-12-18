package betty

import (
	"strings"
	"testing"
	"time"
)

// Regression tests for the 2026-12-06 Discord voice exchange (#21913,
// #21914): "Betty, Jonas, 9:30, Albany, California, quorum repo" followed a
// second later by "Can you confirm the final details". Neither asks the hive
// anything, yet both were filed as public betty-gap issues after the model
// answered them without a source. The first is dictation (a name, a time and
// a place), the second a bare confirmation request.

func TestConfirmationRequestClassification(t *testing.T) {
	cases := []struct {
		text  string
		ok    bool
		bare  bool
		label string
	}{
		{text: "can you confirm the final details", ok: true, bare: true},
		{text: "Could you please confirm that?", ok: true, bare: true},
		{text: "please confirm", ok: true, bare: true},
		{text: "can you confirm", ok: true, bare: true},
		{text: "did you get that", ok: true, bare: true},
		{text: "did you get all the details", ok: true, bare: true},
		{text: "read that back", ok: true, bare: true},
		{text: "repeat the details please", ok: true, bare: true},
		{text: "can you double check the summary", ok: true, bare: true},
		{text: "can you confirm the release date", ok: true, bare: false},
		{text: "please verify the quorum repo is public", ok: true, bare: false},
		{text: "what is the release date", ok: false},
		{text: "jonas 930 albany california quorum repo", ok: false},
		{text: "tell me about the release", ok: false},
	}
	for _, tc := range cases {
		obj, ok := confirmationRequest(tc.text)
		if ok != tc.ok {
			t.Errorf("confirmationRequest(%q) ok = %v, want %v (object %q)", tc.text, ok, tc.ok, obj)
			continue
		}
		if got := bareConfirmationRequest(tc.text); got != tc.bare {
			t.Errorf("bareConfirmationRequest(%q) = %v, want %v", tc.text, got, tc.bare)
		}
	}
}

// A bare confirmation request is not a knowledge gap.
func TestGapWorthySkipsConfirmationRequest(t *testing.T) {
	e := New(testSettings(), Deps{})
	cases := []struct {
		text   string
		spoken bool
		byName bool
		want   bool
	}{
		{text: "can you confirm the final details", spoken: true, byName: true, want: false},
		{text: "Can you confirm the final details?", spoken: true, byName: true, want: false},
		{text: "read that back", spoken: true, byName: true, want: false},
		// A confirmation that names a subject is still a question.
		{text: "can you confirm the release date", spoken: true, byName: true, want: true},
	}
	for _, tc := range cases {
		p := &pending{
			line:      Line{Text: tc.text, Spoken: tc.spoken},
			trig:      Trigger{Rest: strings.Join(words(tc.text), " "), ByName: tc.byName},
			addressed: true,
		}
		if got := e.gapWorthy(p); got != tc.want {
			t.Errorf("gapWorthy(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

// The dictated detail line is not a gap even though it names Betty: it asks
// nothing, and filing it would publish a name, a time and a place (#21913).
func TestGapWorthySkipsDictatedDetails(t *testing.T) {
	e := New(testSettings(), Deps{})
	e.roster["jonas"] = true
	cases := []struct {
		text string
		want bool
	}{
		{text: "jonas 930 albany california quorum repo", want: false},
		// Speech-to-text may punctuate dictation as a question; naming
		// another person in the room still makes it a remark, not a query.
		{text: "jonas 930 albany california quorum repo?", want: false},
		// A real request that merely is not phrased as a question still
		// counts ("walk me through ...").
		{text: "walk me through the hotfix release policy", want: true},
		{text: "what is the release policy", want: true},
	}
	for _, tc := range cases {
		p := &pending{
			line:      Line{Text: tc.text, Spoken: true},
			trig:      Trigger{Rest: strings.Join(words(tc.text), " "), ByName: true},
			addressed: true,
		}
		if got := e.gapWorthy(p); got != tc.want {
			t.Errorf("gapWorthy(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

// A bare confirmation request is answered by asking which details, with no
// model call and no gap.
func TestConfirmRequestAsksWhichDetails(t *testing.T) {
	llm := &fakeLLM{}
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/1"}
	r := newRig(t, testSettings(), llm)
	r.e.d.Gaps = store
	r.e.d.GapFiler = filer

	r.e.Observe(Line{Who: "Ana", Text: "Betty, can you confirm the final details?", Spoken: true})
	rep := r.reply()
	if rep.Text != "Which details should I confirm?" {
		t.Fatalf("reply %+v", rep)
	}
	if llm.n() != 0 {
		t.Fatalf("a bare confirmation must not spend a model call: %d", llm.n())
	}
	// The confirmation branch emits before any gap path, so the store is
	// already final when the reply arrives; no wait is needed.
	if got := store.List(); len(got) != 0 {
		t.Fatalf("confirmation request recorded as a gap: %+v", got)
	}
	if filed, _ := filer.counts(); filed != 0 {
		t.Fatalf("confirmation request filed %d times", filed)
	}
}

// After details were dictated, the same speaker's confirmation request reads
// them back instead of inventing an answer (#21913, #21914).
func TestConfirmRequestReadsBackDetails(t *testing.T) {
	llm := &fakeLLM{}
	store, err := NewGapStore(GapStoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	filer := &countingGapFiler{ref: "https://github.com/o/r/issues/2"}
	r := newRig(t, testSettings(), llm)
	r.e.d.Gaps = store
	r.e.d.GapFiler = filer

	r.e.Observe(Line{Who: "Ana", Text: "Betty, Jonas, 9:30, Albany, California, quorum repo.", Spoken: true})
	// The dictation gets the ordinary answer (and possibly an ack first).
	deadline := time.After(5 * time.Second)
	for {
		select {
		case rep := <-r.e.Replies():
			if strings.HasPrefix(rep.Text, "It ships Friday.") {
				goto dictated
			}
		case <-deadline:
			t.Fatal("no answer to the dictation")
		}
	}
dictated:
	r.clk.add(2 * time.Second)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, can you confirm the final details?", Spoken: true})
	rep := r.reply()
	want := "Here's what I heard: Jonas, 9:30, Albany, California, quorum repo. Is that right?"
	if rep.Text != want {
		t.Fatalf("reply %q, want %q", rep.Text, want)
	}
	// The dictation's gap gate runs synchronously before its reply is
	// emitted, so the store is already final here; the confirmation branch
	// starts no gap path at all.
	if got := store.List(); len(got) != 0 {
		t.Fatalf("dictation exchange recorded as gaps: %+v", got)
	}
	if filed, _ := filer.counts(); filed != 0 {
		t.Fatalf("dictation exchange filed %d times", filed)
	}
}
