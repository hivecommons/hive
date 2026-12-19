package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25445: an author-is-person adoption block must carry the
// author's live presence, the same as the nudge path, so the decision
// question does not say "offline" about a relay that is online.
func TestStageTrackerAdoptionAuthorPersonCarriesPresence(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	seen := now.Add(-3 * time.Minute)
	rec := stagelabels.Record{NudgeCount: 2, AdoptBlockedHead: "head1", AdoptBlockedBy: stagelabels.AdoptBlockedAuthorPerson, AdoptBlockedAt: now.Add(-6 * time.Hour)}
	it := StageTrackerItem{Kind: "pr", Author: "someone", Head: "head1"}
	lookup := func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: true, LastSeen: seen}, true
	}
	a := stageTrackerAdoption(it, rec, true, lookup, "adopt", stageTrackerAdoptionClock{}, now)
	if a == nil || a.BlockedBy != stagelabels.AdoptBlockedAuthorPerson {
		t.Fatalf("adoption = %+v", a)
	}
	if !a.AuthorOnline || !a.AuthorRegistered {
		t.Fatalf("author-is-person adoption reads offline while the relay is online: online=%v registered=%v", a.AuthorOnline, a.AuthorRegistered)
	}
	if a.AuthorLastSeen == nil || !a.AuthorLastSeen.Equal(seen) {
		t.Fatalf("author_last_seen = %v, want %v", a.AuthorLastSeen, seen)
	}
	if a.Nudges != 2 {
		t.Fatalf("nudges = %d, want 2", a.Nudges)
	}
}
