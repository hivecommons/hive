package github

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// hivecommons/hive#28818: an adjudicator's recommendation arrives through the
// review-request drop box, is authorized by the file's owner, and reaches the
// relay the dashboard installed. Nothing is submitted to the forge.

func recommendationResult(t *testing.T, reqPath string) ReviewResponse {
	t.Helper()
	data, err := os.ReadFile(strings.TrimSuffix(reqPath, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("read result: %v", err)
	}
	var resp ReviewResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	return resp
}

func writeRecommendationRequest(t *testing.T, dir string, req ReviewRequest) string {
	t.Helper()
	path, err := WriteReviewRequest(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func inPodPayload() *RecommendationRequest {
	return &RecommendationRequest{Type: "issue", Recommendation: "needs-owner",
		Reason: "I cannot tell what the owner wants here.", Revision: "digest-1", Checked: []string{"the issue"}}
}

// A well-formed request reaches the relay with the agent the file names, and
// the result file tells the adjudicator what was stored.
func TestRecommendationRequestRecorded(t *testing.T) {
	c := reviewTestClient(t, "http://127.0.0.1:0")
	dir := withReviewDir(t)
	recs := captureAudit(c)
	var gotAgent string
	var gotReq ReviewRequest
	c.SetRecommendationRelay(func(ctx context.Context, agent string, req ReviewRequest) (RecommendationReceipt, error) {
		gotAgent, gotReq = agent, req
		return RecommendationReceipt{Recorded: true, Recommendation: "needs-owner", Note: "The adjudicator recommends: the owner decides."}, nil
	})
	t.Cleanup(func() { c.SetRecommendationRelay(nil) })

	reqPath := writeRecommendationRequest(t, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: ReviewEventRecommendation, Agent: "adjudicator", Recommendation: inPodPayload(),
	})
	c.ProcessReviewRequestsOnce(context.Background())

	if gotAgent != "adjudicator" || gotReq.Number != 5 || gotReq.Recommendation == nil ||
		gotReq.Recommendation.Reason != "I cannot tell what the owner wants here." || gotReq.Recommendation.Revision != "digest-1" {
		t.Fatalf("relay saw agent %q request %+v", gotAgent, gotReq.Recommendation)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Fatalf("a recorded recommendation must be consumed, still at %s", reqPath)
	}
	if resp := recommendationResult(t, reqPath); !resp.OK || resp.State != ReviewEventRecommendation ||
		!strings.Contains(resp.Note, "the owner decides") {
		t.Fatalf("result = %+v, want ok with the stored recommendation", resp)
	}
	// The record is the write this path performs, so it lands in the audit
	// trail under the recording agent, with the stored recommendation named.
	rec, ok := findAudit(*recs, AuditActionRecommendationRecorded)
	if !ok {
		t.Fatalf("no %s entry among %+v", AuditActionRecommendationRecorded, *recs)
	}
	if rec.Repo != "o/r" || rec.Target != 5 || rec.Agent != "adjudicator" {
		t.Errorf("typed = %q/%d agent %q, want o/r/5 adjudicator", rec.Repo, rec.Target, rec.Agent)
	}
	if !strings.Contains(rec.Detail, "recommendation=needs-owner") {
		t.Errorf("detail %q must name the stored recommendation", rec.Detail)
	}
}

// No relay configured fails closed: the request is denied with the reason,
// never dropped silently.
func TestRecommendationRequestDeniedWithoutRelay(t *testing.T) {
	c := reviewTestClient(t, "http://127.0.0.1:0")
	dir := withReviewDir(t)

	reqPath := writeRecommendationRequest(t, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: ReviewEventRecommendation, Agent: "adjudicator", Recommendation: inPodPayload(),
	})
	c.ProcessReviewRequestsOnce(context.Background())

	if resp := recommendationResult(t, reqPath); resp.OK || !strings.Contains(resp.Error, "fail closed") {
		t.Fatalf("result = %+v, want a fail-closed refusal", resp)
	}
	if _, err := os.Stat(reqPath + ".denied"); err != nil {
		t.Fatalf("a denied request is quarantined: %v", err)
	}
}

// The file's owner must be the agent the request names: the same
// forge-resistance a review is gated with.
func TestRecommendationRequestDeniedByAuthorizer(t *testing.T) {
	c := reviewTestClient(t, "http://127.0.0.1:0")
	c.reviewAuthz = func(agent string, uid int) error {
		return os.ErrPermission
	}
	dir := withReviewDir(t)
	c.SetRecommendationRelay(func(context.Context, string, ReviewRequest) (RecommendationReceipt, error) {
		t.Fatal("an unauthorized recommendation reached the relay")
		return RecommendationReceipt{}, nil
	})
	t.Cleanup(func() { c.SetRecommendationRelay(nil) })

	reqPath := writeRecommendationRequest(t, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: ReviewEventRecommendation, Agent: "adjudicator", Recommendation: inPodPayload(),
	})
	c.ProcessReviewRequestsOnce(context.Background())

	if resp := recommendationResult(t, reqPath); resp.OK || !strings.Contains(resp.Error, "authorization denied") {
		t.Fatalf("result = %+v, want an authorization denial", resp)
	}
}

// A hopeless request is quarantined with the fix named, exactly as a malformed
// review is.
func TestRecommendationRequestShapeErrors(t *testing.T) {
	c := reviewTestClient(t, "http://127.0.0.1:0")
	dir := withReviewDir(t)
	for name, req := range map[string]ReviewRequest{
		"no payload":  {Repo: "o/r", Number: 5, Event: ReviewEventRecommendation, Agent: "adjudicator"},
		"no revision": {Repo: "o/r", Number: 5, Event: ReviewEventRecommendation, Agent: "adjudicator", Recommendation: &RecommendationRequest{Type: "issue", Recommendation: "hold", Reason: "x"}},
		"no reason":   {Repo: "o/r", Number: 5, Event: ReviewEventRecommendation, Agent: "adjudicator", Recommendation: &RecommendationRequest{Type: "issue", Recommendation: "hold", Revision: "d"}},
		"bare send-back": {Repo: "o/r", Number: 5, Event: ReviewEventRecommendation, Agent: "adjudicator",
			Recommendation: &RecommendationRequest{Type: "issue", Recommendation: "send-back", Reason: "x", Revision: "d"}},
		"no number": {Repo: "o/r", Event: ReviewEventRecommendation, Agent: "adjudicator", Recommendation: inPodPayload()},
	} {
		reqPath := writeRecommendationRequest(t, dir, req)
		c.ProcessReviewRequestsOnce(context.Background())
		if resp := recommendationResult(t, reqPath); resp.OK || resp.Error == "" {
			t.Errorf("%s: result = %+v, want a shape refusal", name, resp)
		}
		if _, err := os.Stat(reqPath + ".bad"); err != nil {
			t.Errorf("%s: a malformed request is quarantined: %v", name, err)
		}
	}
}

// A final refusal from the hive (the item does not ask) is answered, not
// retried; a transient failure is kept for the next pass.
func TestRecommendationRequestRefusalAndRetry(t *testing.T) {
	c := reviewTestClient(t, "http://127.0.0.1:0")
	dir := withReviewDir(t)
	c.SetRecommendationRelay(func(context.Context, string, ReviewRequest) (RecommendationReceipt, error) {
		return RecommendationReceipt{Recorded: false, Note: "this item does not ask a person right now"}, nil
	})
	reqPath := writeRecommendationRequest(t, dir, ReviewRequest{
		Repo: "o/r", Number: 5, Event: ReviewEventRecommendation, Agent: "adjudicator", Recommendation: inPodPayload(),
	})
	c.ProcessReviewRequestsOnce(context.Background())
	if resp := recommendationResult(t, reqPath); resp.OK || !strings.Contains(resp.Error, "does not ask") {
		t.Fatalf("result = %+v, want the final refusal", resp)
	}
	if _, err := os.Stat(reqPath + ".denied"); err != nil {
		t.Fatalf("a refused request is quarantined: %v", err)
	}

	c.SetRecommendationRelay(func(context.Context, string, ReviewRequest) (RecommendationReceipt, error) {
		return RecommendationReceipt{}, context.DeadlineExceeded
	})
	t.Cleanup(func() { c.SetRecommendationRelay(nil) })
	reqPath = writeRecommendationRequest(t, dir, ReviewRequest{
		Repo: "o/r", Number: 6, Event: ReviewEventRecommendation, Agent: "adjudicator", Recommendation: inPodPayload(),
	})
	c.ProcessReviewRequestsOnce(context.Background())
	if resp := recommendationResult(t, reqPath); resp.OK || !strings.Contains(resp.Error, "deadline") {
		t.Fatalf("result = %+v, want the transient error", resp)
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("a transient failure must keep the request for retry: %v", err)
	}
	// The shared backoff applies: an immediate pass does not hammer the relay
	// with the same failing request.
	seen := 0
	c.SetRecommendationRelay(func(context.Context, string, ReviewRequest) (RecommendationReceipt, error) {
		seen++
		return RecommendationReceipt{Recorded: true}, nil
	})
	c.ProcessReviewRequestsOnce(context.Background())
	if seen != 0 {
		t.Fatalf("an immediate pass retried a request inside its backoff window (%d calls)", seen)
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("the backed-off request must stay queued: %v", err)
	}
}
