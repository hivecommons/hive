package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// The reviewer lane over-reported its own depth: it iterated the whole review
// queue with no Reviewed / ReviewIncomplete filter, so a fully reviewed head
// was offered (and claimable) and OfferableTotal counted it. The lane is the
// cluster autoscaler's demand signal, so that inflated the reviewer pool.
//
// A reviewer can only claim a head with no aggregate verdict for the current
// head (!Reviewed) or one still being collected (ReviewIncomplete). The tests
// below pin that predicate on listing, OfferableTotal and claiming alike, and
// guard against "fixing" it with a confidence_score test: a requires_human
// head is capped at ConfidenceNeedsAttentionCap (3) even when fully reviewed,
// so the score is mergeability, not review coverage.

// reviewerLaneJudgedTestServer serves four heads on the review queue:
//
//	#1 settled:      reviewed, a settled approve aggregate         -> withheld
//	#2 partial:      reviewed, VerdictIncomplete (still owed work) -> offerable
//	#3 unreviewed:   no aggregate at the current head              -> offerable
//	#4 requires_human: fully reviewed, confidence_score 3          -> withheld
func reviewerLaneJudgedTestServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	verdictsPath := filepath.Join(t.TempDir(), "review-verdicts.json")
	if err := review.WriteArtifact(verdictsPath, review.Artifact{Items: []review.Aggregate{
		{
			Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Verdict: review.VerdictApprove,
			Confidence: review.Confidence{Score: review.ConfidenceMax},
		},
		{
			Repo: "myorg/repo1", Number: 2, HeadSHA: "h2", Verdict: review.VerdictIncomplete,
			Confidence: review.Confidence{Score: review.ConfidenceNeedsAttentionCap},
		},
		{
			Repo: "myorg/repo1", Number: 4, HeadSHA: "h4", Verdict: review.VerdictRequiresHuman,
			RequiresHuman: true,
			Confidence:    review.Confidence{Score: review.ConfidenceNeedsAttentionCap},
		},
	}}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}

	// reviewQueueTestServer installs the verdicts path and the scheduler seam;
	// replace its three PRs with the four heads this test names.
	s := reviewQueueTestServer(t, verdictsPath)
	opened := time.Now().Add(-3 * time.Hour)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: opened,
		PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{
			{Repo: "repo1", Number: 1, Title: "settled head", Author: "alice", HeadSHA: "h1", CIStatus: "success", CreatedAt: opened},
			{Repo: "repo1", Number: 2, Title: "partial head", Author: "alice", HeadSHA: "h2", CIStatus: "success", CreatedAt: opened},
			{Repo: "repo1", Number: 3, Title: "unreviewed head", Author: "alice", HeadSHA: "h3", CIStatus: "success", CreatedAt: opened},
			{Repo: "repo1", Number: 4, Title: "requires a human", Author: "alice", HeadSHA: "h4", CIStatus: "success", CreatedAt: opened},
		}},
	}}

	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted",
	})
	return s
}

func decodeReviewerRoleWork(t *testing.T, s *Server) clankerRoleWorkResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=reviewer", "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("generic reviewer lane = %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

func TestReviewerLaneOffersOnlyClaimableHeads(t *testing.T) {
	s := reviewerLaneJudgedTestServer(t)
	resp := decodeReviewerRoleWork(t, s)

	offered := map[int]bool{}
	for _, item := range resp.Items {
		offered[item.Number] = true
	}
	// (a) a fully reviewed head is not in items.
	if offered[1] {
		t.Errorf("settled head #1 was offered: %+v", resp.Items)
	}
	// (d) a requires_human head at confidence_score 3 is withheld, not
	// offered. This is the regression guard: the score is mergeability, not
	// review coverage, so no confidence test may be used here.
	if offered[4] {
		t.Errorf("requires_human head #4 was offered at confidence_score 3: %+v", resp.Items)
	}
	// (b) a partial head IS offerable.
	if !offered[2] {
		t.Errorf("partial head #2 (review_incomplete) was not offered: %+v", resp.Items)
	}
	// (c) an unreviewed head IS offerable.
	if !offered[3] {
		t.Errorf("unreviewed head #3 was not offered: %+v", resp.Items)
	}

	// OfferableTotal counts only the survivors, never the whole queue.
	if resp.OfferableTotal != 2 {
		t.Errorf("offerable_total = %d, want 2 (only #2 and #3)", resp.OfferableTotal)
	}
	// lane_total stays the whole lane: items plus withheld.
	if resp.LaneTotal != len(resp.Items)+len(resp.Withheld) {
		t.Errorf("lane_total = %d, want len(items)+len(withheld) = %d",
			resp.LaneTotal, len(resp.Items)+len(resp.Withheld))
	}
	if resp.LaneTotal != 4 || resp.Total != 4 || resp.ActionableTotal != 4 {
		t.Errorf("lane_total/total/actionable_total = %d/%d/%d, want 4/4/4", resp.LaneTotal, resp.Total, resp.ActionableTotal)
	}

	// (a) a judged head appears in withheld with a truthful reason.
	withheld := map[int]clankerRoleWorkWithheld{}
	for _, row := range resp.Withheld {
		withheld[row.Number] = row
	}
	for _, n := range []int{1, 4} {
		row, ok := withheld[n]
		if !ok {
			t.Fatalf("judged head #%d is in neither items nor withheld: %+v", n, resp)
		}
		if row.Reason != withheldReasonReviewSettled {
			t.Errorf("withheld #%d reason = %q, want %q", n, row.Reason, withheldReasonReviewSettled)
		}
		if row.Short == "" || row.Detail == "" || row.Filtered == "" {
			t.Errorf("withheld #%d is not explainable: %+v", n, row)
		}
		if _, ok := withheldReasonLabels[row.Reason]; !ok {
			t.Errorf("withheld #%d reason %q has no operator prose", n, row.Reason)
		}
	}
}

func TestClaimInReviewQueueLaneRefusesJudgedHead(t *testing.T) {
	s := reviewerLaneJudgedTestServer(t)

	// (e) a settled head is listed as withheld, so claiming it must be
	// refused rather than handed out behind the listing's back.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "reviewer", "repo": "repo1", "number": 1})
	if rec.Code != http.StatusConflict {
		t.Fatalf("claim of judged head #1 = %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["status"] != "not_in_lane" || out["ok"] != false {
		t.Fatalf("claim of judged head #1 = %+v, want not_in_lane", out)
	}

	// (b) the same claim path still hands out the partial head the listing
	// offered, so listing and claiming agree in both directions.
	rec = roleWorkPost(t, s, "/api/contribute/role-work/claim", "alice",
		map[string]any{"role": "reviewer", "repo": "repo1", "number": 2})
	if rec.Code != http.StatusOK {
		t.Fatalf("claim of partial head #2 = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// TestReviewerLaneTotalCountsPastTheWithheldPageCap pins the totals' honesty,
// the same rule the issue lane's TestRoleWorkLaneTotalCountsPastTheWithheldPageCap
// carries: the withheld array is one page capped at clankerLaneWorkMaxLimit
// rows, but lane_total and total count every withheld head, so a hub with more
// judged heads than one page still reports its true depth instead of silently
// shrinking.
func TestReviewerLaneTotalCountsPastTheWithheldPageCap(t *testing.T) {
	total := clankerLaneWorkMaxLimit + 5
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	opened := time.Now().Add(-3 * time.Hour)
	verdictsPath := filepath.Join(t.TempDir(), "review-verdicts.json")
	aggs := make([]review.Aggregate, 0, total)
	prs := make([]ghpkg.PullRequest, 0, total)
	for i := 1; i <= total; i++ {
		head := fmt.Sprintf("h%d", i)
		aggs = append(aggs, review.Aggregate{
			Repo: "myorg/repo1", Number: i, HeadSHA: head, Verdict: review.VerdictApprove,
			Confidence: review.Confidence{Score: review.ConfidenceMax},
		})
		prs = append(prs, ghpkg.PullRequest{
			Repo: "repo1", Number: i, Title: "settled head", Author: "alice",
			HeadSHA: head, CIStatus: "success", CreatedAt: opened,
		})
	}
	if err := review.WriteArtifact(verdictsPath, review.Artifact{Items: aggs}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	s := reviewQueueTestServer(t, verdictsPath)
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: opened,
		PRs:         ghpkg.PRResult{Items: prs},
	}}
	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: "alice", Role: "reviewer"}}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "trusted",
	})

	resp := decodeReviewerRoleWork(t, s)
	if len(resp.Items) != 0 || resp.OfferableTotal != 0 {
		t.Fatalf("items = %d (offerable_total %d), want nothing offerable: every head is judged",
			len(resp.Items), resp.OfferableTotal)
	}
	if len(resp.Withheld) != clankerLaneWorkMaxLimit {
		t.Fatalf("withheld page = %d rows, want the %d-row cap", len(resp.Withheld), clankerLaneWorkMaxLimit)
	}
	if resp.LaneTotal != total || resp.Total != total {
		t.Fatalf("lane_total = %d, total = %d, want %d: the totals must count past the page cap",
			resp.LaneTotal, resp.Total, total)
	}
	if resp.Withheld[0].Reason != withheldReasonReviewSettled {
		t.Fatalf("withheld row = %+v, want the review_settled reason", resp.Withheld[0])
	}
}
