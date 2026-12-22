package automerge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// newQueueGatedSweepClient is newAutoMergeSweepClient with the client's
// queue-gate probe answering gated (or not) in the given
// auto_merge.queue_aware_base_sync mode.
func newQueueGatedSweepClient(apiURL string, mode string, gated bool) (*Engine, func()) {
	hgithub.ResetREST404NegativeCacheForTest()
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, apiURL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	restore := client.InstallQueueGateForTest(mode, gated)
	return New(client, Options{BasePreparation: NewBasePreparationStore(""), HeadFirstSeen: NewHeadFirstSeenTracker(), MergerAuthorizer: func(login string) bool {
		return testTrustedMergers[strings.ToLower(strings.TrimSpace(login))]
	}}), restore
}

// Queue-aware base sync (hivecommons/hive#22646): the engine's update-branch
// (the base preparation front and the lanes' behind refresh) is skipped in
// enforce on a queue-gated base, holding the PR as behind, and still runs in
// shadow and on an ungated base.
func TestUpdateBranchAndSkipQueueGatedBase(t *testing.T) {
	const head = "sha-head"
	for _, tc := range []struct {
		name        string
		mode        string
		gated       bool
		wantUpdates int
		wantReason  string
	}{
		{"enforce on a gated base skips the update", hgithub.QueueAwareBaseSyncEnforce, true, 0, "behind"},
		{"shadow on a gated base still updates", hgithub.QueueAwareBaseSyncShadow, true, 1, "check-pending"},
		{"enforce on an ungated base still updates", hgithub.QueueAwareBaseSyncEnforce, false, 1, "check-pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			updates := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if servePRCommitsSigned(w, r) {
					return
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/pulls/7":
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "head": map[string]string{"sha": head}, "base": map[string]string{"ref": "main", "sha": "base1"}})
				case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/widget/pulls/7/update-branch":
					updates++
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"message":"Updating pull request branch."}`))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			c, restore := newQueueGatedSweepClient(srv.URL, tc.mode, tc.gated)
			defer restore()
			event, reason, err := c.updateBranchAndSkip(context.Background(), "acme/widget", "acme", "widget", 7, head, "sha-base", "behind", currentBaseTestPR(false, "feature", "alice", "behind"))
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
			mu.Lock()
			defer mu.Unlock()
			if updates != tc.wantUpdates || event.BranchUpdated != (tc.wantUpdates > 0) {
				t.Fatalf("update-branch calls = %d (BranchUpdated %v), want %d", updates, event.BranchUpdated, tc.wantUpdates)
			}
		})
	}
}

// Queue-aware base sync (hivecommons/hive#22646): the merge train's sibling
// refresh after the front merged is skipped in enforce on a queue-gated base;
// a dirty sibling's rebase request is unaffected.
func TestMergeTrainAfterFrontMergeQueueGatedBase(t *testing.T) {
	t0 := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		mode        string
		gated       bool
		wantUpdates []int
	}{
		{"enforce on a gated base skips the sibling refresh", hgithub.QueueAwareBaseSyncEnforce, true, nil},
		{"shadow on a gated base still refreshes", hgithub.QueueAwareBaseSyncShadow, true, []int{21}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &mergeTrainAPI{
				files: map[int][]string{20: {"a.go"}, 21: {"a.go"}, 22: {"a.go"}},
				state: map[int]string{20: "clean", 21: "clean", 22: "clean"},
			}
			srv := newMergeTrainServer(t, api)
			defer srv.Close()
			var mu sync.Mutex
			var requests []RebaseRequest
			resolver := RebaseResolverFunc(func(_ context.Context, req RebaseRequest) error {
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, req)
				return nil
			})
			c, restore := newQueueGatedSweepClient(srv.URL, tc.mode, tc.gated)
			defer restore()
			// sibling_refresh=all: this test pins the queue-aware verdict's
			// effect on the post-merge sibling refresh, which the front-only
			// default already skips everywhere.
			c.mergeTrainPolicy = func() MergeTrainPolicy {
				return MergeTrainPolicy{Enabled: true, MaxRebaseAttempts: 2, SiblingRefresh: MergeTrainSiblingRefreshAll}
			}
			c.rebaseResolver = resolver
			prs := []*gh.PullRequest{mtPR(20, t0, ""), mtPR(21, t0.Add(time.Minute), ""), mtPR(22, t0.Add(2*time.Minute), "")}
			mtReady(c, "self", prs...)
			plan := c.planMergeTrains(context.Background(), "self", "acme/widget", "acme", "widget", prs, func(*gh.PullRequest) string { return "" })
			if !plan.isFront(20) {
				t.Fatalf("front = %v", plan.groups)
			}
			// The front merged: GitHub now says #21 is behind, #22 dirty.
			api.mu.Lock()
			api.state[21], api.state[22] = "behind", "dirty"
			api.mu.Unlock()
			c.mergeTrainAfterFrontMerge(context.Background(), plan, 20)
			api.mu.Lock()
			updates := append([]int(nil), api.updates...)
			api.mu.Unlock()
			if !reflect.DeepEqual(updates, tc.wantUpdates) {
				t.Fatalf("update-branch on %v, want %v", updates, tc.wantUpdates)
			}
			mu.Lock()
			got := append([]RebaseRequest(nil), requests...)
			mu.Unlock()
			if len(got) != 1 || got[0].Number != 22 {
				t.Fatalf("rebase requests = %+v, want the dirty sibling #22 alone", got)
			}
		})
	}
}
