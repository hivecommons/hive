package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25950, measured on a live hive: the reviewer lane offered
// every head with no complete verdict whatever its stage or CI state. Seven
// reviewer instances held claims on PRs already returned to their author
// (072), and a red head was reviewed in full only for the verdict route to
// refuse it as red_ci, record nothing and leave it to be offered again on the
// next poll.
//
// The lane now lists, counts and claims by ONE predicate
// (reviewerLaneAdmission). The tests below pin it on all three surfaces.

const (
	admissionReviewer = "rev"
	// The PR numbers the admission test server serves, named for what each
	// one is.
	admissionPRGreen050       = 1
	admissionPRRedCI          = 2
	admissionPRReturned072    = 3
	admissionPRFixing070      = 4
	admissionPRDecision085    = 5
	admissionPRPendingNoStage = 6
	admissionPROwn            = 7
	admissionPROtherRepo      = 8
)

// reviewerLaneAdmissionTestServer serves eight unreviewed heads to a reviewer
// whose verdict grant covers myorg/repo1 only:
//
//	#1 green, stage 050 review-pending        -> offered
//	#2 a gating check failed                  -> withheld review_red_ci
//	#3 green, stage 072 returned              -> withheld review_stage
//	#4 green, stage 070 fixing                -> withheld review_stage
//	#5 green, stage 085 needs-decision        -> withheld review_stage
//	#6 CI still running, no stage yet         -> offered
//	#7 authored by the reviewer itself        -> withheld review_own_pr
//	#8 in myorg/repo2, outside the grant      -> withheld review_not_granted
func reviewerLaneAdmissionTestServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("HIVE_CONTRIBUTORS_DIR", t.TempDir())
	verdictsPath := filepath.Join(t.TempDir(), "review-verdicts.json")
	if err := review.WriteArtifact(verdictsPath, review.Artifact{}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	s := reviewQueueTestServer(t, verdictsPath)
	opened := time.Now().Add(-3 * time.Hour)
	green := func(repo string, number int, title, author string) ghpkg.PullRequest {
		return ghpkg.PullRequest{Repo: repo, Number: number, Title: title, Author: author,
			HeadSHA: "h" + string(rune('0'+number)), CIStatus: "success", CreatedAt: opened}
	}
	red := green("repo1", admissionPRRedCI, "red head", "alice")
	red.CIStatus = "failure"
	red.FailingChecks = []string{"unit"}
	red.Protection = &ghpkg.ProtectionFacts{RequiredChecksKnown: true}
	pending := green("repo1", admissionPRPendingNoStage, "CI still running", "alice")
	pending.CIStatus = "pending"
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		GeneratedAt: opened,
		PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{
			green("repo1", admissionPRGreen050, "green at 050", "alice"),
			red,
			green("repo1", admissionPRReturned072, "returned to its author", "alice"),
			green("repo1", admissionPRFixing070, "being fixed", "alice"),
			green("repo1", admissionPRDecision085, "parked on a decision", "alice"),
			pending,
			green("repo1", admissionPROwn, "the reviewer's own PR", admissionReviewer),
			green("repo2", admissionPROtherRepo, "another repository", "alice"),
		}},
	}}

	store := stagelabels.NewStore("", nil)
	for number, stage := range map[int]stagelabels.Stage{
		admissionPRGreen050:    stagelabels.ReviewPending,
		admissionPRReturned072: stagelabels.ReturnedToContributor,
		admissionPRFixing070:   stagelabels.Fixing,
		admissionPRDecision085: stagelabels.NeedsDecision,
	} {
		store.Observe(stagelabels.Key("myorg/repo1", number), stage, "test")
	}
	s.stageStore = store

	forge := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(forge.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(forge.URL, "myorg", []string{"repo1", "repo2"},
		slog.New(slog.NewTextHandler(io.Discard, nil)))

	cfg := s.deps.Config
	cfg.Agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	cfg.Hub.ClankerAgentRoles = []string{"reviewer"}
	cfg.Hub.ClankerAgentGrants = []config.ClankerAgentGrant{{Login: admissionReviewer, Role: "reviewer"}}
	cfg.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{{
			Login: admissionReviewer, Role: "reviewer", Repos: []string{"myorg/repo1"},
		}},
	}
	writeContributorProfileForTest(t, &ContributorProfile{
		GitHubUsername: admissionReviewer, ContributorID: "c-rev", TrustTier: "trusted",
	})
	return s
}

func admissionRoleWork(t *testing.T, s *Server) clankerRoleWorkResponse {
	t.Helper()
	rec := roleWorkGet(t, s, "/api/contribute/role-work?role=reviewer", admissionReviewer)
	if rec.Code != http.StatusOK {
		t.Fatalf("reviewer lane = %d: %s", rec.Code, rec.Body.String())
	}
	var resp clankerRoleWorkResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

// admissionWantWithheld is the reason each withheld head must carry.
var admissionWantWithheld = map[int]string{
	admissionPRRedCI:       withheldReasonReviewRedCI,
	admissionPRReturned072: withheldReasonReviewStage,
	admissionPRFixing070:   withheldReasonReviewStage,
	admissionPRDecision085: withheldReasonReviewStage,
	admissionPROwn:         withheldReasonReviewOwnPR,
	admissionPROtherRepo:   withheldReasonReviewNotGranted,
}

func TestReviewerLaneListsOnlyHeadsAVerdictCanBeRecordedFor(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	resp := admissionRoleWork(t, s)

	offered := map[int]bool{}
	for _, item := range resp.Items {
		offered[item.Number] = true
	}
	// The green head at 050 and the head whose CI is merely pending are the
	// only reviewable ones: the verdict route admits a pending head, so the
	// lane must not withhold it.
	for _, n := range []int{admissionPRGreen050, admissionPRPendingNoStage} {
		if !offered[n] {
			t.Errorf("reviewable head #%d was not offered: items=%+v withheld=%+v", n, resp.Items, resp.Withheld)
		}
	}
	for n := range admissionWantWithheld {
		if offered[n] {
			t.Errorf("head #%d was offered, want it withheld", n)
		}
	}

	// offerable_total is the listed items, never the queue.
	if resp.OfferableTotal != len(resp.Items) || resp.OfferableTotal != 2 {
		t.Errorf("offerable_total = %d with %d items, want both 2", resp.OfferableTotal, len(resp.Items))
	}
	wantLane := len(admissionWantWithheld) + 2
	if resp.LaneTotal != wantLane || resp.Total != wantLane || resp.LaneTotal != len(resp.Items)+len(resp.Withheld) {
		t.Errorf("lane_total/total = %d/%d with %d items + %d withheld, want %d",
			resp.LaneTotal, resp.Total, len(resp.Items), len(resp.Withheld), wantLane)
	}

	withheld := map[int]clankerRoleWorkWithheld{}
	for _, row := range resp.Withheld {
		withheld[row.Number] = row
	}
	for n, want := range admissionWantWithheld {
		row, ok := withheld[n]
		if !ok {
			t.Errorf("head #%d is in neither items nor withheld", n)
			continue
		}
		if row.Reason != want {
			t.Errorf("withheld #%d reason = %q, want %q", n, row.Reason, want)
		}
		if row.Short == "" || row.Detail == "" || row.Filtered != filterExcluded {
			t.Errorf("withheld #%d is not explainable: %+v", n, row)
		}
		if row.Short == row.Reason || row.Detail == row.Reason {
			t.Errorf("withheld #%d carries the raw code as prose: %+v", n, row)
		}
	}
	// A stage withhold names the stage the PR is in.
	if got, want := withheld[admissionPRReturned072].Short, "at "+stagelabels.ReturnedToContributor.String(); got != want {
		t.Errorf("072 short phrase = %q, want %q", got, want)
	}
}

func TestClaimInReviewQueueLaneRefusesWithheldHeads(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	repoOf := func(n int) string {
		if n == admissionPROtherRepo {
			return "myorg/repo2"
		}
		return "myorg/repo1"
	}
	for n, want := range admissionWantWithheld {
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
			map[string]any{"role": "reviewer", "repo": repoOf(n), "number": n})
		if rec.Code != http.StatusConflict {
			t.Errorf("claim of withheld head #%d = %d, want 409: %s", n, rec.Code, rec.Body.String())
			continue
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if out["status"] != "not_in_lane" || out["ok"] != false {
			t.Errorf("claim of #%d = %+v, want not_in_lane", n, out)
		}
		if out["withheld_reason"] != want {
			t.Errorf("claim of #%d withheld_reason = %v, want %q", n, out["withheld_reason"], want)
		}
		if out["reason"] != "item is withheld from the reviewer lane: "+withheldReasonLabel(want) {
			t.Errorf("claim of #%d reason = %v", n, out["reason"])
		}
	}
	// Nothing was handed out behind the listing's back.
	if claims := s.clankerLaneClaims(); claims != nil {
		for n := range admissionWantWithheld {
			if _, held := claims.liveClaim("reviewer", repoOf(n), n); held {
				t.Errorf("withheld head #%d holds a live claim", n)
			}
		}
	}

	// The two offered heads are claimable, so listing and claiming agree in
	// both directions.
	for _, n := range []int{admissionPRGreen050, admissionPRPendingNoStage} {
		rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
			map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": n, "instance": "w" + string(rune('0'+n))})
		if rec.Code != http.StatusOK {
			t.Errorf("claim of offered head #%d = %d, want 200: %s", n, rec.Code, rec.Body.String())
		}
	}

	// An item that is not in the queue at all carries no withheld reason: the
	// plain not_in_lane answer is unchanged.
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": 999})
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rec.Code != http.StatusConflict || out["status"] != "not_in_lane" {
		t.Fatalf("claim of an absent item = %d %+v, want 409 not_in_lane", rec.Code, out)
	}
	if _, has := out["withheld_reason"]; has || out["reason"] != "item is not in the reviewer lane" {
		t.Errorf("claim of an absent item = %+v, want the plain not_in_lane reason", out)
	}
}

// A head the stage engine moves back to review, and a red head that goes
// green, re-enter the lane by themselves: the withhold follows the head's
// state, it is not a tombstone.
func TestReviewerLaneWithholdLiftsWhenTheHeadBecomesReviewable(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	s.stageStore.Observe(stagelabels.Key("myorg/repo1", admissionPRReturned072), stagelabels.ReviewPending, "pushed")
	resp := admissionRoleWork(t, s)
	found := false
	for _, item := range resp.Items {
		found = found || item.Number == admissionPRReturned072
	}
	if !found {
		t.Fatalf("a PR back at 050 is still withheld: items=%+v withheld=%+v", resp.Items, resp.Withheld)
	}
	if resp.OfferableTotal != len(resp.Items) {
		t.Fatalf("offerable_total = %d with %d items", resp.OfferableTotal, len(resp.Items))
	}
}

// The owner exemption the verdict route applies is the lane's too: an owner
// reviewing its own PR is admitted by the route, so the lane offers it.
func TestReviewerLaneOffersAnOwnerItsOwnPR(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	s.deps.Config.Dashboard.AuthorizedUsers = append(s.deps.Config.Dashboard.AuthorizedUsers, admissionReviewer+":owner")
	if !s.isOwnerLogin(admissionReviewer) {
		t.Fatal("test setup: the reviewer must be a dashboard owner")
	}
	resp := admissionRoleWork(t, s)
	for _, item := range resp.Items {
		if item.Number == admissionPROwn {
			return
		}
	}
	t.Fatalf("an owner's own PR was withheld: withheld=%+v", resp.Withheld)
}

// reviewerLaneAdmission's own ladder, without a server.
func TestReviewerLaneAdmissionLadder(t *testing.T) {
	stage := func(s stagelabels.Stage) *ghpkg.ReviewQueueStage {
		return &ghpkg.ReviewQueueStage{Stage: s.String()}
	}
	refuse := func(status ghpkg.ExternalVerdictStatus) reviewerLaneVerdictRefusalFunc {
		return func(ghpkg.ReviewQueueEntry) (ghpkg.ExternalVerdictStatus, bool) { return status, status != "" }
	}
	redEntry := ghpkg.ReviewQueueEntry{ReviewState: ghpkg.ReviewQueueStateReworkRequired}
	cases := []struct {
		name    string
		entry   ghpkg.ReviewQueueEntry
		refusal reviewerLaneVerdictRefusalFunc
		want    string
	}{
		{name: "unreviewed, admitted", entry: ghpkg.ReviewQueueEntry{}, refusal: refuse("")},
		{name: "incomplete aggregate, admitted", entry: ghpkg.ReviewQueueEntry{Reviewed: true, ReviewIncomplete: true}, refusal: refuse("")},
		{name: "settled", entry: ghpkg.ReviewQueueEntry{Reviewed: true}, refusal: refuse(""), want: withheldReasonReviewSettled},
		// A settled head says so even when it is also out of stage and red:
		// the existing reason keeps its meaning.
		{name: "settled outranks stage", entry: ghpkg.ReviewQueueEntry{Reviewed: true, Stage: stage(stagelabels.Fixing)}, refusal: refuse(ghpkg.ExternalVerdictRefusedRedCI), want: withheldReasonReviewSettled},
		{name: "stage outranks a refusal", entry: ghpkg.ReviewQueueEntry{Stage: stage(stagelabels.ReturnedToContributor)}, refusal: refuse(ghpkg.ExternalVerdictRefusedRedCI), want: withheldReasonReviewStage},
		{name: "050 with a refusal", entry: ghpkg.ReviewQueueEntry{Stage: stage(stagelabels.ReviewPending)}, refusal: refuse(ghpkg.ExternalVerdictRefusedAuthor), want: withheldReasonReviewOwnPR},
		{name: "red_ci", entry: redEntry, refusal: refuse(ghpkg.ExternalVerdictRefusedRedCI), want: withheldReasonReviewRedCI},
		{name: "unauthorized", entry: ghpkg.ReviewQueueEntry{}, refusal: refuse(ghpkg.ExternalVerdictRefusedUnauthorized), want: withheldReasonReviewNotGranted},
		// A head-bound refusal the table does not name is still withheld,
		// under the route's own status.
		{name: "unnamed refusal", entry: ghpkg.ReviewQueueEntry{}, refusal: refuse(ghpkg.ExternalVerdictRefusedStaleHead), want: string(ghpkg.ExternalVerdictRefusedStaleHead)},
		// No verdict route to ask (no forge client): only the queue's own
		// red-head fact withholds.
		{name: "no route, green", entry: ghpkg.ReviewQueueEntry{}},
		{name: "no route, red", entry: redEntry, want: withheldReasonReviewRedCI},
	}
	for _, tc := range cases {
		got, withheld := reviewerLaneAdmission(tc.entry, tc.refusal)
		if got != tc.want || withheld != (tc.want != "") {
			t.Errorf("%s: admission = %q withheld=%v, want %q", tc.name, got, withheld, tc.want)
		}
	}
	// rate_limited depends on the clock, not on the head: it must never be a
	// reason the lane withholds a head for.
	if _, mapped := reviewerLaneVerdictRefusalReasons[ghpkg.ExternalVerdictRefusedRateLimit]; mapped {
		t.Error("rate_limited is time-dependent and must not be a lane withhold")
	}
	// A server with no forge client has no verdict route to mirror.
	if (&Server{deps: &Dependencies{}}).reviewerLaneVerdictRefusal(admissionReviewer) != nil {
		t.Error("a hive with no forge client must not withhold on the verdict route's behalf")
	}
	var nilServer *Server
	if nilServer.reviewerLaneVerdictRefusal(admissionReviewer) != nil {
		t.Error("a nil server must not withhold on the verdict route's behalf")
	}
}

// A head withheld because a swarm review of it is in flight names that reason
// on the claim too, like every other withheld head.
func TestClaimOfHeadWithPendingDispatchNamesInFlight(t *testing.T) {
	seedReviewerLanePendingDispatch(t, admissionPRGreen050, "h1")
	s := reviewerLaneAdmissionTestServer(t)
	rec := roleWorkPost(t, s, "/api/contribute/role-work/claim", admissionReviewer,
		map[string]any{"role": "reviewer", "repo": "myorg/repo1", "number": admissionPRGreen050})
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if rec.Code != http.StatusConflict || out["status"] != "not_in_lane" || out["withheld_reason"] != withheldReasonInFlight {
		t.Fatalf("claim of a head under review = %d %+v, want 409 not_in_lane withheld_reason %q", rec.Code, out, withheldReasonInFlight)
	}
}
