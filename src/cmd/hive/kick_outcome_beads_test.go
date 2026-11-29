package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/kickoutcome"
)

// beadAt creates a bead and moves its timestamps to created (and closed, when
// set), so kick windows can be laid out without waiting on the clock.
func beadAt(t *testing.T, s *beads.Store, title, actor, ref string, created time.Time, closed *time.Time) *beads.Bead {
	t.Helper()
	b, err := s.Create(title, beads.TypeTask, beads.PriorityMedium, actor, ref)
	if err != nil {
		t.Fatal(err)
	}
	if closed != nil {
		if err := s.Close(b.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Update(b.ID, func(b *beads.Bead) {
		b.CreatedAt.Time = created
		if closed != nil {
			b.ClosedAt.Time = *closed
		}
	}); err != nil {
		t.Fatal(err)
	}
	return b
}

func newBeadStore(t *testing.T) *beads.Store {
	t.Helper()
	s, err := beads.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestKickOutcomeBeadsCountsCreatesAndClosesInEachWindow(t *testing.T) {
	base := time.Now().UTC().Add(-10 * time.Hour)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	tp := func(m int) *time.Time { v := at(m); return &v }
	store := newBeadStore(t)

	// Kick 2 (older): minutes 0 to 60, ended.
	beadAt(t, store, "stale defect", "sup", "", at(-100), tp(10))
	beadAt(t, store, "duplicate", "sup", "", at(-100), tp(20))
	beadAt(t, store, "new finding", "sup", "", at(30), nil)
	beadAt(t, store, "before any kick", "sup", "", at(-50), tp(-40))
	beadAt(t, store, "after its end", "sup", "", at(70), nil)
	beadAt(t, store, "another agent", "other", "", at(15), tp(16))
	// Hive writes under the agent's actor.
	beadAt(t, store, "topic claim", "sup", beads.TopicRefPrefix+"o/r#1", at(5), tp(6))
	beadAt(t, store, canaryLeakBeadTitlePrefix+"comment", "sup", "", at(7), nil)
	leak := beadAt(t, store, "leak filed under another title", "sup", "", at(8), nil)
	if err := store.SetMetadata(leak.ID, "rule", ioscan.CanaryLeakRule); err != nil {
		t.Fatal(err)
	}
	for i, key := range []string{ioscanClassifierBeadKey, sandboxBrokerRejectionBeadKey, priorArtRefusalBeadKey} {
		hb := beadAt(t, store, "hive advisory "+key, "sup", "", at(40+i), nil)
		if err := store.SetMetadata(hb.ID, key, "detail"); err != nil {
			t.Fatal(err)
		}
	}
	// Kick 1 (newest): starts ten minutes ago and is still running.
	beadAt(t, store, "running create", "sup", "", at(595), nil)
	// A plain update lands inside kick 1's window and never counts.
	upd := beadAt(t, store, "updated only", "sup", "", at(-200), nil)
	if err := store.SetMetadata(upd.ID, "note", "x"); err != nil {
		t.Fatal(err)
	}

	end := at(60)
	rs := []kickoutcome.Record{{StartedAt: at(590)}, {StartedAt: at(0), EndedAt: &end}}
	now := time.Now().UTC()
	kickOutcomeBeads(rs, store, "sup", now)

	if b := rs[1].Beads; b == nil || b.Closed != 2 || b.Created != 1 || !b.At.Equal(at(30)) {
		t.Fatalf("ended kick: %+v", b)
	}
	if b := rs[0].Beads; b == nil || b.Closed != 0 || b.Created != 1 || !b.At.Equal(at(595)) {
		t.Fatalf("running kick: %+v", b)
	}
	if got := kickoutcome.Summary(rs[1], kickoutcome.Derive(rs[1], now, false)); got != "recorded beads: closed 2, created 1" {
		t.Fatalf("summary: %q", got)
	}
}

func TestKickOutcomeBeadsWindowEndsAtTheNextKickTheCeilingAndNow(t *testing.T) {
	now := time.Now().UTC()
	base := now.Add(-30 * time.Minute)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }
	store := newBeadStore(t)
	beadAt(t, store, "older kick", "sup", "", at(5), nil)
	beadAt(t, store, "newer kick", "sup", "", at(10), nil)
	beadAt(t, store, "in the future", "sup", "", now.Add(time.Minute), nil)

	// Neither kick ended; the older one stops where the newer one starts,
	// the newer one at now.
	rs := []kickoutcome.Record{{StartedAt: at(10)}, {StartedAt: at(0)}}
	kickOutcomeBeads(rs, store, "sup", now)
	if b := rs[1].Beads; b == nil || b.Created != 1 || !b.At.Equal(at(5)) {
		t.Fatalf("older kick: %+v", b)
	}
	if b := rs[0].Beads; b == nil || b.Created != 1 || !b.At.Equal(at(10)) {
		t.Fatalf("newer kick: %+v", b)
	}

	// A kick that never ended counts only up to RunningCeiling after start.
	old := newBeadStore(t)
	start := now.Add(-5 * time.Hour)
	beadAt(t, old, "inside the ceiling", "sup", "", start.Add(time.Hour), nil)
	beadAt(t, old, "past the ceiling", "sup", "", start.Add(kickoutcome.RunningCeiling+time.Minute), nil)
	unended := []kickoutcome.Record{{StartedAt: start}}
	kickOutcomeBeads(unended, old, "sup", now)
	if b := unended[0].Beads; b == nil || b.Created != 1 {
		t.Fatalf("unended kick: %+v", b)
	}

	kickOutcomeBeads(rs[:0], store, "sup", now)
	bare := []kickoutcome.Record{{StartedAt: at(0)}}
	kickOutcomeBeads(bare, nil, "sup", now)
	if bare[0].Beads != nil {
		t.Fatal("a missing bead store produced activity")
	}
}

func TestKickOutcomeBeadsSkipsHealAutoCloseButCountsTheCreate(t *testing.T) {
	store := newBeadStore(t)
	b, err := store.Create("Workflow permissions overly broad in ci.yml", beads.TypeAdvisory, beads.PriorityMedium, "sup", "")
	if err != nil {
		t.Fatal(err)
	}
	if closed := advisory.ClosePRLinkedAdvisoryBeadsAt(map[string]*beads.Store{"sup": store}, b.Title, time.Time{}); len(closed) != 1 {
		t.Fatalf("heal did not close the bead: %v", closed)
	}
	got, err := store.Get(b.ID)
	if err != nil || got.ClosedAt == nil {
		t.Fatalf("bead: %+v %v", got, err)
	}
	start := got.CreatedAt.Time.Add(-time.Minute)
	rs := []kickoutcome.Record{{StartedAt: start}}
	kickOutcomeBeads(rs, store, "sup", got.ClosedAt.Time.Add(time.Minute))
	if a := rs[0].Beads; a == nil || a.Created != 1 || a.Closed != 0 {
		t.Fatalf("heal close counted as the agent's, or create dropped: %+v", a)
	}
}

func TestKickOutcomeSourceReportsBeadActivity(t *testing.T) {
	store := newBeadStore(t)
	b, err := store.Create("finding", beads.TypeAdvisory, beads.PriorityMedium, "sup", "")
	if err != nil {
		t.Fatal(err)
	}
	ko, _ := kickoutcome.Open("", nil)
	start := b.CreatedAt.Time.Add(-time.Minute)
	ko.Delivered("sup", start)
	ko.TurnEnded("sup", "ended", "", start, b.CreatedAt.Time.Add(time.Minute))
	src := kickOutcomeSource{s: ko, beadStores: func() map[string]*beads.Store { return map[string]*beads.Store{"sup": store} }}

	latest, ok := src.Latest().(map[string]kickoutcome.View)
	if !ok || latest["sup"].Kind != kickoutcome.KindRecordedBeads || latest["sup"].Summary != "recorded beads: closed 0, created 1" {
		t.Fatalf("latest: %+v", src.Latest())
	}
	view, kicks := src.Recent("sup", 10)
	ds, _ := kicks.([]kickoutcome.Detail)
	if v, _ := view.(kickoutcome.View); v.Kind != kickoutcome.KindRecordedBeads || len(ds) != 1 || ds[0].Beads == nil || ds[0].Beads.Created != 1 {
		t.Fatalf("recent: %+v %+v", view, kicks)
	}
	if v, _ := (kickOutcomeSource{s: ko}).Recent("sup", 10); v.(kickoutcome.View).Kind != kickoutcome.KindEndedNoVisibleAction {
		t.Fatalf("without bead stores: %+v", v)
	}
	if v, k := src.Recent("nobody", 10); v != nil || len(k.([]kickoutcome.Detail)) != 0 {
		t.Fatalf("unknown agent: %+v %+v", v, k)
	}
}

func TestKickOutcomeSourceUsesTheStoreClock(t *testing.T) {
	ko, _ := kickoutcome.Open("", nil)
	start := time.Now().UTC().Add(-48 * time.Hour)
	ko.Delivered("sup", start)
	// The fake clock sits a minute after the kick, so it is still running;
	// by the wall clock it would be long past RunningCeiling.
	ko.SetClock(func() time.Time { return start.Add(time.Minute) })
	src := kickOutcomeSource{s: ko}
	want := ko.Latest()["sup"].Kind
	if got := src.Latest().(map[string]kickoutcome.View)["sup"].Kind; got != want {
		t.Fatalf("latest kind %q, store says %q", got, want)
	}
	if v, _ := src.Recent("sup", 1); v.(kickoutcome.View).Kind != want {
		t.Fatalf("recent kind %q, store says %q", v.(kickoutcome.View).Kind, want)
	}
}
