package github

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestVerifiedClose_EditedEarlierVerdictNeedsUnambiguousSupersession(t *testing.T) {
	for _, tc := range []struct {
		name         string
		partialEdit  string
		completeEdit string
		wantClose    bool
	}{
		{
			name:        "partial edited after complete was posted",
			partialEdit: "2026-11-19T07:00:00Z",
		},
		{
			name:        "partial edited when complete was posted",
			partialEdit: "2026-11-19T06:00:00Z",
		},
		{
			name:         "both notes edited in overlapping chronology",
			partialEdit:  "2026-11-19T07:00:00Z",
			completeEdit: "2026-11-19T08:00:00Z",
		},
		{
			name:        "complete posted strictly after the partial edit",
			partialEdit: "2026-11-19T05:00:00Z",
			wantClose:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			partial := timelineEvent("commented", "hive[bot]", "Bot",
				VerificationMarker(VerificationVerdictPartial, 21), "2026-11-19T04:00:00Z")
			partial["updated_at"] = tc.partialEdit
			complete := timelineEvent("commented", "hive[bot]", "Bot",
				VerificationMarker(VerificationVerdictComplete, 21), "2026-11-19T06:00:00Z")
			if tc.completeEdit != "" {
				complete["updated_at"] = tc.completeEdit
			}
			first, second, _, added, _ := runVerifyCloseSweeps(t, verifyCloseCase{
				labels:       []string{PartiallyAddressedLabel, VerifiedOpenLabel},
				timeline:     []map[string]any{partial, complete},
				pullRequests: map[int]string{21: "2026-11-19T03:00:00Z"},
				closedPRs:    []int{21},
			})
			if first || second != tc.wantClose {
				t.Fatalf("closed after first=%v second=%v, want false/%v", first, second, tc.wantClose)
			}
			if !tc.wantClose && !slices.Contains(added, VerifyCloseLabel) {
				t.Fatalf("ambiguous edited verdict must park: labels=%v", added)
			}
		})
	}
}

func TestVerifiedClose_CommentEditRestartsSettle(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetAppBotLogin("hive[bot]")
	c.SetIssueStageLabels(func() IssueStagePolicy { return IssueStagePolicy{Enabled: true} })
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	now := stageNow()
	created := now.Add(-time.Hour).Format(time.RFC3339)
	note := timelineEvent("commented", "hive[bot]", "Bot",
		"All criteria are satisfied.\n"+VerificationMarker(VerificationVerdictComplete, 21), created)
	note["updated_at"] = created
	fake.mu.Lock()
	fake.timelines = map[int][]map[string]any{7: {note}}
	fake.pullRequests = map[int]string{21: created}
	fake.closed[21] = "completed"
	fake.mu.Unlock()
	sweep := func(at time.Time) bool {
		t.Helper()
		result := &ActionableResult{}
		result.Issues = IssueResultFromItems([]Issue{{
			Repo: "acme/widgets", Number: 7, Title: "Finish remaining criteria",
			Labels: []string{stagelabels.Actionable.Label(), PartiallyAddressedLabel, VerifiedOpenLabel},
		}})
		syncSeeded(t, fake, c, result, store, at)
		fake.mu.Lock()
		defer fake.mu.Unlock()
		_, closed := fake.closed[7]
		return closed
	}
	if sweep(now) {
		t.Fatal("the first read must only record the evidence")
	}
	fake.mu.Lock()
	note["updated_at"] = now.Add(verifyCloseSettleInterval / 2).Format(time.RFC3339)
	note["body"] = "Updated completion evidence.\n" + VerificationMarker(VerificationVerdictComplete, 21)
	fake.mu.Unlock()
	second := now.Add(verifyCloseSettleInterval + time.Minute)
	if sweep(second) {
		t.Fatal("an edited completion note must get a fresh settle interval even with the same marker and PRs")
	}
	if !sweep(second.Add(verifyCloseSettleInterval + time.Minute)) {
		t.Fatal("unchanged edited evidence must close after a fresh settle interval")
	}
}
