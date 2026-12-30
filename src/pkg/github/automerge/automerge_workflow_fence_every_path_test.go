package automerge

// The workflow-file fence on every merge path (hivecommons/hive#28409). The
// invariant: a head that edits a workflow or action file merges on no path
// until an owner approved that exact head, whoever wrote it. Each refusal
// asserts that nothing merged, not only the reason.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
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
		// #28724: the boundary guard's own rules and the pinned workflow
		// files wait for a person like a workflow edit does.
		{name: "boundary manifest", file: ".github/workflow-boundary.json", wantReason: contributorLaneReasonWorkflowPath},
		{name: "boundary guard script", file: ".github/scripts/workflow-boundary.py", wantReason: contributorLaneReasonWorkflowPath},
		{name: "boundary guard test", file: ".github/scripts/test-workflow-boundary.py", wantReason: contributorLaneReasonWorkflowPath},
		{name: "boundary guard trusted-tree test", file: ".github/scripts/test-workflow-boundary-trusted-tree.py", wantReason: contributorLaneReasonWorkflowPath},
		{name: "pinned workflow transcript", file: "src/pkg/workflowmodel/conformance/testdata/hive-default@1.golden", wantReason: contributorLaneReasonWorkflowPath},
		{name: "pinned hive-default golden", file: "src/pkg/workflowmodel/hivedefault/testdata/hive-default.golden.json", wantReason: contributorLaneReasonWorkflowPath},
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

// A promotion whose head is the protected source branch's own tip carries
// nothing the source did not already take, so its lane still runs without a
// person.
func TestPromotionLaneIsExemptFromTheWorkflowFence(t *testing.T) {
	fx := &promotionSweepFixture{number: 31, head: "tip31", tips: []string{"tip31"}, trees: map[string]string{"tip31": "tree31"}, files: promotionWorkflowChange(), labels: []string{"release/ready"}}
	api := newPromotionSweepAPI(t, fx)
	defer api.Close()
	c, _ := newPromotionEngine(t, api.URL, promotionEngineOpts{rules: promotionLaneRules()})
	c.contributorLanePolicy = workflowFenceOn
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 31, true)
	if err != nil || reason != "" || len(fx.merged) != 1 {
		t.Fatalf("reason = %q, err = %v, merged = %v; want the promotion merged", reason, err, fx.merged)
	}
}

// One commit that is not on the source branch ends the exemption, even one
// that copies the source branch's tree onto the target.
func TestPromotionWithACommitNotOnTheSourceStaysFenced(t *testing.T) {
	fx := &promotionSweepFixture{number: 32, head: "extra32", headParents: []string{"basesha"}, tips: []string{"tip32"}, trees: map[string]string{"tip32": "tree32"}, files: promotionWorkflowChange(), labels: []string{"release/ready"},
		compares: map[string]map[string]any{"tip32...extra32": {"status": "diverged", "ahead_by": 1, "behind_by": 3}}}
	api := newPromotionSweepAPI(t, fx)
	defer api.Close()
	c, _ := newPromotionEngine(t, api.URL, promotionEngineOpts{rules: promotionLaneRules()})
	c.contributorLanePolicy = workflowFenceOn
	_, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 32, true)
	if err != nil || reason != contributorLaneReasonWorkflowPath || len(fx.merged) != 0 {
		t.Fatalf("reason = %q, err = %v, merged = %v; want the workflow fence and no merge", reason, err, fx.merged)
	}
}

// The v6 into v7 shape: the promotion branch is one merge commit of the
// source into the target. It is exempt only while the merge is all it adds
// and the source's protection requires at least one approving review
// (hivecommons/hive#28621): a source that requires zero approvals, or one
// whose protection cannot be read, waits for an owner like any other
// workflow change.
func TestWorkflowFenceForwardMergePromotion(t *testing.T) {
	type repoState struct {
		author, source, workflowAtHead string
		protected                      bool
		parents                        []string
		extraOnSourceParent            bool
		// requiredApprovals is the ruleset pull_request rule's
		// required_approving_review_count; rulesUnreadable fails the rules
		// read, so no protection can be told.
		requiredApprovals int
		rulesUnreadable   bool
	}
	for _, tc := range []struct {
		name string
		edit func(*repoState)
		want string
	}{
		{name: "only the merge", edit: func(*repoState) {}},
		{name: "the merge edits the workflow itself", edit: func(s *repoState) { s.workflowAtHead = "edited" }, want: contributorLaneReasonWorkflowPath},
		{name: "a commit on the branch before the merge", edit: func(s *repoState) { s.extraOnSourceParent = true }, want: contributorLaneReasonWorkflowPath},
		{name: "a plain commit on top", edit: func(s *repoState) { s.parents = []string{"merge0"} }, want: contributorLaneReasonWorkflowPath},
		{name: "opened by a person", edit: func(s *repoState) { s.author = "alice" }, want: contributorLaneReasonWorkflowPath},
		{name: "no rule for these branches", edit: func(s *repoState) { s.source = "" }, want: contributorLaneReasonWorkflowPath},
		{name: "the source takes direct pushes", edit: func(s *repoState) { s.protected = false }, want: contributorLaneReasonWorkflowPath},
		{name: "the source requires no approving review", edit: func(s *repoState) { s.requiredApprovals = 0 }, want: contributorLaneReasonWorkflowPath},
		{name: "the source protection cannot be read", edit: func(s *repoState) { s.rulesUnreadable = true }, want: contributorLaneReasonWorkflowPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := repoState{author: "github-actions[bot]", source: "v6", workflowAtHead: "blob6", protected: true, parents: []string{"v7tip", "v6old"}, requiredApprovals: 1}
			tc.edit(&state)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reply := func(v any) { json.NewEncoder(w).Encode(v) }
				switch p := strings.TrimPrefix(r.URL.Path, "/repos/acme/widget"); p {
				case "/pulls/7/files":
					reply([]map[string]any{{"filename": fencedWorkflowFile, "status": "modified", "additions": 1}})
				case "/branches/v6":
					reply(map[string]any{"name": "v6", "commit": map[string]any{"sha": "v6tip"}})
				case "/branches/v7":
					reply(map[string]any{"name": "v7", "commit": map[string]any{"sha": "v7tip"}})
				case "/rules/branches/v6":
					if state.rulesUnreadable {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					rules := []map[string]any{}
					if state.protected {
						rules = append(rules, map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": state.requiredApprovals}})
					}
					reply(rules)
				case "/git/commits/head7":
					parents := []map[string]any{}
					for _, sha := range state.parents {
						parents = append(parents, map[string]any{"sha": sha})
					}
					reply(map[string]any{"sha": "head7", "parents": parents})
				case "/compare/v6tip...v6old":
					if state.extraOnSourceParent {
						reply(map[string]any{"status": "diverged", "ahead_by": 1})
						return
					}
					reply(map[string]any{"status": "behind", "ahead_by": 0, "behind_by": 2})
				case "/contents/.github/workflows":
					blob := "blob6"
					if r.URL.Query().Get("ref") == "head7" {
						blob = state.workflowAtHead
					}
					reply([]map[string]any{{"type": "file", "path": fencedWorkflowFile, "sha": blob}})
				case "/issues/7/comments", "/pulls/7/reviews":
					reply([]any{})
				default:
					if strings.HasPrefix(p, "/compare/") {
						reply(map[string]any{"status": "diverged", "ahead_by": 1})
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := newAutoMergeSweepClient(srv.URL)
			c.contributorLanePolicy = workflowFenceOn
			c.promotions = func(string) []config.PromotionRule {
				if state.source == "" {
					return nil
				}
				return []config.PromotionRule{{Source: state.source, Target: "v7", Authors: []string{"github-actions[bot]", "alice"}, HeadRefPrefix: "sync/v6-to-v7"}}
			}
			pr := &gh.PullRequest{
				Number: gh.Ptr(7), User: &gh.User{Login: gh.Ptr(state.author)},
				Head: &gh.PullRequestBranch{Ref: gh.Ptr("sync/v6-to-v7"), SHA: gh.Ptr("head7"), Repo: &gh.Repository{FullName: gh.Ptr("acme/widget")}},
				Base: &gh.PullRequestBranch{Ref: gh.Ptr("v7")},
			}
			reason, err := c.workflowFenceGate(context.Background(), "widget", "acme", "widget", pr, "head7")
			if err != nil || reason != tc.want {
				t.Fatalf("reason = %q, err = %v; want %q", reason, err, tc.want)
			}
		})
	}
}

// Whichever way the fence answered a promotion, the record says which case
// applied: the hold names a source that requires no approving review, the
// exemption names the approval requirement it rested on
// (hivecommons/hive#28621).
func TestWorkflowFenceNamesThePromotionApprovalCase(t *testing.T) {
	for _, tc := range []struct {
		name              string
		requiredApprovals int
		wantReason        string
		wantLog           string
	}{
		{name: "held: the source requires no approving review", requiredApprovals: 0, wantReason: contributorLaneReasonWorkflowPath, wantLog: "the source branch v6 requires no approving review (ruleset)"},
		{name: "exempt: the source requires an approving review", requiredApprovals: 1, wantLog: "the source branch v6 requires 1 approving review(s) (ruleset)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := struct {
				requiredApprovals int
			}{tc.requiredApprovals}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reply := func(v any) { json.NewEncoder(w).Encode(v) }
				switch p := strings.TrimPrefix(r.URL.Path, "/repos/acme/widget"); p {
				case "/pulls/7/files":
					reply([]map[string]any{{"filename": fencedWorkflowFile, "status": "modified", "additions": 1}})
				case "/branches/v6":
					reply(map[string]any{"name": "v6", "commit": map[string]any{"sha": "v6tip"}})
				case "/branches/v7":
					reply(map[string]any{"name": "v7", "commit": map[string]any{"sha": "v7tip"}})
				case "/rules/branches/v6":
					reply([]map[string]any{{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": state.requiredApprovals}}})
				case "/git/commits/head7":
					reply(map[string]any{"sha": "head7", "parents": []map[string]any{{"sha": "v7tip"}, {"sha": "v6old"}}})
				case "/compare/v6tip...v6old":
					reply(map[string]any{"status": "behind", "ahead_by": 0, "behind_by": 2})
				case "/contents/.github/workflows":
					reply([]map[string]any{{"type": "file", "path": fencedWorkflowFile, "sha": "blob6"}})
				case "/issues/7/comments", "/pulls/7/reviews":
					reply([]any{})
				default:
					if strings.HasPrefix(p, "/compare/") {
						reply(map[string]any{"status": "diverged", "ahead_by": 1})
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			c := newAutoMergeSweepClient(srv.URL)
			var logs bytes.Buffer
			c.logger = slog.New(slog.NewTextHandler(&logs, nil))
			c.contributorLanePolicy = workflowFenceOn
			c.promotions = func(string) []config.PromotionRule {
				return []config.PromotionRule{{Source: "v6", Target: "v7", Authors: []string{"github-actions[bot]"}, HeadRefPrefix: "sync/v6-to-v7"}}
			}
			pr := &gh.PullRequest{
				Number: gh.Ptr(7), User: &gh.User{Login: gh.Ptr("github-actions[bot]")},
				Head: &gh.PullRequestBranch{Ref: gh.Ptr("sync/v6-to-v7"), SHA: gh.Ptr("head7"), Repo: &gh.Repository{FullName: gh.Ptr("acme/widget")}},
				Base: &gh.PullRequestBranch{Ref: gh.Ptr("v7")},
			}
			reason, err := c.workflowFenceGate(context.Background(), "widget", "acme", "widget", pr, "head7")
			if err != nil || reason != tc.wantReason {
				t.Fatalf("reason = %q, err = %v; want %q", reason, err, tc.wantReason)
			}
			if !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("logs = %q; want the case named: %q", logs.String(), tc.wantLog)
			}
		})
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

// An owner queued the exact head, so the queued lane put it in GitHub's merge
// queue. The lane of the author reads no approval there and must leave that
// entry alone; one nobody vouches for, or for another head, is taken back, and
// so is a vouched one once the pull request is put on hold.
func TestWorkflowFenceLeavesAnEntryAnOwnerQueued(t *testing.T) {
	queued := nativeQueueReason + ": queued (position 2, AWAITING_CHECKS)"
	for _, tc := range []struct {
		name, vouchLane, vouchHead, reason string
		want                               int
	}{
		{name: "queued by an owner", vouchLane: nativeQueueLaneQueued, vouchHead: "sha7", reason: contributorLaneReasonWorkflowPath},
		{name: "nobody vouches", reason: contributorLaneReasonWorkflowPath, want: 1},
		{name: "queued at an older head", vouchLane: nativeQueueLaneQueued, vouchHead: "sha6", reason: contributorLaneReasonWorkflowPath, want: 1},
		{name: "only another lane vouches", vouchLane: stageLaneContributor, vouchHead: "sha7", reason: contributorLaneReasonWorkflowPath, want: 1},
		{name: "on hold", vouchLane: nativeQueueLaneQueued, vouchHead: "sha7", reason: "held", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f, pr, _ := nativeQueueEngine()
			now := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
			c.now = func() time.Time { return now }
			c.nativeQueueVouches = &nativeQueueVouches{}
			f.state.IsInMergeQueue = true
			f.state.MergeQueueEntry = queueEntry(testHiveAppBotLogin)
			pr.User = &gh.User{Login: gh.Ptr(testHiveAppBotLogin)}
			pr.Head = &gh.PullRequestBranch{SHA: gh.Ptr("sha7")}
			if tc.vouchLane != "" {
				c.nativeQueueVouches.note(stageKey("acme", "widget", pr.GetNumber()), tc.vouchLane, tc.vouchHead, queued, now)
			}
			c.reconcileNativeQueueGate(context.Background(), stageLaneSelf, "acme", "widget", pr, tc.reason)
			if f.dequeues != tc.want {
				t.Fatalf("dequeues = %d, want %d", f.dequeues, tc.want)
			}
		})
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
