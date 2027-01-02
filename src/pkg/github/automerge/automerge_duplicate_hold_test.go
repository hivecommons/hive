package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#29023: the hold outlives the head the lane recorded it
// on, and ends only with the winner.
func TestTrackDuplicateHoldOutlivesTheHead(t *testing.T) {
	cases := []struct {
		name          string
		winnerState   string
		winnerMerged  bool
		issueState    string
		wantAfterPush int
	}{
		{"winner open", "open", false, "open", 28979},
		{"winner closed unmerged", "closed", false, "open", 0},
		{"winner merged and closed the issue", "closed", true, "closed", 28979},
		{"winner merged and left the issue open", "closed", true, "open", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, merged := "open", false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				switch r.URL.Path {
				case "/repos/acme/widget/pulls/28979":
					body = map[string]any{"number": 28979, "state": state, "merged": merged}
				case "/repos/acme/widget/pulls/28983":
					body = map[string]any{"number": 28983, "state": "open", "body": "Fixes #28931"}
				case "/repos/acme/widget/issues/28931":
					body = map[string]any{"number": 28931, "state": tc.issueState}
				default:
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(body)
			}))
			defer srv.Close()
			c, _ := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
			store := stagelabels.NewStore("", func() time.Time { return time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC) })
			key := stagelabels.Key("acme/widget", 28983)
			store.Observe(key, stagelabels.ReturnedToContributor, "")
			obs := prstage.Observation{Owner: "acme", Repo: "widget", Display: "acme/widget", Number: 28983, HeadSHA: "aaa",
				Reason: prstage.MergeTrain{State: prstage.MergeTrainStateDuplicateOf, Front: 28979, Position: 28931}.Reason()}
			if got := c.trackDuplicateHold(context.Background(), store, key, obs, stagelabels.ReturnedToContributor); got != 28979 {
				t.Fatalf("hold = #%d, want #28979", got)
			}
			state, merged = tc.winnerState, tc.winnerMerged
			obs.HeadSHA, obs.Reason = "bbb", "check-failing:unit"
			if got := c.trackDuplicateHold(context.Background(), store, key, obs, stagelabels.ReviewPending); got != tc.wantAfterPush {
				t.Fatalf("after a push = #%d, want #%d", got, tc.wantAfterPush)
			}
			if got := store.DuplicateHeldBy("acme/widget", 28983); got != tc.wantAfterPush {
				t.Fatalf("recorded = #%d, want #%d", got, tc.wantAfterPush)
			}
		})
	}
}

// A hold the duplicate-fix sweep's notice sourced carries no issue, so a
// merged winner must keep it standing: the supersession sweep's relay close
// reads the hold to settle the PR (the #29035 review found the lift made
// that settlement missable).
func TestTrackDuplicateHoldNoticeSourcedStandsPastMerge(t *testing.T) {
	state, merged := "open", false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		switch r.URL.Path {
		case "/repos/acme/widget/pulls/28979":
			body = map[string]any{"number": 28979, "state": state, "merged": merged}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	c, _ := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	store := stagelabels.NewStore("", func() time.Time { return time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC) })
	key := stagelabels.Key("acme/widget", 28983)
	store.Observe(key, stagelabels.ReturnedToContributor, "")
	// The lane reason names the winner and no issue, as the notice-sourced
	// path does (duplicateFixSupersededOnHead returns the winner alone).
	obs := prstage.Observation{Owner: "acme", Repo: "widget", Display: "acme/widget", Number: 28983, HeadSHA: "aaa",
		Reason: prstage.MergeTrain{State: prstage.MergeTrainStateDuplicateOf, Front: 28979}.Reason()}
	if got := c.trackDuplicateHold(context.Background(), store, key, obs, stagelabels.ReturnedToContributor); got != 28979 {
		t.Fatalf("hold = #%d, want #28979", got)
	}
	state, merged = "closed", true
	obs.HeadSHA, obs.Reason = "bbb", "check-failing:unit"
	if got := c.trackDuplicateHold(context.Background(), store, key, obs, stagelabels.ReviewPending); got != 28979 {
		t.Fatalf("after the winner merged = #%d, want #28979", got)
	}
	if got := store.DuplicateHeldBy("acme/widget", 28983); got != 28979 {
		t.Fatalf("recorded = #%d, want #28979", got)
	}
	// A winner closed unmerged still lifts even a notice-sourced hold.
	state, merged = "closed", false
	if got := c.trackDuplicateHold(context.Background(), store, key, obs, stagelabels.ReviewPending); got != 0 {
		t.Fatalf("after the winner closed unmerged = #%d, want 0", got)
	}
	if got := store.DuplicateHeldBy("acme/widget", 28983); got != 0 {
		t.Fatalf("recorded = #%d, want 0", got)
	}
}

// A hold already on the record ends when the held PR is reopened after the
// sweep's notice, and the settlement remembered for its unchanged head does
// not bring it back. While the lane itself names the PR a duplicate the hold
// stands.
func TestTrackDuplicateHoldEndsWhenTheHeldPRIsReopened(t *testing.T) {
	noticeAt := time.Date(2027, 1, 1, 23, 46, 0, 0, time.UTC)
	notice := dupFixNotice(29476, 28821)
	notice["created_at"] = noticeAt.Format(time.RFC3339)
	api := &mergeTrainAPI{issueComments: map[int][]map[string]any{29460: {notice}}, reopened: map[int]time.Time{}}
	srv := newMergeTrainServer(t, api)
	defer srv.Close()
	c, _ := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	store := stagelabels.NewStore("", func() time.Time { return noticeAt })
	key := stagelabels.Key("acme/widget", 29460)
	store.Observe(key, stagelabels.ReturnedToContributor, "")
	obs := prstage.Observation{Owner: "acme", Repo: "widget", Display: "acme/widget", Number: 29460, HeadSHA: "aaa", Reason: "check-failing:unit"}
	track := func(stage stagelabels.Stage, want int, when string) {
		t.Helper()
		if got := c.trackDuplicateHold(context.Background(), store, key, obs, stage); got != want || store.DuplicateHeldBy("acme/widget", 29460) != want {
			t.Fatalf("%s: hold = #%d, recorded = #%d, want #%d", when, got, store.DuplicateHeldBy("acme/widget", 29460), want)
		}
	}
	track(stagelabels.ReturnedToContributor, 29476, "settled by the notice")
	track(stagelabels.Fixing, 29476, "not reopened")
	api.mu.Lock()
	api.reopened[29460] = noticeAt.Add(12 * time.Minute)
	api.mu.Unlock()
	obs.Reason = prstage.MergeTrain{State: prstage.MergeTrainStateDuplicateOf, Front: 29476, Position: 28821}.Reason()
	track(stagelabels.ReturnedToContributor, 29476, "reopened, but the lane names it a duplicate")
	obs.Reason = "check-failing:unit"
	track(stagelabels.Fixing, 0, "reopened")
	track(stagelabels.ReturnedToContributor, 0, "same head, next pass")
}
