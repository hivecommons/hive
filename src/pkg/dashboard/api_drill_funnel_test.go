package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/timeline"
)

// Drill funnel readout tests (hivecommons/hive#29504): the five numbers the
// 2027-01-01 outage audit measured, served over a caller-chosen window from
// the state the hive already keeps. The fixtures seed all three sources —
// the lifecycle timeline (spans), the review queue snapshot (depth gauge)
// and the memoised stage tracker payload (park gauge) — so one request
// proves the readout folds them into the one shape a drill diffs.

// drillFunnelServer builds a server whose timeline carries two issue
// journeys (one closed inside a 4h window, one well outside it), whose
// review queue holds one fix, one docs and one test PR, and whose stage
// tracker cache parks two rows on a decision and one on a human merge.
func drillFunnelServer(t *testing.T, now time.Time) *Server {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(review.SetVerdictsPathForTest(filepath.Join(dir, "verdicts.json")))
	t.Cleanup(review.SetDispatchStatePathForTest(filepath.Join(dir, "dispatch.json")))

	s := covApiServer(t)
	resetLifecycleStore() // the timeline is process-global; start the drill's history empty
	store := s.LifecycleTimeline()
	record := func(ref string, kind timeline.Kind, at time.Time, attrs map[string]string) {
		store.Record(timeline.Event{IssueRef: ref, Kind: kind, At: at.UnixMilli(), Attrs: attrs})
	}
	// In-window journey: kicked 3h ago, claimed 2h ago, PR 90m ago, merged 30m ago.
	record("repo1#4", timeline.KindKicked, now.Add(-3*time.Hour), nil)
	record("repo1#4", timeline.KindStarted, now.Add(-2*time.Hour), nil)
	record("repo1#4", timeline.KindPROpened, now.Add(-90*time.Minute), map[string]string{timeline.AttrPRRef: "repo1#900"})
	record("repo1#4", timeline.KindMerged, now.Add(-30*time.Minute), nil)
	// Out-of-window journey: every span closed 7-10h ago.
	record("repo1#5", timeline.KindKicked, now.Add(-10*time.Hour), nil)
	record("repo1#5", timeline.KindStarted, now.Add(-9*time.Hour), nil)
	record("repo1#5", timeline.KindPROpened, now.Add(-8*time.Hour), map[string]string{timeline.AttrPRRef: "repo1#901"})
	record("repo1#5", timeline.KindMerged, now.Add(-7*time.Hour), nil)

	opened := now.Add(-3 * time.Hour)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: opened,
		PRs: ghpkg.PRResult{
			Items: []ghpkg.PullRequest{
				{Repo: "repo1", Number: 1, Title: "fix: crash on empty config", Author: "alice", HeadSHA: "h1", CIStatus: "success", CreatedAt: opened},
				{Repo: "repo1", Number: 2, Title: "docs: explain the queue", Author: "bob", HeadSHA: "h2", CIStatus: "success", CreatedAt: opened},
				{Repo: "repo1", Number: 3, Title: "test: cover the queue", Author: "carol", HeadSHA: "h3", CIStatus: "success", CreatedAt: opened},
			},
		},
	}}

	body, err := json.Marshal(StageTrackerResponse{
		WaitingOnHuman: StageTrackerWaitingOnHuman{
			Count: 3,
			Items: []StageTrackerWaitingItem{
				{Repo: "myorg/repo1", Number: 10, Type: "pr", Kind: waitKindNeedsDecision},
				{Repo: "myorg/repo1", Number: 11, Type: "issue", Kind: waitKindNeedsDecision},
				{Repo: "myorg/repo1", Number: 12, Type: "pr", Kind: waitKindReadyForHumanMerge},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal tracker payload: %v", err)
	}
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache = stageTrackerCache{body: body, generatedAt: now}
	s.stageTrackerCacheMu.Unlock()
	s.statusMu.Lock()
	s.status = &StatusPayload{}
	s.statusMu.Unlock()
	return s
}

func getDrillFunnel(t *testing.T, s *Server, query string) (*httptest.ResponseRecorder, drillFunnelResponse) {
	t.Helper()
	rec := doGet(s, "/api/drill/funnel"+query)
	var body drillFunnelResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v\n%s", err, rec.Body.String())
		}
	}
	return rec, body
}

// TestHandleDrillFunnel_ServesTheAuditFunnelOverAWindow is the core
// contract: over a 4h window the readout reports the in-window journey's
// claim lag, claim→PR and PR→merge (the out-of-window journey excluded),
// the review queue's priority-split depth, and the needs-decision park
// count off the memoised tracker payload.
func TestHandleDrillFunnel_ServesTheAuditFunnelOverAWindow(t *testing.T) {
	now := time.Now().UTC()
	s := drillFunnelServer(t, now)

	rec, body := getDrillFunnel(t, s, "?window=4h")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if body.Window != (4 * time.Hour).String() {
		t.Fatalf("window = %q, want 4h0m0s", body.Window)
	}
	if got := body.Spans.ClaimLag; got.N != 1 || got.P50 != 1 {
		t.Fatalf("claim_lag = %+v, want n=1 p50=1h (kicked 3h ago, claimed 2h ago)", got)
	}
	if got := body.Spans.StartToPR; got.N != 1 || got.P50 != 0.5 {
		t.Fatalf("start_to_pr = %+v, want n=1 p50=0.5h (claimed 2h ago, PR 90m ago)", got)
	}
	if got := body.Spans.PRToMerge; got.N != 1 || got.P50 != 1 {
		t.Fatalf("pr_to_merge = %+v, want n=1 p50=1h (PR 90m ago, merged 30m ago)", got)
	}
	if body.ReviewQueue == nil {
		t.Fatal("review_queue gauge absent")
	}
	if rq := *body.ReviewQueue; rq.Total != 3 || rq.High != 1 || rq.Normal != 1 || rq.Low != 1 {
		t.Fatalf("review_queue = %+v, want total=3 high=1 normal=1 low=1", rq)
	}
	if body.NeedsDecisionParks == nil || *body.NeedsDecisionParks != 2 {
		t.Fatalf("needs_decision_parks = %v, want 2 (the ready-for-human-merge row is not a decision)", body.NeedsDecisionParks)
	}
}

// TestHandleDrillFunnel_DefaultWindowAndValidation pins the default 1h
// window (the drill's own length — only the merge closed inside it above)
// and the parameter contract: a window below 1m, above 24h or not a
// duration is a 400, never a silent clamp.
func TestHandleDrillFunnel_DefaultWindowAndValidation(t *testing.T) {
	now := time.Now().UTC()
	s := drillFunnelServer(t, now)

	rec, body := getDrillFunnel(t, s, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("default status %d: %s", rec.Code, rec.Body.String())
	}
	if body.Window != drillFunnelDefaultWindow.String() {
		t.Fatalf("default window = %q, want %s", body.Window, drillFunnelDefaultWindow)
	}
	if got := body.Spans.PRToMerge; got.N != 1 {
		t.Fatalf("default pr_to_merge = %+v, want the 30m-old merge inside 1h", got)
	}
	if got := body.Spans.ClaimLag; got.N != 0 {
		t.Fatalf("default claim_lag = %+v, want n=0 (the claim closed 2h ago, outside 1h)", got)
	}
	for _, q := range []string{"?window=30s", "?window=48h", "?window=blue"} {
		if rec, _ := getDrillFunnel(t, s, q); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", q, rec.Code)
		}
	}
}
