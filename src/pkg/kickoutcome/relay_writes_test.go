package kickoutcome

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRelayWritesDeriveTheirOwnOutcome(t *testing.T) {
	for _, c := range []struct{ kind, summary string }{
		{KindFiledIssue, "filed issue #7"},
		{KindClosed, "closed #7"},
		{KindClaimed, "claimed #7"},
		{KindRequestedReview, "requested review on #7"},
		{KindEditedPR, "edited PR #7"},
		{KindLabelled, "labelled #7"},
	} {
		s, _ := Open("", nil)
		s.Delivered("a", t0)
		s.Wrote("a", c.kind, "org/repo", 7, t0.Add(time.Minute))
		s.TurnEnded("a", "ended", "", t0, t0.Add(2*time.Minute))
		s.SetClock(func() time.Time { return t0.Add(time.Hour) })
		d := s.Recent("a", 1)[0]
		if d.Kind != c.kind || d.Summary != c.summary || d.Repo != "org/repo" || d.Number != 7 || !d.At.Equal(t0.Add(time.Minute)) {
			t.Errorf("%s: %+v", c.kind, d)
		}
	}
}

func TestRelayWritesRankBetweenPushAndBeads(t *testing.T) {
	at := t0.Add(time.Minute)
	w := &Write{Repo: "org/repo", Number: 1, At: at}
	order := []struct {
		kind string
		set  func(*Record)
	}{
		{KindPushedCommit, func(r *Record) { r.PushAt = &at }},
		{KindFiledIssue, func(r *Record) { r.IssueFiled = w }},
		{KindClosed, func(r *Record) { r.Closed = w }},
		{KindClaimed, func(r *Record) { r.Claimed = w }},
		{KindCommented, func(r *Record) { r.CommentAt = &at }},
		{KindRequestedReview, func(r *Record) { r.ReviewRequested = w }},
		{KindEditedPR, func(r *Record) { r.PREdited = w }},
		{KindLabelled, func(r *Record) { r.Labelled = w }},
		{KindRecordedBeads, func(r *Record) { r.Beads = &BeadActivity{Closed: 1, At: at} }},
	}
	// Each signal outranks every one after it.
	for i := range order {
		ended := t0.Add(2 * time.Minute)
		r := Record{StartedAt: t0, EndedAt: &ended, TurnKind: turnStandDown}
		for _, o := range order[i:] {
			o.set(&r)
		}
		if got := Derive(r, t0.Add(time.Hour), true).Kind; got != order[i].kind {
			t.Errorf("want %s, got %s", order[i].kind, got)
		}
	}
}

func TestWroteKeepsTheFirstWriteAndIgnoresUnknownKinds(t *testing.T) {
	p := filepath.Join(t.TempDir(), "k.json")
	s, _ := Open(p, nil)
	s.Wrote("a", KindLabelled, "org/repo", 1, t0) // no kick yet: not attributed
	s.Delivered("a", t0)
	s.Wrote("a", KindLabelled, "org/repo", 1, t0.Add(time.Minute))
	s.Wrote("a", KindLabelled, "org/repo", 2, t0.Add(2*time.Minute))
	s.Wrote("a", KindCommented, "org/repo", 3, t0.Add(time.Minute))
	s.Wrote("a", "bogus", "org/repo", 4, t0.Add(time.Minute))
	var nilStore *Store
	nilStore.Wrote("a", KindLabelled, "org/repo", 5, t0)

	s2, _ := Open(p, nil)
	r := s2.Records("a", 0)[0]
	if r.Labelled == nil || r.Labelled.Number != 1 || r.CommentAt != nil {
		t.Fatalf("%+v", r)
	}
	if r.IssueFiled != nil || r.Closed != nil || r.Claimed != nil || r.ReviewRequested != nil || r.PREdited != nil {
		t.Fatalf("an unknown kind filled a slot: %+v", r)
	}
}

func TestRelayWriteSummaryWithoutANumber(t *testing.T) {
	r := Record{Claimed: &Write{Repo: "org/repo"}}
	if got := Summary(r, Outcome{Kind: KindClaimed}); got != "claimed an issue" {
		t.Error(got)
	}
	if got := Summary(Record{}, Outcome{Kind: KindFiledIssue}); got != "filed an issue" {
		t.Error(got)
	}
}
