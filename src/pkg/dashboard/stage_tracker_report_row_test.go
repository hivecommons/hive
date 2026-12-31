package dashboard

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// TestStageTrackerItemsCarryRepoPrivacy: every row in the payload says
// whether its repository is private (hivecommons/hive#28749), from the same
// public set the hub activity digest trusts, so the dashboard's "Report this
// row" form can leave a private repository's title and text out of the
// feedback report it prefills.
func TestStageTrackerItemsCarryRepoPrivacy(t *testing.T) {
	t.Setenv("HIVE_PUBLIC_REPOS", "acme/public")
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s, _ := stageTrackerFixture(t, now)
	s.deps = testDeps(t)
	s.stageTrackerBuildFn = func(_ *StatusPayload, _ *stagelabels.Store, at time.Time) StageTrackerResponse {
		return StageTrackerResponse{GeneratedAt: at, Items: []StageTrackerItem{
			{Repo: "acme/public", Number: 1, Kind: "issue", Title: "Public row"},
			{Repo: "acme/private", Number: 2, Kind: "pr", Title: "Private row"},
		}}
	}
	c, ok := s.encodeStageTracker(nil, now, time.Minute)
	if !ok {
		t.Fatal("the tracker was not encoded")
	}
	var resp StageTrackerResponse
	if err := json.Unmarshal(c.body, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(resp.Items))
	}
	private := map[int]bool{}
	for _, it := range resp.Items {
		private[it.Number] = it.Private
	}
	if private[1] {
		t.Error("a row of a repository in HIVE_PUBLIC_REPOS must not read private")
	}
	if !private[2] {
		t.Error("a row of a repository outside the public set must read private")
	}
}

// TestStageTrackerLinkedRowsCarryRepoPrivacy: the nested entries a row menu
// acts on — an issue's covering PR sub-rows and a PR's linked-issue badges —
// carry the same privacy flag as their parent row (hivecommons/hive#28749),
// because the client rebuilds those rows from the linked entries: without
// the flag, "Report this row" on a private repository's sub-row would
// prefill that repository's title and sentence into a report filed in the
// public hive repository.
func TestStageTrackerLinkedRowsCarryRepoPrivacy(t *testing.T) {
	t.Setenv("HIVE_PUBLIC_REPOS", "acme/public")
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s, _ := stageTrackerFixture(t, now)
	s.deps = testDeps(t)
	s.stageTrackerBuildFn = func(_ *StatusPayload, _ *stagelabels.Store, at time.Time) StageTrackerResponse {
		return StageTrackerResponse{GeneratedAt: at, Items: []StageTrackerItem{
			{Repo: "acme/public", Number: 1, Kind: "issue", Title: "Public row",
				LinkedPRs: []StageTrackerLinkedPR{{Number: 3, Title: "Public covering PR"}}},
			{Repo: "acme/private", Number: 2, Kind: "pr", Title: "Private row",
				LinkedIssues: []StageTrackerLinkedIssue{{Number: 4, Title: "Private linked issue", State: "open"}}},
		}}
	}
	c, ok := s.encodeStageTracker(nil, now, time.Minute)
	if !ok {
		t.Fatal("the tracker was not encoded")
	}
	var resp StageTrackerResponse
	if err := json.Unmarshal(c.body, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(resp.Items))
	}
	for _, it := range resp.Items {
		want := it.Private
		for _, lp := range it.LinkedPRs {
			if lp.Private != want {
				t.Errorf("%s#%d: covering PR sub-row #%d private=%v, want %v", it.Repo, it.Number, lp.Number, lp.Private, want)
			}
		}
		for _, li := range it.LinkedIssues {
			if li.Private != want {
				t.Errorf("%s#%d: linked issue #%d private=%v, want %v", it.Repo, it.Number, li.Number, li.Private, want)
			}
		}
	}
	if resp.Items[1].LinkedIssues[0].Private != true {
		t.Error("a private repository's linked issue must read private")
	}
}
