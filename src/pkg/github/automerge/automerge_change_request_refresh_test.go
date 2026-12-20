package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/reviewgate"
)

// changeRequestRefreshEngine is an engine over the base-preparation fake in
// which PR 1 is behind, green and carries maint's CHANGES_REQUESTED review on
// older1, a commit the author has pushed past (head1). PR 2 is behind and green
// with no review.
func changeRequestRefreshEngine(t *testing.T) (*preparationAPI, *Engine) {
	t.Helper()
	realChangesRequestedGate(t)
	api, base := newPreparationAPI(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widget/pulls/1/reviews":
			_ = json.NewEncoder(w).Encode([]map[string]any{humanReview(42, "maint", "CHANGES_REQUESTED", "older1", "not yet")})
		case "/repos/acme/widget/collaborators/maint/permission":
			_ = json.NewEncoder(w).Encode(map[string]string{"permission": "write"})
		case "/repos/acme/widget/commits/head1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha":     "head1",
				"parents": []map[string]string{{"sha": "older1"}},
				"commit":  map[string]any{"committer": map[string]string{"date": "2026-10-10T00:00:00Z"}},
			})
		default:
			base.Config.Handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return api, preparationEngine(srv.URL, NewBasePreparationStore(""))
}

// TestSelfSweepOpenChangeRequestDoesNotTakeRefreshSlot pins
// hivecommons/hive#25673: a hive PR that cannot merge because of a
// reviewer's open change request is not refreshed and does not own the
// base-preparation slot, so the next ready PR is refreshed instead.
func TestSelfSweepOpenChangeRequestDoesNotTakeRefreshSlot(t *testing.T) {
	api, c := changeRequestRefreshEngine(t)
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if api.updates[1] != 0 {
		t.Fatalf("update-branch calls for PR 1 = %d, want 0: a PR with an open change request took the base-refresh slot", api.updates[1])
	}
	if want := "re-review-requested:maint"; reason != want {
		t.Fatalf("PR 1 reason = %q, want %q", reason, want)
	}
	_, reason, err = c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if api.updates[2] != 1 {
		t.Fatalf("update-branch calls for PR 2 = %d (reason %q), want 1: the slot must be free", api.updates[2], reason)
	}
}

// TestSelfSweepOverriddenChangeRequestStillRefreshes: an operator's recorded
// override of that change request keeps the refresh, as it keeps the merge.
func TestSelfSweepOverriddenChangeRequestStillRefreshes(t *testing.T) {
	api, c := changeRequestRefreshEngine(t)
	t.Cleanup(func() { reviewgate.ClearOverride("acme/widget", 1) })
	if _, err := reviewgate.RecordOverride("acme/widget", 1, "owner", "verified out of band", []reviewgate.Block{{Reviewer: "maint", ReviewID: 42}}); err != nil {
		t.Fatal(err)
	}
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if api.updates[1] != 1 {
		t.Fatalf("update-branch calls for PR 1 = %d (reason %q), want 1: the override must keep the refresh", api.updates[1], reason)
	}
}
