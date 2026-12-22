package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

const externalVerdictRouteHead = "0123456789abcdef0123456789abcdef01234567"

// externalVerdictFixedPRReader makes the route read the reviewed PR without a
// forge, so a handler test exercises admission and delivery rather than HTTP
// plumbing to GitHub.
type externalVerdictFixedPRReader struct {
	pr ghpkg.ReviewedPR
}

func (r externalVerdictFixedPRReader) ReviewedPR(context.Context, string, int) (ghpkg.ReviewedPR, error) {
	return r.pr, nil
}

// newExternalVerdictRouteServer builds a Server that authenticates one linked
// GitHub reviewer, grants it the reviewer role on o/r, and records the one
// minute the route spends writing verdict state in temp dirs. reviewsPosted
// counts the reviews the route POSTs to the fake forge.
func newExternalVerdictRouteServer(t *testing.T, reviewsPosted *int) *Server {
	t.Helper()

	// The lane claim store this server builds is durable
	// (hivecommons/hive#25906): point its ledger at a per-test directory so
	// a claim one test takes cannot be restored by the next test's server.
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())

	oldReportDir := review.DefaultReportDir
	oldDispatchPath := review.ReviewDispatchStatePath
	review.DefaultReportDir = t.TempDir()
	review.ReviewDispatchStatePath = filepath.Join(t.TempDir(), "dispatch.json")
	t.Cleanup(func() {
		review.DefaultReportDir = oldReportDir
		review.ReviewDispatchStatePath = oldDispatchPath
	})

	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reviews") {
			*reviewsPosted++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(forge.Close)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := ghpkg.NewClientForTest(forge.URL, "o", []string{"r"}, logger)
	client.SetReviewedPRReader(externalVerdictFixedPRReader{pr: ghpkg.ReviewedPR{
		HeadSHA: externalVerdictRouteHead,
		Author:  "someone",
	}})

	cfg := &config.Config{}
	cfg.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{{
			Login: "granted",
			Role:  "reviewer",
			Repos: []string{"o/r"},
		}},
	}

	return &Server{
		deps: &Dependencies{Config: cfg, GHClient: client},
		userSessions: map[string]*userSession{
			"session-1": {
				Username:        "granted",
				ExpiresAt:       time.Now().Add(time.Hour),
				GitHubLogin:     "granted",
				GitHubLinkSetAt: time.Now(),
			},
		},
	}
}

func externalVerdictRouteReport(repo string, number int, perspective string) map[string]any {
	return map[string]any{
		"lane":        "review-swarm",
		"kind":        "review",
		"findings":    []any{},
		"prs_opened":  []any{},
		"beads_filed": []any{},
		"summary":     "judged " + perspective,
		"perspective": perspective,
		"verdict":     "approve",
		"repo":        repo,
		"number":      number,
		"head_sha":    externalVerdictRouteHead,
	}
}

func externalVerdictRouteBody(t *testing.T, repo string, number int, report any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"repo":     repo,
		"number":   number,
		"head_sha": externalVerdictRouteHead,
		"body":     "Reviewed the change.",
		"report":   report,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return string(raw)
}

func postExternalVerdictAsReviewer(srv *Server, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/review-verdict", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-1"})
	w := httptest.NewRecorder()
	srv.handleContributeReviewVerdict(w, req)
	return w
}

func decodeExternalVerdictResponse(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return resp
}

// A fan-out reviewer submits an array of perspective reports and the route
// accepts it, records both perspectives, and posts exactly ONE review.
func TestExternalReviewVerdictAcceptsArrayAndPostsOneReview(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	body := externalVerdictRouteBody(t, "o/r", 50, []any{
		externalVerdictRouteReport("o/r", 50, "correctness"),
		externalVerdictRouteReport("o/r", 50, "security"),
	})

	w := postExternalVerdictAsReviewer(srv, body)

	if w.Code != http.StatusOK {
		t.Fatalf("array status = %d, want %d; body=%s", w.Code, http.StatusOK, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["ok"] != true || resp["recorded"] != true {
		t.Fatalf("array response = %v, want ok and recorded", resp)
	}
	perspectives, ok := resp["perspectives"].([]any)
	if !ok || len(perspectives) != 2 {
		t.Fatalf("response perspectives = %v, want two entries", resp["perspectives"])
	}
	if posted != 1 {
		t.Fatalf("posted %d reviews, want exactly 1 for the whole array", posted)
	}
}

// The normal fan-out case on a hive whose single-perspective turns have
// already run: the array carries one perspective already recorded and one new
// one. The route records and posts the new one, skips the recorded one, and
// names both sets in the response.
func TestExternalReviewVerdictMixedArrayReportsRecordedAndSkipped(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	seed := externalVerdictRouteBody(t, "o/r", 54, externalVerdictRouteReport("o/r", 54, "correctness"))
	if w := postExternalVerdictAsReviewer(srv, seed); w.Code != http.StatusOK {
		t.Fatalf("seed status = %d, want %d; body=%s", w.Code, http.StatusOK, w.Body.String())
	}

	body := externalVerdictRouteBody(t, "o/r", 54, []any{
		externalVerdictRouteReport("o/r", 54, "correctness"),
		externalVerdictRouteReport("o/r", 54, "security"),
	})
	w := postExternalVerdictAsReviewer(srv, body)

	if w.Code != http.StatusOK {
		t.Fatalf("mixed array status = %d, want %d; body=%s", w.Code, http.StatusOK, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["ok"] != true || resp["recorded"] != true || resp["comment_posted"] != true {
		t.Fatalf("mixed array response = %v, want ok, recorded and a comment", resp)
	}
	perspectives, ok := resp["perspectives"].([]any)
	if !ok || len(perspectives) != 1 || perspectives[0] != "security" {
		t.Fatalf("perspectives = %v, want [security]", resp["perspectives"])
	}
	skipped, ok := resp["skipped"].([]any)
	if !ok || len(skipped) != 1 || skipped[0] != "correctness" {
		t.Fatalf("skipped = %v, want [correctness]", resp["skipped"])
	}
	if posted != 2 {
		t.Fatalf("posted %d reviews, want 2 (the seed and the new perspective only)", posted)
	}
}

// An array whose perspectives are all recorded is still a duplicate refusal:
// nothing is posted and nothing is recorded.
func TestExternalReviewVerdictAllRecordedArrayRefused(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	for _, perspective := range []string{"correctness", "security"} {
		seed := externalVerdictRouteBody(t, "o/r", 55, externalVerdictRouteReport("o/r", 55, perspective))
		if w := postExternalVerdictAsReviewer(srv, seed); w.Code != http.StatusOK {
			t.Fatalf("seed %s status = %d, want %d; body=%s", perspective, w.Code, http.StatusOK, w.Body.String())
		}
	}
	body := externalVerdictRouteBody(t, "o/r", 55, []any{
		externalVerdictRouteReport("o/r", 55, "correctness"),
		externalVerdictRouteReport("o/r", 55, "security"),
	})
	w := postExternalVerdictAsReviewer(srv, body)

	if w.Code != http.StatusConflict {
		t.Fatalf("all-recorded array status = %d, want %d; body=%s", w.Code, http.StatusConflict, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["status"] != "duplicate" || resp["recorded"] != false || resp["comment_posted"] != false {
		t.Fatalf("all-recorded array response = %v, want duplicate with nothing posted", resp)
	}
	if posted != 2 {
		t.Fatalf("posted %d reviews, want the two seeding submissions only", posted)
	}
}

// Mixed validity refuses the array: nothing is posted and nothing recorded.
func TestExternalReviewVerdictArrayRefusesMixedValidity(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	body := externalVerdictRouteBody(t, "o/r", 51, []any{
		externalVerdictRouteReport("o/r", 51, "correctness"),
		map[string]any{"not": "a verdict"},
	})

	w := postExternalVerdictAsReviewer(srv, body)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mixed array status = %d, want %d; body=%s", w.Code, http.StatusUnprocessableEntity, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["ok"] != false {
		t.Fatalf("mixed array response = %v, want a refusal", resp)
	}
	if posted != 0 {
		t.Fatalf("mixed array posted %d reviews, want 0", posted)
	}
}

// A repeated perspective in the array is refused before anything is posted.
func TestExternalReviewVerdictArrayRefusesDuplicatePerspective(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	body := externalVerdictRouteBody(t, "o/r", 52, []any{
		externalVerdictRouteReport("o/r", 52, "correctness"),
		externalVerdictRouteReport("o/r", 52, "correctness"),
	})

	w := postExternalVerdictAsReviewer(srv, body)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("duplicate array status = %d, want %d; body=%s", w.Code, http.StatusUnprocessableEntity, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if reason, _ := resp["reason"].(string); !strings.Contains(reason, "appears more than once") {
		t.Fatalf("duplicate refusal reason = %q, want the duplicate named", reason)
	}
	if posted != 0 {
		t.Fatalf("duplicate array posted %d reviews, want 0", posted)
	}
}

// The route installs the configured admission limits on the GitHub client on
// every request, so a limit raised or lowered in the dashboard applies to the
// next verdict without a hive restart. This install is the only place the live
// limits reach the client, so the test asserts the value the config holds: a
// limit of 1 admits one verdict and refuses the second, which the default of
// 30 would not do.
func TestExternalReviewVerdictRouteInstallsLiveAdmissionLimits(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	one := 1
	srv.deps.Config.Review.ExternalVerdicts.ReviewerLimitPerHour = &one

	first := postExternalVerdictAsReviewer(srv, externalVerdictRouteBody(t, "o/r", 56, externalVerdictRouteReport("o/r", 56, "correctness")))
	if first.Code != http.StatusOK {
		t.Fatalf("first status = %d, want %d; body=%s", first.Code, http.StatusOK, first.Body.String())
	}

	second := postExternalVerdictAsReviewer(srv, externalVerdictRouteBody(t, "o/r", 57, externalVerdictRouteReport("o/r", 57, "correctness")))
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want %d; body=%s", second.Code, http.StatusTooManyRequests, second.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, second)
	if reason, _ := resp["reason"].(string); !strings.Contains(reason, "review.external_verdicts.reviewer_limit_per_hour") {
		t.Fatalf("refusal reason = %q, want the configured limit named", reason)
	}
	if posted != 1 {
		t.Fatalf("posted %d reviews, want only the admitted one", posted)
	}
}

// The single-object path is unchanged: one perspective field, no perspective
// set, and one review.
func TestExternalReviewVerdictSingleObjectPathUnchanged(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	body := externalVerdictRouteBody(t, "o/r", 53, externalVerdictRouteReport("o/r", 53, "correctness"))

	w := postExternalVerdictAsReviewer(srv, body)

	if w.Code != http.StatusOK {
		t.Fatalf("single status = %d, want %d; body=%s", w.Code, http.StatusOK, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["ok"] != true || resp["perspective"] != "correctness" {
		t.Fatalf("single response = %v, want ok with perspective correctness", resp)
	}
	if _, present := resp["perspectives"]; present {
		t.Fatalf("single response carries a perspectives set: %v", resp)
	}
	if posted != 1 {
		t.Fatalf("posted %d reviews, want 1", posted)
	}
}

// staleHolderVerdictBody builds a verdict request naming the farm worker
// instance that claimed the review lane item, so the route can check the
// claim before recording.
func staleHolderVerdictBody(t *testing.T, instance, perspective string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"repo":     "o/r",
		"number":   50,
		"head_sha": externalVerdictRouteHead,
		"body":     "Reviewed the change.",
		"report":   externalVerdictRouteReport("o/r", 50, perspective),
		"role":     "reviewer",
		"instance": instance,
	})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return string(raw)
}

// TestExternalReviewVerdictRefusedForStaleLaneHolder pins the takeover
// lifecycle of a review claim: a farm worker claims the lane item, dies
// without releasing, its claim lapses with the lane TTL, another worker of
// the SAME login takes the item over with no operator action — and the dead
// worker's LATE verdict is refused as a stale holder instead of racing the
// new holder's turn and double-posting. The new holder's own verdict is
// accepted, and a verdict with no instance keeps today's claim-free
// behaviour.
func TestExternalReviewVerdictRefusedForStaleLaneHolder(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	st := srv.clankerLaneClaims()

	// Worker A of the login claims the item.
	if _, status, _, _ := st.ClaimCapped("reviewer", "o/r", 50, "review_queue", "granted#worker-a", 0); status != "claimed" {
		t.Fatalf("worker A claim = %q, want claimed", status)
	}

	// A dies without releasing. Its claim lapses with the lane TTL; the
	// clock moves past it, and worker B of the same login takes the item
	// over the moment it lapses — no operator action, no manual cleanup.
	future := time.Now().Add(clankerLaneClaimTTL + time.Minute)
	previous := st.now
	st.now = func() time.Time { return future }
	if _, status, _, _ := st.ClaimCapped("reviewer", "o/r", 50, "review_queue", "granted#worker-b", 0); status != "claimed" {
		t.Fatalf("takeover after the lane TTL = %q, want claimed", status)
	}
	// Back to the present: B's claim (taken under the moved clock) is live.
	st.now = previous

	// A's late verdict is refused as a stale holder, before anything is
	// posted or recorded.
	w := postExternalVerdictAsReviewer(srv, staleHolderVerdictBody(t, "worker-a", "correctness"))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "stale holder") {
		t.Fatalf("stale holder verdict = %d %s, want 409 naming the stale holder", w.Code, w.Body.String())
	}
	// The refusal carries the documented {ok, status, reason} shape, so a
	// client reading `.reason` sees why its verdict was refused.
	var refusal struct {
		OK     bool   `json:"ok"`
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil || refusal.OK || refusal.Status != "stale_holder" || !strings.Contains(refusal.Reason, "stale holder") {
		t.Fatalf("stale holder refusal body = %s (err %v), want ok:false status:stale_holder with the reason", w.Body.String(), err)
	}
	if posted != 0 {
		t.Fatalf("a stale holder's verdict posted %d reviews, want 0", posted)
	}

	// The live holder's verdict goes through.
	w = postExternalVerdictAsReviewer(srv, staleHolderVerdictBody(t, "worker-b", "correctness"))
	if w.Code != http.StatusOK {
		t.Fatalf("live holder verdict = %d %s, want 200", w.Code, w.Body.String())
	}
	if posted != 1 {
		t.Fatalf("posted %d reviews, want the live holder's 1", posted)
	}

	// A verdict with no instance keeps today's claim-free behaviour: it is
	// not refused by the claim check (a new perspective at the same head is
	// simply recorded).
	w = postExternalVerdictAsReviewer(srv, staleHolderVerdictBody(t, "", "security"))
	if w.Code != http.StatusOK {
		t.Fatalf("claim-free verdict = %d %s, want 200", w.Code, w.Body.String())
	}

	// A live claim held by ANOTHER login does not refuse the verdict: the
	// lane claim serializes a login's own workers, and a reviewer that holds
	// a claim must not be able to suppress a different worker's verdict.
	if status, _ := st.Release("reviewer", "o/r", 50, "granted#worker-b"); status != "released" {
		t.Fatalf("release = %q, want released", status)
	}
	if _, status, _, _ := st.ClaimCapped("reviewer", "o/r", 50, "review_queue", "another-login#worker-z", 0); status != "claimed" {
		t.Fatalf("other login's claim = %q, want claimed", status)
	}
	w = postExternalVerdictAsReviewer(srv, staleHolderVerdictBody(t, "worker-a", "intent-alignment"))
	if w.Code != http.StatusOK {
		t.Fatalf("verdict against another login's claim = %d %s, want 200", w.Code, w.Body.String())
	}

	// A caller the verdict grant does not admit learns nothing about the
	// claim: the stale-holder check runs only after the grant, so the
	// refusal is the grant's own and names no holder.
	srv.userSessions["session-2"] = &userSession{
		Username:        "stranger",
		ExpiresAt:       time.Now().Add(time.Hour),
		GitHubLogin:     "stranger",
		GitHubLinkSetAt: time.Now(),
	}
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/review-verdict", strings.NewReader(staleHolderVerdictBody(t, "worker-a", "style")))
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "session-2"})
	w2 := httptest.NewRecorder()
	srv.handleContributeReviewVerdict(w2, req)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("ungranted caller = %d %s, want 403", w2.Code, w2.Body.String())
	}
	if strings.Contains(w2.Body.String(), "another-login") || strings.Contains(w2.Body.String(), "stale holder") {
		t.Fatalf("ungranted caller's refusal discloses the claim: %s", w2.Body.String())
	}
}
