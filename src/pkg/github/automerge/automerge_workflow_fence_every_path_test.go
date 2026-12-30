package automerge

// The workflow-file fence on every merge path (hivecommons/hive#28409). The
// invariant: a head that edits a workflow or action file merges on no path
// until an owner approved that exact head, whoever wrote it. Each refusal
// asserts that nothing merged, not only the reason.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const fencedWorkflowFile = ".github/workflows/links.yml"

// workflowFenceOn is the shipped policy: every workflow and action edit is
// fenced and an owner's approval releases it. The contributor lane itself is
// off, which must not switch the fence off.
func workflowFenceOn() ContributorLanePolicy {
	return ContributorLanePolicy{OwnerApprovalReleasesWorkflowFence: true, WorkflowFenceScope: config.ContributorLaneWorkflowFenceScopeAll}
}

type workflowFenceCase struct {
	name       string
	file       string
	reviews    []map[string]any
	wantReason string
}

func workflowFenceCases() []workflowFenceCase {
	return []workflowFenceCase{
		{name: "nobody approved", file: fencedWorkflowFile, wantReason: contributorLaneReasonWorkflowPath},
		{name: "action file", file: ".github/actions/setup/action.yml", wantReason: contributorLaneReasonWorkflowPath},
		{name: "approved on an older head", file: fencedWorkflowFile, reviews: []map[string]any{decisionApprovedReview("bob", "sha6")}, wantReason: contributorLaneReasonWorkflowPath},
		{name: "approved by someone who is no owner", file: fencedWorkflowFile, reviews: []map[string]any{decisionApprovedReview("passerby", "sha7")}, wantReason: contributorLaneReasonWorkflowPath},
		{name: "an owner approved this head", file: fencedWorkflowFile, reviews: []map[string]any{decisionApprovedReview("bob", "sha7")}},
		{name: "no workflow file", file: "src/a.go"},
	}
}

// newWorkflowFenceFront serves what only the fence reads and proxies the rest
// to a lane's own fixture: the head as an ordinary one-parent commit (so no
// approval is carried over a base merge) and the audit comment it posts.
func newWorkflowFenceFront(t *testing.T, backend string) *httptest.Server {
	t.Helper()
	target, err := url.Parse(backend)
	if err != nil {
		t.Fatalf("parse backend url: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widget/commits/sha7":
			json.NewEncoder(w).Encode(map[string]any{"sha": "sha7", "parents": []map[string]string{{"sha": "sha6"}}, "commit": map[string]any{"committer": map[string]string{"date": "2026-10-01T00:00:00Z"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widget/issues/7/comments":
			json.NewEncoder(w).Encode(map[string]any{"id": 9})
		default:
			proxy.ServeHTTP(w, r)
		}
	}))
}

func TestTrustedAuthorSweepWaitsForWorkflowApproval(t *testing.T) {
	for _, tc := range workflowFenceCases() {
		t.Run(tc.name, func(t *testing.T) {
			fx := trustedSweepFixture{}
			api := newTrustedSweepAPI(t, &fx)
			defer api.Close()
			inner := newDecisionFront(t, api.URL, &decisionFront{files: []string{tc.file}, reviews: tc.reviews})
			defer inner.Close()
			srv := newWorkflowFenceFront(t, inner.URL)
			defer srv.Close()
			engine, policy := newDecisionTrustedEngine(srv.URL, nil)
			engine.contributorLanePolicy = workflowFenceOn
			_, reason, err := engine.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
			assertWorkflowFence(t, tc, reason, err, fx.merges)
		})
	}
}

// A trusted author who is an owner cannot review their own pull request on
// GitHub: the approval recorded for the head from the dashboard counts.
func TestTrustedAuthorSweepTakesTheDashboardApprovalOfAWorkflowChange(t *testing.T) {
	for head, wantMerges := range map[string]int{"sha7": 1, "sha6": 0} {
		fx := trustedSweepFixture{issueComments: []map[string]any{dashboardApproveComment(5, "bob", head, "")}}
		api := newTrustedSweepAPI(t, &fx)
		inner := newDecisionFront(t, api.URL, &decisionFront{files: []string{fencedWorkflowFile}})
		srv := newWorkflowFenceFront(t, inner.URL)
		engine, policy := newDecisionTrustedEngine(srv.URL, nil)
		engine.contributorLanePolicy = workflowFenceOn
		_, reason, err := engine.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
		srv.Close()
		inner.Close()
		api.Close()
		if err != nil || fx.merges != wantMerges {
			t.Fatalf("approval on %s: reason = %q, err = %v, merges = %d, want %d", head, reason, err, fx.merges, wantMerges)
		}
	}
}

func TestSelfAuthoredSweepWaitsForWorkflowApproval(t *testing.T) {
	for _, tc := range workflowFenceCases() {
		t.Run(tc.name, func(t *testing.T) {
			merges := 0
			api := newSelfSweepGuardAPI(t, selfSweepFixture{files: []string{tc.file}, reviews: tc.reviews, mergeApplied: true, mergeCalls: &merges})
			defer api.Close()
			srv := newWorkflowFenceFront(t, api.URL)
			defer srv.Close()
			c := newAutoMergeSweepClient(srv.URL)
			c.stageStore = stagelabels.NewStore("", nil)
			c.contributorLanePolicy = workflowFenceOn
			_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
			assertWorkflowFence(t, tc, reason, err, merges)
		})
	}
}

// A branch promotion is no exception.
func TestPromotionLaneWaitsForWorkflowApproval(t *testing.T) {
	fx := &promotionSweepFixture{number: 31, head: "tip31", tips: []string{"tip31"}, trees: map[string]string{"tip31": "tree31"}, files: promotionWorkflowChange(), labels: []string{"release/ready"}}
	api := newPromotionSweepAPI(t, fx)
	defer api.Close()
	c, _ := newPromotionEngine(t, api.URL, promotionEngineOpts{rules: promotionLaneRules()})
	c.contributorLanePolicy = workflowFenceOn
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 31, true)
	if err != nil || reason != contributorLaneReasonWorkflowPath || len(fx.merged) != 0 {
		t.Fatalf("reason = %q, err = %v, merged = %v; want the workflow fence and no merge", reason, err, fx.merged)
	}
}

// hivecommons.github.io#652: the relay merged a workflow change the hive had
// just asked an owner to approve.
func TestRelayMergeRefusalWaitsForWorkflowApproval(t *testing.T) {
	for _, author := range []string{testHiveAppBotLogin, relayPersonGateTrustedLogin} {
		for _, tc := range workflowFenceCases() {
			t.Run(author+"/"+tc.name, func(t *testing.T) {
				fx := validContributorFixture()
				fx.author, fx.reviews = author, tc.reviews
				fx.files = []map[string]any{{"filename": tc.file, "status": "modified", "additions": 1}}
				engine, _ := relayGateEngine(t, &fx, workflowFenceOn(), Options{
					MergerAuthorizer:    func(login string) bool { return login == "bob" },
					TrustedAuthorPolicy: func() TrustedAuthorPolicy { return TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"} },
					TrustedAuthorizer: func(login, requireRole string) TrustedAuthorDecision {
						return TrustedAuthorDecision{Allowed: login == relayPersonGateTrustedLogin && requireRole == "merger", Role: "owner"}
					},
				})
				refusal, err := engine.RelayMergeRefusal(context.Background(), "widget", 7, "sha7")
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if tc.wantReason == "" {
					if refusal != "" {
						t.Fatalf("refusal = %q, want none", refusal)
					}
					return
				}
				if want := RelayMergeRefusalPrefix + " for @" + author + "'s PR: " + tc.wantReason + " ("; !strings.HasPrefix(refusal, want) || !strings.Contains(refusal, "an owner must approve this exact head") {
					t.Fatalf("refusal = %q, want prefix %q and the owner's approval named", refusal, want)
				}
			})
		}
	}
}

func TestRelayMergeRefusalWorkflowFenceFailsClosed(t *testing.T) {
	fx := validContributorFixture()
	fx.author, fx.filesStatus = testHiveAppBotLogin, http.StatusInternalServerError
	engine, _ := relayGateEngine(t, &fx, workflowFenceOn(), Options{})
	refusal, err := engine.RelayMergeRefusal(context.Background(), "widget", 7, "sha7")
	if err == nil || refusal != "" || !strings.Contains(err.Error(), "workflow-file fence could not be read") {
		t.Fatalf("refusal = %q, err = %v; want a fail-closed error", refusal, err)
	}
}

// The queued lane merges only the exact head a trusted merger queued, which
// is that owner's approval of the head: it asks for no second one.
func TestQueuedSweepMergesAWorkflowChangeAnOwnerQueued(t *testing.T) {
	for _, tc := range []struct {
		queuedBy   string
		wantMerges int
	}{{"bob", 1}, {"passerby", 0}} {
		var merged []int
		api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
			number: 7, author: "alice", queuedBy: tc.queuedBy, label: true, mergeableState: "clean",
			statusState: "success", checkStatus: "completed", checkConclusion: "success",
		}}, &merged)
		srv := newHumanPathFront(t, api.URL, &humanPathFront{files: []string{fencedWorkflowFile}})
		c := newAutoMergeSweepClient(srv.URL)
		c.contributorLanePolicy = workflowFenceOn
		_, reason, err := c.trySweepQueuedPR(context.Background(), "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel)
		srv.Close()
		api.Close()
		if err != nil || len(merged) != tc.wantMerges {
			t.Fatalf("queued by %s: reason = %q, err = %v, merged = %v, want %d", tc.queuedBy, reason, err, merged, tc.wantMerges)
		}
	}
}

func TestSelfSatisfyPassLeavesAnUnapprovedWorkflowChangeToAnOwner(t *testing.T) {
	for file, want := range map[string]int{fencedWorkflowFile: 0, "docs/a.md": 1} {
		engine, transport, _, _ := newSelfSatisfyEngine(t, []selfSatisfyPRSpec{{
			Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean", Files: []string{file},
		}}, SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3})
		// Release off: no approval is read, so the fixture serves none.
		engine.contributorLanePolicy = func() ContributorLanePolicy { return ContributorLanePolicy{} }
		result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
		if err != nil || result.Applied != want || len(transport.calls) != want {
			t.Fatalf("%s: applied = %d, label writes = %d, err = %v; want %d", file, result.Applied, len(transport.calls), err, want)
		}
	}
}

func TestTrainPRMemberWithAnUnapprovedWorkflowChangeLeavesTheTrain(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	c.contributorLanePolicy = workflowFenceOn
	prev := trainPRLandFiles
	trainPRLandFiles = map[string][]string{"10": {"src/a.go"}, "11": {fencedWorkflowFile}}
	t.Cleanup(func() { trainPRLandFiles = prev })
	plan, _ := trainPRPlanFixture(10, 11)
	trainPRSeedMembers(fake, 10, 11)
	for number, want := range map[int]string{10: "", 11: contributorLaneReasonWorkflowPath} {
		ok, reason, err := c.trainPRMemberEligible(context.Background(), plan, trainPRMemberRef{PR: number, Head: trainPRSHA(number)})
		if err != nil || reason != want || ok != (want == "") {
			t.Fatalf("#%d: ok = %v, reason = %q, err = %v; want reason %q", number, ok, reason, err, want)
		}
	}
}

// A repository that scoped the fence to its human-merge paths keeps merging
// its other workflow edits on every path.
func TestWorkflowFenceGateKeepsTheScopeSetting(t *testing.T) {
	merges := 0
	api := newSelfSweepGuardAPI(t, selfSweepFixture{files: []string{".github/workflows/lint.yml"}, mergeApplied: true, mergeCalls: &merges})
	defer api.Close()
	c := newAutoMergeSweepClient(api.URL)
	c.contributorLanePolicy = func() ContributorLanePolicy {
		return ContributorLanePolicy{OwnerApprovalReleasesWorkflowFence: true, WorkflowFenceScope: config.ContributorLaneWorkflowFenceScopeHumanMergePaths}
	}
	c.stageStore = stagelabels.NewStore("", nil)
	c.SetHumanMergePaths(humanPathsFor("acme/widget", testReleaseWorkflow))
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 7, true)
	if err != nil || reason != "" || merges != 1 {
		t.Fatalf("reason = %q, err = %v, merges = %d; want an unlisted workflow merged", reason, err, merges)
	}
}

// Whichever lane stopped at the fence, the pull request asks a person, and an
// entry the hive already made in GitHub's merge queue is taken back.
func TestWorkflowFenceAsksAPersonOnEveryLane(t *testing.T) {
	for _, lane := range []string{stageLaneSelf, stageLaneTrusted, stageLaneContributor} {
		if got := classifyStage(stageObservation{Lane: lane, Reason: contributorLaneReasonWorkflowPath, HeadSHA: "sha7"}); got.Stage != stagelabels.NeedsDecision || !got.Human {
			t.Fatalf("%s: verdict = %+v, want a person's decision", lane, got)
		}
	}
	if !nativeQueueWithdrawReason(contributorLaneReasonWorkflowPath) {
		t.Fatal("a queue entry survives a workflow change no owner approved")
	}
}

func assertWorkflowFence(t *testing.T, tc workflowFenceCase, reason string, err error, merges int) {
	t.Helper()
	wantMerges := 1
	if tc.wantReason != "" {
		wantMerges = 0
	}
	if err != nil || reason != tc.wantReason || merges != wantMerges {
		t.Fatalf("reason = %q, err = %v, merges = %d; want %q and %d merges", reason, err, merges, tc.wantReason, wantMerges)
	}
}
