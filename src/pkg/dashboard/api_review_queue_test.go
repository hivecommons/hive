package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// reviewQueueTestServer serves a snapshot with an agent coverage PR (reviewed,
// safe, green), a contributor fix (unreviewed), and a held docs PR.
func reviewQueueTestServer(t *testing.T, verdictsFile string) *Server {
	t.Helper()
	t.Cleanup(review.SetVerdictsPathForTest(verdictsFile))

	s := covApiServer(t)
	opened := time.Now().Add(-3 * time.Hour)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: opened,
		PRs: ghpkg.PRResult{
			Items: []ghpkg.PullRequest{
				{Repo: "repo1", Number: 1, Title: "[quality] test: cover rescan", Author: "bot", Labels: []string{"agent/quality"}, HeadSHA: "h1", CIStatus: "success", CreatedAt: opened},
				{Repo: "repo1", Number: 2, Title: "fix: crash on empty config", Author: "alice", HeadSHA: "h2", CIStatus: "failure", CreatedAt: opened},
			},
			Held: []ghpkg.PullRequest{
				{Repo: "repo1", Number: 3, Title: "docs: explain the queue", Author: "bot", Labels: []string{"hold"}, HeadSHA: "h3", CreatedAt: opened},
			},
		},
	}}
	return s
}

func decodeReviewQueue(t *testing.T, rec *httptest.ResponseRecorder) reviewQueueResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp reviewQueueResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

func TestHandleReviewQueue_RanksAndPages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review-verdicts.json")
	if err := review.WriteArtifact(path, review.Artifact{Items: []review.Aggregate{{
		Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Verdict: review.VerdictApprove,
		Confidence: review.Confidence{Score: review.ConfidenceMax},
	}}}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}

	s := reviewQueueTestServer(t, path)

	// Through the mux, so the route registration is covered too.
	page1 := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue?limit=2"))
	if page1.Total != 3 || page1.Limit != 2 || page1.Offset != 0 || !page1.HasMore || len(page1.Items) != 2 {
		t.Fatalf("page 1 = %+v", page1)
	}
	first := page1.Items[0]
	if first.Repo != "myorg/repo1" || first.Number != 2 || first.Position != 1 || first.HiveAuthored || first.Priority != ghpkg.ReviewPriorityHigh {
		t.Fatalf("contributor fix should lead the queue: %+v", first)
	}
	if first.Reviewed || first.ConfidenceBand != ghpkg.ReviewQueueBandNeedsAttention || len(first.Reasons) == 0 {
		t.Fatalf("unreviewed fix = %+v", first)
	}
	if held := page1.Items[1]; held.Number != 3 || !held.Held {
		t.Fatalf("second entry = %+v, want the held docs PR", held)
	}

	page2 := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue?limit=2&offset=2"))
	if page2.HasMore || len(page2.Items) != 1 {
		t.Fatalf("page 2 = %+v", page2)
	}
	last := page2.Items[0]
	if last.Number != 1 || last.Position != 3 || !last.Reviewed || last.ConfidenceScore == nil || *last.ConfidenceScore != review.ConfidenceMax {
		t.Fatalf("agent coverage entry = %+v", last)
	}

	beyond := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue?offset=10"))
	if beyond.Total != 3 || beyond.HasMore || beyond.Items == nil || len(beyond.Items) != 0 {
		t.Fatalf("offset past the end = %+v", beyond)
	}
	if def := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue")); def.Limit != reviewQueueDefaultLimit || len(def.Items) != 3 {
		t.Fatalf("default page = %+v", def)
	}
}

func TestReviewQueueAgentBlockedReadsRuntimePause(t *testing.T) {
	s := covApiServer(t)
	blocked := reviewQueueAgentBlocked(s.deps.AgentMgr)
	if blocked == nil || blocked("scanner") {
		t.Fatal("running scanner unexpectedly blocked")
	}
	if err := s.deps.AgentMgr.Pause("scanner", "watchdog-crashloop", "crash loop"); err != nil {
		t.Fatalf("pause scanner: %v", err)
	}
	if !blocked("scanner") {
		t.Fatal("crash-loop-paused scanner did not invalidate its pending dispatch")
	}
}

func TestHandleReviewQueue_IncludesPriorityHistory(t *testing.T) {
	s := reviewQueueTestServer(t, filepath.Join(t.TempDir(), "missing.json"))
	resp := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue"))
	if len(resp.History) != 1 {
		t.Fatalf("history len = %d, want 1", len(resp.History))
	}
	entry := resp.History[0]
	if entry.Total != 3 || entry.High != 1 || entry.Normal != 1 || entry.Low != 1 {
		t.Fatalf("history priority split = %+v, want total/high/normal/low 3/1/1/1", entry)
	}
	if entry.Timestamp <= 0 {
		t.Fatalf("history timestamp = %d, want unix millis", entry.Timestamp)
	}
}

func TestHandleReviewQueue_RejectsBadPaging(t *testing.T) {
	s := reviewQueueTestServer(t, filepath.Join(t.TempDir(), "missing.json"))
	for _, q := range []string{"limit=0", "limit=-1", "limit=abc", "limit=201", "offset=-1", "offset=x"} {
		rec := httptest.NewRecorder()
		s.handleReviewQueue(rec, httptest.NewRequest(http.MethodGet, "/api/review/queue?"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", q, rec.Code)
		}
	}
}

func TestHandleReviewQueue_MissingVerdictsRanksUnreviewed(t *testing.T) {
	s := reviewQueueTestServer(t, filepath.Join(t.TempDir(), "missing.json"))
	rec := httptest.NewRecorder()
	s.handleReviewQueue(rec, httptest.NewRequest(http.MethodGet, "/api/review/queue", nil))
	resp := decodeReviewQueue(t, rec)
	if resp.Total != 3 {
		t.Fatalf("total = %d", resp.Total)
	}
	for _, e := range resp.Items {
		if e.Reviewed || e.ConfidenceBand == ghpkg.ReviewQueueBandSafe {
			t.Fatalf("no verdicts on disk, yet %s#%d reads as reviewed/safe: %+v", e.Repo, e.Number, e)
		}
	}
}

func TestHandleReviewQueue_UnreadableVerdictsIs500(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review-verdicts.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := reviewQueueTestServer(t, path)
	rec := httptest.NewRecorder()
	s.handleReviewQueue(rec, httptest.NewRequest(http.MethodGet, "/api/review/queue", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
}

func TestHandleReviewQueue_NoSnapshotIsEmpty(t *testing.T) {
	t.Cleanup(review.SetVerdictsPathForTest(filepath.Join(t.TempDir(), "missing.json")))
	s := covApiServer(t)
	s.deps.Scheduler = nil
	rec := httptest.NewRecorder()
	s.handleReviewQueue(rec, httptest.NewRequest(http.MethodGet, "/api/review/queue", nil))
	resp := decodeReviewQueue(t, rec)
	if resp.Total != 0 || resp.HasMore || resp.Items == nil {
		t.Fatalf("empty queue = %+v", resp)
	}
}

func TestReviewConfigPut_PriorityLabels(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.Review.PriorityLabels {
		t.Fatal("priority_labels must default off")
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"priority_labels": true}); rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Review.PriorityLabels {
		t.Fatal("priority_labels not applied")
	}
	if rec := doPut(s, "/api/config/review", map[string]any{}); rec.Code != http.StatusOK || !s.deps.Config.Review.PriorityLabels {
		t.Fatal("an absent key must leave priority_labels untouched")
	}
}

// hivecommons/hive#24919: the queue response carries the per-head review
// timing fields (review_requested_at, perspectives, throttled_intervals)
// from the dispatch state, so a client such as Buzzsaw need not estimate
// the start of review from review comments.
func TestHandleReviewQueue_ReviewTiming(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "review-dispatch-state.json")
	t.Cleanup(review.SetDispatchStatePathForTest(statePath))

	now := time.Now().UTC()
	firstDispatch := now.Add(-40 * time.Minute)
	secondDispatch := now.Add(-20 * time.Minute)
	confirmed := now.Add(-5 * time.Minute)
	if err := review.WriteDispatchState(statePath, review.DispatchState{
		GeneratedAt: now,
		Pending: []review.PendingReview{
			{Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Perspective: review.PerspectiveCorrectness, Dispatched: secondDispatch},
		},
		Recent: []review.RecentReview{
			{Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Perspective: review.PerspectiveSecurity, Dispatched: firstDispatch, Confirmed: confirmed},
		},
		ProviderHolds: []review.ProviderHoldRecord{
			{Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Reason: "provider-headroom", FirstAt: now.Add(-35 * time.Minute), LastAt: now.Add(-30 * time.Minute), EndedAt: now.Add(-10 * time.Minute)},
		},
	}); err != nil {
		t.Fatalf("WriteDispatchState: %v", err)
	}

	s := reviewQueueTestServer(t, filepath.Join(t.TempDir(), "review-verdicts.json"))
	resp := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue"))
	var item *reviewQueueItem
	for i := range resp.Items {
		if resp.Items[i].Number == 1 && resp.Items[i].HeadSHA == "h1" {
			item = &resp.Items[i]
		}
	}
	if item == nil {
		t.Fatalf("repo1#1@h1 not in queue: %+v", resp.Items)
	}
	if !item.ReviewRequestedAt.Equal(firstDispatch) {
		t.Fatalf("review_requested_at = %v, want %v", item.ReviewRequestedAt, firstDispatch)
	}
	if len(item.PerspectiveRuns) != 2 || item.PerspectiveRuns[0].Perspective != review.PerspectiveSecurity ||
		!item.PerspectiveRuns[0].Confirmed.Equal(confirmed) || !item.PerspectiveRuns[1].Confirmed.IsZero() {
		t.Fatalf("perspectives = %+v, want the collected security run then the in-flight correctness run", item.PerspectiveRuns)
	}
	if len(item.ThrottledIntervals) != 1 || item.ThrottledIntervals[0].Reason != "provider-headroom" ||
		!item.ThrottledIntervals[0].EndAt.Equal(now.Add(-10*time.Minute)) {
		t.Fatalf("throttled_intervals = %+v, want the ended provider-headroom hold", item.ThrottledIntervals)
	}

	// The JSON a client sees carries the same fields under the documented
	// names (#24919), not just the Go struct.
	var raw struct {
		Items []struct {
			ReviewRequestedAt string `json:"review_requested_at"`
			Perspectives      []struct {
				Name      string  `json:"name"`
				StartedAt string  `json:"started_at"`
				DoneAt    *string `json:"done_at"`
			} `json:"perspectives"`
			ThrottledIntervals []struct {
				Reason string  `json:"reason"`
				Start  string  `json:"start"`
				End    *string `json:"end"`
			} `json:"throttled_intervals"`
		} `json:"items"`
	}
	rec := doOwnerGet(s, "/api/review/queue")
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	for _, it := range raw.Items {
		if it.ReviewRequestedAt == "" || len(it.Perspectives) != 2 || len(it.ThrottledIntervals) != 1 {
			continue
		}
		if it.Perspectives[0].Name != string(review.PerspectiveSecurity) || it.Perspectives[0].DoneAt == nil {
			t.Fatalf("raw perspectives = %+v, want security with done_at", it.Perspectives)
		}
		if it.Perspectives[1].Name != string(review.PerspectiveCorrectness) || it.Perspectives[1].DoneAt != nil {
			t.Fatalf("raw perspectives = %+v, want correctness without done_at", it.Perspectives)
		}
		if it.ThrottledIntervals[0].Reason != "provider-headroom" || it.ThrottledIntervals[0].End == nil {
			t.Fatalf("raw throttled_intervals = %+v, want the ended provider-headroom hold", it.ThrottledIntervals)
		}
		return
	}
	t.Fatalf("no queue item carried the timing fields: %+v", raw.Items)
}
