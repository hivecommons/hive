package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The Activity Monitor row for a child issue names its root RFC and the
// consolidating PR, read from the claim ledger's actor trail.
func TestStageTrackerChildRowNamesRootAndConsolidatingPR(t *testing.T) {
	const repo = "o/r"
	ledger, err := claims.New("", claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	ledger.RecordTrail(repo, 101, claims.TrailEntry{Stage: claims.TrailStageFiled, Role: claims.TrailRoleDecomposer, Actor: "scanner", RootRepo: repo, Root: 100})
	ledger.RecordTrail(repo, 101, claims.TrailEntry{Stage: claims.TrailStageConsolidated, Role: claims.TrailRoleConsolidator, Actor: "bundle", PRRepo: repo, PR: 201, Children: []int{101, 102}})

	now := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore("", func() time.Time { return now })
	store.Observe(stagelabels.Key(repo, 101), stagelabels.Actionable, "triaged and eligible")
	s := newTestServer()
	s.deps = &Dependencies{Config: scannerOnlyHiveConfig(""), IssueClaims: ledger}
	s.stageStore = store
	status := &StatusPayload{Repos: []FrontendRepo{{
		Name: "r", Full: repo,
		ActionableIssues: []any{github.Issue{Repo: repo, Number: 101, Title: "Child", Labels: []string{"stage/010-actionable"}}},
	}}}
	resp := s.buildStageTracker(status, store, now)
	var row *StageTrackerItem
	for i := range resp.Items {
		if resp.Items[i].Kind == "issue" && resp.Items[i].Number == 101 {
			row = &resp.Items[i]
		}
	}
	if row == nil || row.Pipeline == nil {
		t.Fatalf("child row has no pipeline: %+v", row)
	}
	if want := "from RFC o/r#100; consolidated into PR o/r#201"; row.Pipeline.Note != want {
		t.Fatalf("pipeline note = %q, want %q", row.Pipeline.Note, want)
	}
	raw, _ := json.Marshal(row)
	if !strings.Contains(string(raw), `"pipeline":{"root":"o/r#100"`) {
		t.Fatalf("row payload lacks the pipeline trail: %s", raw)
	}
}

// The Activity Monitor row for a consolidated PR names the stages it
// assembled: the child count and the decomposer.
func TestStageTrackerConsolidatedPRRowNamesStages(t *testing.T) {
	const repo = "Danathar/sensi"
	credits := []string{"spektacular", "decomposer:scanner", "consolidator:bundle"}
	status := &StatusPayload{Repos: []FrontendRepo{{
		Name: "sensi", Full: repo,
		OpenPrs: []any{FrontendPR{PullRequest: github.PullRequest{
			Repo: repo, Number: 201, Title: "Bundle", Author: "hive-app[bot]", Credits: credits,
			LinkedIssues: []github.PRLinkedIssue{{Repo: repo, Number: 101}, {Repo: repo, Number: 102}},
		}}},
	}}}
	now := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore("", func() time.Time { return now })
	s := newTestServer()
	s.deps = &Dependencies{Config: scannerOnlyHiveConfig("")}
	s.stageStore = store
	resp := s.buildStageTracker(status, store, now)
	var row *StageTrackerItem
	for i := range resp.Items {
		if resp.Items[i].Kind == "pr" && resp.Items[i].Number == 201 {
			row = &resp.Items[i]
		}
	}
	if row == nil || row.Pipeline == nil {
		t.Fatalf("consolidated PR row has no pipeline: %+v", row)
	}
	if want := "consolidated 2 child issues filed by decomposer scanner"; row.Pipeline.Note != want {
		t.Fatalf("pipeline note = %q, want %q", row.Pipeline.Note, want)
	}
}

// An ordinary PR renders exactly as today: no pipeline object, no note.
func TestStageTrackerOrdinaryPRHasNoPipeline(t *testing.T) {
	const repo = "Danathar/sensi"
	status := &StatusPayload{Repos: []FrontendRepo{{
		Name: "sensi", Full: repo,
		OpenPrs: []any{FrontendPR{PullRequest: github.PullRequest{
			Repo: repo, Number: 9, Title: "Plain", Author: "someone",
			LinkedIssues: []github.PRLinkedIssue{{Repo: repo, Number: 8}},
		}}},
	}}}
	now := time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore("", func() time.Time { return now })
	s := newTestServer()
	s.deps = &Dependencies{Config: scannerOnlyHiveConfig("")}
	s.stageStore = store
	resp := s.buildStageTracker(status, store, now)
	var row *StageTrackerItem
	for i := range resp.Items {
		if resp.Items[i].Kind == "pr" && resp.Items[i].Number == 9 {
			row = &resp.Items[i]
		}
	}
	if row == nil {
		t.Fatal("ordinary PR row missing")
	}
	if row.Pipeline != nil {
		t.Fatalf("ordinary PR carries pipeline %+v", row.Pipeline)
	}
	raw, _ := json.Marshal(row)
	if strings.Contains(string(raw), `"pipeline"`) {
		t.Fatalf("ordinary PR payload carries a pipeline key: %s", raw)
	}
}
