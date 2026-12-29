package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/claims"
)

// The row's icon and the "Let hive decide" dialog are given the same
// provenance for the same item (hivecommons/hive#27916), whether the dialog
// answers from a live read or from the row's own outcome.
func TestItemProvenanceIsTheDialogs(t *testing.T) {
	const repo, number = "testorg/testrepo", 8
	srv := newDelegatedServer(t, &repoItemDecisionMock{prForeign: true, prLabels: []string{"stage/085-needs-decision", "needs-human"}})
	srv.deps.Config.Governor.Labels.Stage.Adoption.Enabled = boolPtr(true)
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	srv.deps.IssueClaims = ledger
	ledger.RecordTrail(repo, number, claims.TrailEntry{Stage: "claimed", Role: "claim", Actor: "alice", At: time.Now().Add(-time.Hour)})
	opened := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	row := StageTrackerItem{Repo: repo, Number: number, Kind: "pr", Author: "@bob", AuthorKind: authorKindClanker, CreatedAt: &opened, attrAgent: "scanner", attrModel: "model-x"}
	board := func(row StageTrackerItem) {
		srv.stageTrackerCacheMu.Lock()
		defer srv.stageTrackerCacheMu.Unlock()
		srv.stageTrackerCache.items = []StageTrackerItem{row}
	}

	icon := func() itemProvenance {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/repos/testorg/testrepo/items/8/provenance", nil)
		req.SetPathValue("owner", "testorg")
		req.SetPathValue("repo", "testrepo")
		req.SetPathValue("number", "8")
		w := httptest.NewRecorder()
		srv.handleRepoItemProvenance(w, req)
		var got itemProvenance
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
		}
		return got
	}
	dialog := func() delegatedDecisionPlan {
		t.Helper()
		w := postDelegatedPlan(t, srv, number, "writer", `{"type":"pr"}`, map[string]string{"X-Hive-Role": "merger"})
		var plan delegatedDecisionPlan
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &plan) != nil {
			t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
		}
		return plan
	}

	board(row)
	want := &itemOpened{By: "bob", Kind: authorKindClanker, Agent: "scanner", Model: "model-x", At: "2026-12-20T09:00:00Z"}
	got := icon()
	if !reflect.DeepEqual(got.Opened, want) || len(got.Clankers) != 1 || got.Clankers[0].Login != "alice" {
		t.Fatalf("icon = %+v opened %+v", got, got.Opened)
	}
	if plan := dialog(); !reflect.DeepEqual(plan.itemProvenance, got) {
		t.Fatalf("dialog = %+v, icon = %+v", plan.itemProvenance, got)
	}

	// An item nobody is asked about: the dialog's short answer carries it too.
	row.Simple = &StageTrackerSimple{Stage: simpleStagePR, Outcome: &StageTrackerOutcome{State: string(askpolicy.StateMoving), Line: "The hive is re-running CI"}}
	board(row)
	srv.deps.Config.Decisions.OneRule = testConfigForAskPolicy().Decisions.OneRule
	plan := dialog()
	if plan.Would != delegatedWouldNothing {
		t.Fatalf("would = %q, want the row's own answer", plan.Would)
	}
	if !reflect.DeepEqual(plan.itemProvenance, icon()) {
		t.Fatalf("dialog = %+v", plan.itemProvenance)
	}
}

// What the board does not know is left out, never filled in.
func TestItemOpenedLeavesOutWhatIsNotKnown(t *testing.T) {
	if got := itemOpenedFrom(&StageTrackerItem{}); got != nil {
		t.Fatalf("no author and no agent: %+v", got)
	}
	if got := itemOpenedFrom(&StageTrackerItem{Author: "ann", CreatedAt: &time.Time{}}); got == nil || *got != (itemOpened{By: "ann"}) {
		t.Fatalf("author only: %+v", got)
	}
	if got := itemOpenedFrom(&StageTrackerItem{Origin: "scanner"}); got == nil || got.Agent != "scanner" {
		t.Fatalf("origin only: %+v", got)
	}
	if got := newTestServer().itemOpenedOnBoard("acme/api", 1); got != nil {
		t.Fatalf("not on the board: %+v", got)
	}
}
