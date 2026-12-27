package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A draft the hive takes over runs the adoption clock from when it last moved,
// and its author was sent nothing: no reader of the record may report a nudge
// (hivecommons/hive#27329).
func TestStageTrackerDraftTakeoverReportsNoNudge(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	moved := now.Add(-26 * time.Hour)
	s, store, status := adoptionFixture(t, now, config.AdoptionMaintainerPolicyAsk, offlinePresence(moved))
	key := stagelabels.Key("hivecommons/hive", 14524)
	store.Forget(key)
	store.ObserveHead(key, "feed", stagelabels.ReturnedToContributor, stagelabels.LaneReasonDraftIdle)
	store.StartDraftTakeover(key, "feed", false, moved)
	rec, _ := store.Get(key)

	caption, _ := stageTrackerCaption(stagelabels.ReturnedToContributor, rec.Reason, "hanthor", authorKindClanker, false, rec, true, 0, "feed")
	if strings.Contains(caption, "nudge") {
		t.Fatalf("caption = %q, names a nudge nobody was sent", caption)
	}

	store.NoteAdoptionBlocked(key, "feed", stagelabels.AdoptBlockedAuthorMaintainer, now)
	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 14524)
	if it.NudgeCount != 0 || it.LastNudgeAt != nil {
		t.Fatalf("row counts %d nudges, last at %v", it.NudgeCount, it.LastNudgeAt)
	}
	a := it.Adoption
	if a == nil || a.Nudges != 0 || a.Since == nil || !a.Since.Equal(moved) {
		t.Fatalf("adoption = %+v, want the clock from %s and no nudge", a, moved)
	}
	if strings.Contains(a.Text+it.Caption, "nudge") {
		t.Fatalf("text = %q, caption = %q", a.Text, it.Caption)
	}
	for _, online := range []bool{true, false} {
		if gone := decisionAuthorGone(StageTrackerAdoption{AuthorOnline: online}, now); strings.Contains(gone, "nudge") {
			t.Fatalf("online=%v: %q", online, gone)
		}
	}
}
