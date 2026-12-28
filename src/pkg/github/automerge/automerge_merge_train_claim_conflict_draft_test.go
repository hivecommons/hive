package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// planAgainstDraft plans #921, a ready pull request at the merge gate, against
// #914, which the open-PR listing carries as a draft for the same issue #913.
// answer is what the fresh read of #914 says: "draft", "ready" or "unreadable".
func planAgainstDraft(t *testing.T, answer string) (*mergeTrainPlan, []*gh.PullRequest, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/comments"):
			_, _ = w.Write([]byte("[]"))
		case answer == "unreadable":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 914, "state": "open", "draft": answer == "draft"})
		}
	}))
	defer srv.Close()
	c, logs := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	t0 := time.Date(2026, 12, 27, 10, 54, 14, 0, time.UTC)
	draft := claimPR(914, "hive-app[bot]", "Closes #912\nCloses #913", t0)
	draft.Draft = gh.Ptr(true)
	ready := claimPR(921, "hive-app[bot]", "Closes #913\nCloses #916", t0.Add(12*time.Hour))
	c.rememberClaimants("acme/widget", []*gh.PullRequest{draft, ready})
	c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", ready.GetNumber(), ready.GetHead().GetSHA(), "")
	plan := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "acme/widget"}
	kept := c.planDuplicateHolds(context.Background(), plan, stageLaneSelf, "acme", "widget", "acme/widget", []*gh.PullRequest{ready}, func(*gh.PullRequest) string { return "" })
	return plan, kept, logs.String()
}

// hivecommons/hive#27607: Danathar/tududi#921 (2026-12-28) was parked at
// 085 behind #914, an abandoned draft for the same issue. A draft cannot merge
// and the duplicate-fix sweep never settles a pair with one, so nothing ended
// the hold.
func TestPlanClaimConflictsIgnoresADraft(t *testing.T) {
	plan, kept, logs := planAgainstDraft(t, "draft")
	if h, held := plan.claimConflictOf(921); held {
		t.Fatalf("held #921 for issue #%d behind draft #%d, want no hold", h.Issue, h.Other)
	}
	if len(kept) != 1 || kept[0].GetNumber() != 921 {
		t.Fatalf("kept %v, want #921 left on its normal path", kept)
	}
	if !strings.Contains(logs, "same-issue claim conflict skipped; the other PR is a draft") {
		t.Fatalf("log does not say why the pair is not a conflict:\n%s", logs)
	}
}

// The fresh read decides, not the listing: a draft that was marked ready, or
// one that cannot be read, still holds the pair for a person.
func TestPlanClaimConflictsHoldsWhenTheDraftIsReadyOrUnreadable(t *testing.T) {
	for _, answer := range []string{"ready", "unreadable"} {
		plan, kept, _ := planAgainstDraft(t, answer)
		if h, held := plan.claimConflictOf(921); !held || h.Other != 914 || h.Issue != 913 {
			t.Errorf("%s: hold=%+v held=%v, want #921 held behind #914 for #913", answer, h, held)
		}
		if len(kept) != 0 {
			t.Errorf("%s: kept %v, want the held pull request out of the trains", answer, kept)
		}
	}
}
