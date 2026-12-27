package stagelabels

import (
	"testing"
	"time"
)

func TestDraftTakeoverRecord(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	s := NewStore("", func() time.Time { return now })
	key := Key("acme/widget", 7)
	moved := now.Add(-time.Hour)

	s.StartDraftTakeover(key, "aaa", false, moved)
	if _, ok := s.Get(key); ok {
		t.Fatal("a takeover must not create a record")
	}
	s.ObserveHead(key, "aaa", ReturnedToContributor, LaneReasonDraftIdle)
	s.StartDraftTakeover(key, "aaa", false, moved)
	s.StartDraftTakeover(key, "aaa", true, now)
	rec, _ := s.Get(key)
	if rec.NudgeHead != "aaa" || rec.NudgeCount != 1 || rec.NudgeOnline || !rec.NudgeStart().Equal(moved) {
		t.Fatalf("record = %+v, want the first start kept", rec)
	}

	s.MarkAdopted(key, "aaa", 90, now)
	s.EndDraftTakeover(key)
	if _, ok := s.Get(key); !ok {
		t.Fatal("a record with a copy open was forgotten")
	}
	s.ClearAdoption(key)
	s.EndDraftTakeover(key)
	if _, ok := s.Get(key); ok {
		t.Fatal("the takeover of a draft marked ready was kept")
	}

	s.ObserveHead(key, "aaa", ReturnedToContributor, "check-failing:x")
	s.EndDraftTakeover(key)
	if _, ok := s.Get(key); !ok {
		t.Fatal("a record without a takeover was forgotten")
	}
}
