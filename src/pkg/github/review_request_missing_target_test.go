package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// A review request naming an issue number (or a PR that is gone) gets 404
// from the review POST and from the reconciliation lookup. It used to be
// journaled Unknown and retried until the 24h horizon
// (hivecommons/hive#27119). It must be quarantined, and an attempt whose
// outcome is unknown must not be posted again because the lookup failed.
func TestReviewRequestWatcher_MissingTargetIsQuarantined(t *testing.T) {
	tests := []struct {
		name string
		// postStatus is the answer to the review POST.
		postStatus int
		// prStatus is the answer to GET pulls/585.
		prStatus int
		// ticks is how many eligible attempts the watcher gets.
		ticks      int
		wantPosts  int
		wantFailed bool
	}{
		{"post answers 404: quarantined on the first attempt", http.StatusNotFound, http.StatusNotFound, 1, 1, true},
		{"unknown attempt, lookup answers 404: quarantined without a second post", http.StatusBadGateway, http.StatusNotFound, 2, 1, true},
		{"unknown attempt, PR still readable: keeps retrying", http.StatusBadGateway, http.StatusOK, 2, 1, false},
		{"unknown attempt, PR read fails: keeps retrying", http.StatusBadGateway, http.StatusInternalServerError, 2, 1, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			posts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls/585/reviews"):
					posts++
					w.WriteHeader(tt.postStatus)
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls/585"):
					w.WriteHeader(tt.prStatus)
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 585})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := reviewTestClient(t, srv.URL)
			c.SetMutationBoundary(replayTestBoundary(t))
			dir := withReviewDir(t)
			reqPath, err := WriteReviewRequest(dir, ReviewRequest{Repo: "o/r", Number: 585, Event: "comment", Agent: "reviewer", Body: "The retry loop never exits."})
			if err != nil {
				t.Fatal(err)
			}

			now := time.Now()
			for range tt.ticks {
				c.processReviewRequests(context.Background(), func() time.Time { return now })
				now = now.Add(requestRetryMax + time.Second)
			}

			if posts != tt.wantPosts {
				t.Errorf("review POST ran %d times, want %d", posts, tt.wantPosts)
			}
			_, statErr := os.Stat(reqPath + ".failed")
			if failed := statErr == nil; failed != tt.wantFailed {
				t.Fatalf("quarantined = %v, want %v", failed, tt.wantFailed)
			}
			if !tt.wantFailed {
				if _, err := os.Stat(reqPath); err != nil {
					t.Fatalf("request must stay queued for retry: %v", err)
				}
				return
			}
			raw, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
			if err != nil {
				t.Fatal(err)
			}
			var resp ReviewResponse
			if err := json.Unmarshal(raw, &resp); err != nil {
				t.Fatal(err)
			}
			if resp.OK || !strings.Contains(resp.Error, "o/r#585 is not a pull request") {
				t.Fatalf("result must tell the agent the target is not a pull request: %+v", resp)
			}
		})
	}
}
