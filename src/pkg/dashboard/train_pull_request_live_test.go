package dashboard

import (
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// The live state beside the Settings toggle (hivecommons/hive#27656) comes
// from what the merge engine reported, so a saved "on" with no engine report
// never reads as on, and an engine that still serves a base after the
// switch went off is named.
func TestTrainPullRequestLiveResponse(t *testing.T) {
	served := github.TrainLive{Repo: "acme/widget", Base: "main", Reported: true, Served: true, BatchSize: 2}
	underTest := github.TrainLive{Repo: "acme/widget", Base: "main", Reported: true, Served: true, Train: 90, Members: []int{7, 8}}
	notListed := github.TrainLive{Repo: "acme/widget", Base: "dev", Reported: true, NotServedWhy: "not in auto_merge.train_pull_request"}
	refused := github.TrainLive{Repo: "acme/widget", Base: "main", Reported: true, NotServedWhy: "the serialized lane merges the repository"}
	tests := []struct {
		name      string
		enabled   bool
		reports   []github.TrainLive
		state, is string
	}{
		{"off, nothing reported", false, nil, trainPullRequestLiveOff, trainPullRequestLiveTextOff},
		{"off, base not listed", false, []github.TrainLive{notListed}, trainPullRequestLiveOff, trainPullRequestLiveTextOff},
		{"on, engine has not passed yet", true, nil, trainPullRequestLivePending, trainPullRequestLiveTextWait},
		{"on, only bases the setting leaves out", true, []github.TrainLive{notListed}, trainPullRequestLivePending, trainPullRequestLiveTextWait},
		{"on and served", true, []github.TrainLive{notListed, served}, trainPullRequestLiveOn, "on, active for acme/widget main"},
		{"on with a batch under test", true, []github.TrainLive{underTest}, trainPullRequestLiveOn, "on, active for acme/widget main (testing #90 now)"},
		{"on and refused", true, []github.TrainLive{refused}, trainPullRequestLiveNotLive, "on, not active for acme/widget main: the serialized lane merges the repository"},
		{"off but the engine still serves", false, []github.TrainLive{served}, trainPullRequestLiveStillOn, "off, the merge engine still serves acme/widget main until its next merge pass"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := trainPullRequestLiveResponse(tc.enabled, tc.reports)
			if got["state"] != tc.state || got["text"] != tc.is {
				t.Fatalf("live = %v, want state %q text %q", got, tc.state, tc.is)
			}
		})
	}
}

// GET /api/config/governor carries the live state beside the saved block,
// without changing the saved block's own keys.
func TestGovernorCarriesTrainPullRequestLive(t *testing.T) {
	s, _ := apiServer(t)
	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("governor GET: %d: %s", rec.Code, rec.Body.String())
	}
	am, _ := decodeJSON(t, rec)["auto_merge"].(map[string]any)
	live, ok := am["train_pull_request_live"].(map[string]any)
	if !ok {
		t.Fatalf("governor GET has no auto_merge.train_pull_request_live: %v", am)
	}
	if live["state"] != trainPullRequestLiveOff || live["text"] != trainPullRequestLiveTextOff {
		t.Fatalf("live with the setting off = %v, want off", live)
	}
	if _, leaked := am["train_pull_request"].(map[string]any)["live"]; leaked {
		t.Fatalf("the saved block carries a live key: %v", am["train_pull_request"])
	}
}
