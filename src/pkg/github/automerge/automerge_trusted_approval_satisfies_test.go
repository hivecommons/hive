package automerge

import (
	"context"
	"strings"
	"testing"
	"time"
)

// review.trusted_approval_satisfies (hivecommons/hive#24888): with the
// setting on, a trusted merger's APPROVED review on the current head stands
// in for a reviewer verdict the swarm has not written (none yet, or an
// incomplete aggregate). The author's own approval never counts, a swarm
// changes_requested on the head still wins, and with the setting off the
// lane behaves exactly as before.
func TestContributorLaneTrustedApprovalSatisfiesMissingVerdict(t *testing.T) {
	approval := func(login, commit string) []map[string]any {
		return []map[string]any{{
			"id": 1, "state": "APPROVED", "commit_id": commit, "submitted_at": "2026-10-15T12:00:00Z",
			"user": map[string]string{"login": login},
		}}
	}
	noVerdict := ContributorLaneVerdict{Configured: true}
	for _, tt := range []struct {
		name       string
		satisfies  bool
		verdict    ContributorLaneVerdict
		reviews    []map[string]any
		trusted    []string
		wantReason string
		wantMerges int
	}{
		{
			name:       "setting off keeps waiting for the swarm",
			verdict:    noVerdict,
			reviews:    approval("clubanderson", "sha7"),
			trusted:    []string{"clubanderson"},
			wantReason: contributorLaneReasonNoVerdict,
		},
		{
			name:       "setting on, no verdict yet, trusted approval on head",
			satisfies:  true,
			verdict:    noVerdict,
			reviews:    approval("clubanderson", "sha7"),
			trusted:    []string{"clubanderson"},
			wantMerges: 1,
		},
		{
			name:       "setting on, incomplete aggregate, trusted approval on head",
			satisfies:  true,
			verdict:    ContributorLaneVerdict{Configured: true, Verdict: "incomplete"},
			reviews:    approval("clubanderson", "sha7"),
			trusted:    []string{"clubanderson"},
			wantMerges: 1,
		},
		{
			name:       "setting on, approval from someone who is not a trusted merger",
			satisfies:  true,
			verdict:    noVerdict,
			reviews:    approval("passerby", "sha7"),
			trusted:    []string{"clubanderson"},
			wantReason: contributorLaneReasonNoVerdict,
		},
		{
			name:       "setting on, the author's own approval never counts",
			satisfies:  true,
			verdict:    noVerdict,
			reviews:    approval(contributorLaneTestAuthor, "sha7"),
			trusted:    []string{"clubanderson", contributorLaneTestAuthor},
			wantReason: contributorLaneReasonNoVerdict,
		},
		{
			name:       "setting on, swarm changes_requested on the head still blocks",
			satisfies:  true,
			verdict:    ContributorLaneVerdict{Configured: true, Verdict: "changes_requested"},
			reviews:    approval("clubanderson", "sha7"),
			trusted:    []string{"clubanderson"},
			wantReason: contributorLaneReasonChangesRequested,
		},
		{
			name:       "setting on, swarm reject on the head still blocks",
			satisfies:  true,
			verdict:    ContributorLaneVerdict{Configured: true, Verdict: "reject"},
			reviews:    approval("clubanderson", "sha7"),
			trusted:    []string{"clubanderson"},
			wantReason: contributorLaneReasonChangesRequested,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.reviews = tt.reviews
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			policy := defaultContributorLanePolicy()
			policy.TrustedApprovalSatisfies = tt.satisfies
			clock := &contributorLaneClock{at: time.Date(2026, 10, 15, 13, 0, 0, 0, time.UTC)}
			engine := newContributorLaneEngine(api.URL, policy, clock, Options{
				ContributorLaneVerdict: func(string, int, string) ContributorLaneVerdict { return tt.verdict },
				ContributorSoak:        soakedTracker(clock),
			})
			engine.SetMergerAuthorizer(func(login string) bool {
				for _, l := range tt.trusted {
					if strings.EqualFold(login, l) {
						return true
					}
				}
				return false
			})
			_, reason, err := engine.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
			if err != nil {
				t.Fatal(err)
			}
			if reason != tt.wantReason || fx.merges != tt.wantMerges {
				t.Fatalf("reason=%q merges=%d, want %q/%d", reason, fx.merges, tt.wantReason, tt.wantMerges)
			}
		})
	}
}
