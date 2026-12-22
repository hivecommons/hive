package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// A reviewer farm runs many workers behind one GitHub login. The verdict
// route sizes that login's hourly budget from the reviewer runners its
// hub.clanker_agent_grants entry permits, so the fleet is not held to the
// throughput of one worker (hivecommons/hive#25951).

// externalVerdictFleetRunners is the reviewer fleet the grant permits here.
const externalVerdictFleetRunners = 3

// externalVerdictFullReview is one complete review of repo#number: one report
// per built-in perspective.
func externalVerdictFullReview(repo string, number int) []any {
	reports := make([]any, 0, len(review.DefaultPerspectives))
	for _, perspective := range review.DefaultPerspectives {
		reports = append(reports, externalVerdictRouteReport(repo, number, string(perspective)))
	}
	return reports
}

// newExternalVerdictFleetServer is the route server with the base reviewer
// limit set to exactly ONE full review and one full review an hour per
// granted runner, so the arithmetic of the derived budget is visible: an
// ungranted login gets one review, a login granted N runners gets N.
func newExternalVerdictFleetServer(t *testing.T, posted *int, maxRunners int, granted bool) *Server {
	t.Helper()
	srv := newExternalVerdictRouteServer(t, posted)
	oneReview := len(review.DefaultPerspectives)
	onePerRunner := 1
	srv.deps.Config.Review.ExternalVerdicts.ReviewerLimitPerHour = &oneReview
	srv.deps.Config.Review.ExternalVerdicts.ReviewsPerRunnerPerHour = &onePerRunner
	if granted {
		srv.deps.Config.Hub.ClankerAgentRoles = []string{config.ExternalVerdictRoleReviewer}
		srv.deps.Config.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{
			Login:      "granted",
			Role:       config.ExternalVerdictRoleReviewer,
			MaxRunners: maxRunners,
		}}
	}
	return srv
}

func postExternalVerdictFullReview(t *testing.T, srv *Server, number int) *httptest.ResponseRecorder {
	t.Helper()
	return postExternalVerdictAsReviewer(srv, externalVerdictRouteBody(t, "o/r", number, externalVerdictFullReview("o/r", number)))
}

// assertExternalVerdictRateLimited checks the refusal a worker redelivers on:
// 429, status rate_limited, and the same whole seconds in the Retry-After
// header and the retry_after_s field, inside the limiter's one-hour window.
func assertExternalVerdictRateLimited(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d; body=%s", w.Code, http.StatusTooManyRequests, w.Body.String())
	}
	resp := decodeExternalVerdictResponse(t, w)
	if resp["ok"] != false || resp["status"] != "rate_limited" {
		t.Fatalf("response = %v, want ok:false status:rate_limited", resp)
	}
	header := w.Header().Get("Retry-After")
	secs, err := strconv.Atoi(header)
	if err != nil {
		t.Fatalf("Retry-After header %q is not whole seconds: %v", header, err)
	}
	if secs < 1 || secs > int(time.Hour/time.Second) {
		t.Fatalf("Retry-After = %d s, want between 1 and one hour", secs)
	}
	field, ok := resp[externalVerdictRetryAfterField].(float64)
	if !ok || int(field) != secs {
		t.Fatalf("%s = %v, want the header's %d", externalVerdictRetryAfterField, resp[externalVerdictRetryAfterField], secs)
	}
}

func TestExternalReviewVerdictGrantedFleetDeliversOneFullReviewPerRunner(t *testing.T) {
	posted := 0
	srv := newExternalVerdictFleetServer(t, &posted, externalVerdictFleetRunners, true)

	for runner := 0; runner < externalVerdictFleetRunners; runner++ {
		w := postExternalVerdictFullReview(t, srv, 600+runner)
		if w.Code != http.StatusOK {
			t.Fatalf("runner %d full review status = %d, want %d; body=%s", runner, w.Code, http.StatusOK, w.Body.String())
		}
		resp := decodeExternalVerdictResponse(t, w)
		perspectives, _ := resp["perspectives"].([]any)
		if len(perspectives) != len(review.DefaultPerspectives) {
			t.Fatalf("runner %d recorded %v, want all %d perspectives", runner, resp["perspectives"], len(review.DefaultPerspectives))
		}
		if w.Header().Get("Retry-After") != "" {
			t.Fatalf("an admitted verdict carried Retry-After %q", w.Header().Get("Retry-After"))
		}
		if _, present := resp[externalVerdictRetryAfterField]; present {
			t.Fatalf("an admitted verdict carried %s: %v", externalVerdictRetryAfterField, resp)
		}
	}
	if posted != externalVerdictFleetRunners {
		t.Fatalf("posted %d reviews, want one per granted runner (%d)", posted, externalVerdictFleetRunners)
	}

	// The fleet budget is still an abuse bound: the review past it is refused
	// with a retry-after, and nothing is posted for it.
	over := postExternalVerdictFullReview(t, srv, 600+externalVerdictFleetRunners)
	assertExternalVerdictRateLimited(t, over)
	reason, _ := decodeExternalVerdictResponse(t, over)["reason"].(string)
	if !strings.Contains(reason, "max_runners") || !strings.Contains(reason, "review.external_verdicts.reviews_per_runner_per_hour") {
		t.Fatalf("refusal reason %q does not name what sizes the budget", reason)
	}
	if posted != externalVerdictFleetRunners {
		t.Fatalf("the over-budget review was posted: %d reviews, want %d", posted, externalVerdictFleetRunners)
	}
}

// A login with a verdict grant but no runner grant, and a login whose runner
// grant sets no cap, are both held to the base limit: one full review here.
func TestExternalReviewVerdictUngrantedLoginKeepsBaseLimit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		granted bool
	}{
		{name: "no runner grant", granted: false},
		{name: "runner grant with no cap", granted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted := 0
			srv := newExternalVerdictFleetServer(t, &posted, 0, tc.granted)
			if w := postExternalVerdictFullReview(t, srv, 700); w.Code != http.StatusOK {
				t.Fatalf("first full review status = %d, want %d; body=%s", w.Code, http.StatusOK, w.Body.String())
			}
			assertExternalVerdictRateLimited(t, postExternalVerdictFullReview(t, srv, 701))
			if posted != 1 {
				t.Fatalf("posted %d reviews, want only the one the base admits", posted)
			}
		})
	}
}

// The grant is read live: raising max_runners admits the review that was just
// refused, without a restart.
func TestExternalReviewVerdictFleetBudgetFollowsLiveGrant(t *testing.T) {
	posted := 0
	srv := newExternalVerdictFleetServer(t, &posted, 1, true)
	if w := postExternalVerdictFullReview(t, srv, 800); w.Code != http.StatusOK {
		t.Fatalf("first full review status = %d; body=%s", w.Code, w.Body.String())
	}
	assertExternalVerdictRateLimited(t, postExternalVerdictFullReview(t, srv, 801))

	srv.deps.Config.Hub.ClankerAgentGrants[0].MaxRunners = 2
	if w := postExternalVerdictFullReview(t, srv, 801); w.Code != http.StatusOK {
		t.Fatalf("redelivery after the grant was raised = %d, want %d; body=%s", w.Code, http.StatusOK, w.Body.String())
	}
}

// The per-PR limit is scaled to the perspectives the hive reviews with: an
// unconfigured hive admits a full perspective set for the first head of a PR
// and for each re-reviewed head up to pr_reviews_per_hour, which the flat
// default of ten could not hold, and still refuses the review past it.
func TestExternalReviewVerdictPRLimitAdmitsFullPerspectiveSets(t *testing.T) {
	posted := 0
	srv := newExternalVerdictRouteServer(t, &posted)
	const number = 900
	// One distinct head per review, so no submission is a duplicate.
	head := func(i int) string {
		return strings.Repeat(strconv.Itoa(i+1), len(externalVerdictRouteHead))
	}
	submit := func(i int, perspectives []review.Perspective) *httptest.ResponseRecorder {
		srv.deps.GHClient.SetReviewedPRReader(externalVerdictFixedPRReader{pr: ghpkgReviewedPR(head(i))})
		reports := make([]any, 0, len(perspectives))
		for _, perspective := range perspectives {
			report := externalVerdictRouteReport("o/r", number, string(perspective))
			report["head_sha"] = head(i)
			reports = append(reports, report)
		}
		body := strings.ReplaceAll(externalVerdictRouteBody(t, "o/r", number, reports), externalVerdictRouteHead, head(i))
		return postExternalVerdictAsReviewer(srv, body)
	}

	if config.DefaultExternalVerdictPRReviewsPerHour*len(review.DefaultPerspectives) <= config.DefaultExternalVerdictPRLimitPerHour {
		t.Fatal("fixture: the scaled per-PR default must exceed the flat base for this test to mean anything")
	}
	for i := 0; i < config.DefaultExternalVerdictPRReviewsPerHour; i++ {
		if w := submit(i, review.DefaultPerspectives); w.Code != http.StatusOK {
			t.Fatalf("full perspective set for head %d status = %d, want %d; body=%s", i, w.Code, http.StatusOK, w.Body.String())
		}
	}
	over := submit(config.DefaultExternalVerdictPRReviewsPerHour, review.DefaultPerspectives[:1])
	assertExternalVerdictRateLimited(t, over)
	if reason, _ := decodeExternalVerdictResponse(t, over)["reason"].(string); !strings.Contains(reason, "external_verdict_pr_limit") {
		t.Fatalf("refusal reason %q does not name the per-PR limit", reason)
	}
}

func ghpkgReviewedPR(head string) ghpkg.ReviewedPR {
	return ghpkg.ReviewedPR{HeadSHA: head, Author: "someone"}
}
