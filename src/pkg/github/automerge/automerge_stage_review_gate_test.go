package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestHumanRouteRequiresStandingReviewsToClear(t *testing.T) {
	review := func(login, state, head string) map[string]any {
		return map[string]any{"id": 1, "state": state, "commit_id": head, "user": map[string]any{"login": login}}
	}
	cases := []struct {
		name          string
		first, second []map[string]any
		failSecond    bool
		want          stagelabels.Stage
		labels        []string
	}{
		{"prior head still requested", []map[string]any{review("alice", "CHANGES_REQUESTED", "old")}, nil, false, stagelabels.NeedsDecision, nil},
		{"approved on later page", []map[string]any{review("alice", "CHANGES_REQUESTED", "old")}, []map[string]any{review("alice", "APPROVED", "sha")}, false, stagelabels.ReadyForHumanMerge, nil},
		{"dismissed on later page", []map[string]any{review("alice", "CHANGES_REQUESTED", "old")}, []map[string]any{review("alice", "DISMISSED", "old")}, false, stagelabels.ReadyForHumanMerge, nil},
		{"later page unreadable", []map[string]any{review("alice", "CHANGES_REQUESTED", "old")}, nil, true, stagelabels.NeedsDecision, nil},
		{"untrusted current head still requested", []map[string]any{review("alice", "CHANGES_REQUESTED", "sha")}, nil, false, stagelabels.NeedsDecision, nil},
		{"trusted current head still requested", []map[string]any{review("maintainer", "CHANGES_REQUESTED", "sha")}, nil, false, stagelabels.NeedsAuthor, nil},
		{"bot request ignored", []map[string]any{review("robot[bot]", "CHANGES_REQUESTED", "old")}, nil, false, stagelabels.ReadyForHumanMerge, nil},
		{"hold and human request", []map[string]any{review("alice", "CHANGES_REQUESTED", "old")}, nil, false, stagelabels.NeedsDecision, []string{"hold"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, closeAPI := seededStageAPI(t)
			defer closeAPI()
			api.extra = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widget/pulls/9/reviews" {
					return false
				}
				if r.URL.Query().Get("page") == "2" {
					if tc.failSecond {
						http.Error(w, "unavailable", http.StatusInternalServerError)
					} else {
						_ = json.NewEncoder(w).Encode(tc.second)
					}
					return true
				}
				if tc.second != nil || tc.failSecond {
					w.Header().Set("Link", "<"+api.url+"/repos/acme/widget/pulls/9/reviews?page=2>; rel=\"next\"")
				}
				_ = json.NewEncoder(w).Encode(tc.first)
				return true
			}
			clock := &contributorLaneClock{at: time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)}
			e, tracker, _ := gatedConflictEngine(t, api.url, clock, nil, nil)
			e.SetMergerAuthorizer(func(login string) bool { return strings.EqualFold(login, "maintainer") })
			obs := stageObservation{Lane: stageLaneContributor, Display: "acme/widget", Owner: "acme", Repo: "widget", Number: 9, HeadSHA: "sha", Labels: tc.labels, Reason: contributorLaneReasonClaimTier}
			route, ev := e.routeHuman(context.Background(), tracker, stageKey("acme", "widget", 9), obs, stagelabels.ReadyForHumanMerge, clock.now())
			if route.Stage != tc.want {
				t.Fatalf("stage = %v, want %v (route %+v, evidence %+v)", route.Stage, tc.want, route, ev)
			}
			if tc.name == "prior head still requested" && !strings.Contains(ev.CauseReason, "@alice") {
				t.Fatalf("cause %q does not name reviewer", ev.CauseReason)
			}
		})
	}
}
