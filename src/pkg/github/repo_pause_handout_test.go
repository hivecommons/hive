package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// A webhook re-read of an issue in a paused repository must not make it work.
func TestWebhookRereadOfAPausedRepoIssueIsNotWork(t *testing.T) {
	resetRESTAccountingForTest(t, time.Now())
	ResetRateLimitPacingForTest()
	t.Cleanup(ResetRateLimitPacingForTest)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 7, "title": "Login loops", "state": "open",
			"user": map[string]any{"login": "karibhou"},
		})
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "org", []string{"repo"})
	c.SetRepoPausedFunc(func(string) bool { return true })

	snap, err := c.FetchWebhookItemSnapshot(context.Background(), "repo", 7, false)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Patch.Bucket == WebhookBucketActionable || snap.Patch.Issue != nil {
		t.Fatal("a paused repository's issue was classified as work")
	}
}

// The review backlog block sweep leaves a paused repository alone.
func TestReviewBacklogBlockSweepSkipsPausedRepo(t *testing.T) {
	withReviewBacklogState(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/repos/o/r/pulls/5" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"number":5,"state":"closed","merged":true}`)
	}))
	t.Cleanup(srv.Close)
	sink := &fakeResolverSink{fakeBacklogSink: fakeBacklogSink{dest: config.ReviewBacklogLinear}}
	c := reviewTestClient(t, srv.URL)
	c.SetReviewBacklogRouting(func() ReviewBacklogRouting {
		return ReviewBacklogRouting{Backlog: config.ReviewBacklogConfig{Destination: config.ReviewBacklogLinear, MinSeverity: "P3"}, Sink: sink}
	})
	ledger := newReviewBacklogLedger()
	ledger.setFingerprint("o/r", "fp-merged", reviewBacklogFingerprintRecord{
		Destination: config.ReviewBacklogLinear, ItemID: "id-a", ItemKey: "ENG-A", BlockedOnPR: 5, BlockState: reviewBacklogBlockBlocked,
	})
	if err := ledger.save("", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	c.SetRepoPausedFunc(func(string) bool { return true })

	res := ReconcileReviewBacklogBlocks(context.Background(), c, nil)
	if res.Checked != 0 || res.Lifted != 0 || len(sink.lifted) != 0 {
		t.Fatal("the sweep acted on a block in a paused repository")
	}
}
