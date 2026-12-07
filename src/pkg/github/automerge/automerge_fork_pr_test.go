package automerge

// Fork-PR automation (operator plan P0-2): Part A eligibility/idempotency and
// Part B's classifier/guardrails, plus fake-client assertions for the label,
// branch, PR, comment and close actions.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

const forkPRTestAuthor = "karibhou"

func forkPRTestPull(head string) *gh.PullRequest {
	return &gh.PullRequest{
		Number:    gh.Ptr(7),
		State:     gh.Ptr("open"),
		Draft:     gh.Ptr(false),
		Title:     gh.Ptr("fix: a fork contribution"),
		Body:      gh.Ptr("Fixes #42\n\nSigned-off-by: Karibhou <k@example.com>"),
		HTMLURL:   gh.Ptr("https://github.com/acme/widget/pull/7"),
		User:      &gh.User{Login: gh.Ptr(forkPRTestAuthor), Type: gh.Ptr("User")},
		CreatedAt: &gh.Timestamp{Time: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)},
		Head: &gh.PullRequestBranch{
			SHA:  gh.Ptr(head),
			Ref:  gh.Ptr("patch-1"),
			Repo: &gh.Repository{FullName: gh.Ptr("karibhou/widget")},
		},
		Base: &gh.PullRequestBranch{
			Ref:  gh.Ptr("v5"),
			Repo: &gh.Repository{FullName: gh.Ptr("acme/widget")},
		},
	}
}

func TestForkOKToTestEligible(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	base := func() forkOKToTestInput {
		return forkOKToTestInput{
			FromFork:   true,
			State:      "open",
			HeadSHA:    "sha7",
			Author:     forkPRTestAuthor,
			AuthorType: "User",
			Title:      "fix: a fork contribution",
			CreatedAt:  now.Add(-10 * time.Minute),
			Now:        now,
			MinAge:     5 * time.Minute,
		}
	}
	cases := []struct {
		name   string
		mutate func(*forkOKToTestInput)
		want   bool
		reason string
	}{
		{name: "eligible fork after soak", want: true},
		{name: "same-repo head", mutate: func(in *forkOKToTestInput) { in.FromFork = false }, reason: "not-fork"},
		{name: "draft", mutate: func(in *forkOKToTestInput) { in.Draft = true }, reason: "draft"},
		{name: "closed", mutate: func(in *forkOKToTestInput) { in.State = "closed" }, reason: "not-open"},
		{name: "head unknown", mutate: func(in *forkOKToTestInput) { in.HeadSHA = "" }, reason: "head-unknown"},
		{name: "bot type", mutate: func(in *forkOKToTestInput) { in.AuthorType = "Bot" }, reason: "bot-author"},
		{name: "bot login", mutate: func(in *forkOKToTestInput) { in.Author = "dependabot[bot]" }, reason: "bot-author"},
		{name: "this hive's app", mutate: func(in *forkOKToTestInput) { in.Author = testHiveAppBotLogin; in.AppLogin = testHiveAppBotLogin }, reason: "bot-author"},
		{name: "hold label", mutate: func(in *forkOKToTestInput) { in.Labels = []string{"hold"} }, reason: "held:hold"},
		{name: "do-not-merge", mutate: func(in *forkOKToTestInput) { in.Labels = []string{"do-not-merge/work-in-progress"} }, reason: "held:do-not-merge/work-in-progress"},
		{name: "needs-human", mutate: func(in *forkOKToTestInput) { in.Labels = []string{"needs-human"} }, reason: "held:needs-human"},
		{name: "WIP title", mutate: func(in *forkOKToTestInput) { in.Title = "WIP: fix" }, reason: "wip-title"},
		{name: "already labelled", mutate: func(in *forkOKToTestInput) { in.Labels = []string{prowOkToTestLabel} }, reason: "already-labelled"},
		{name: "already applied this head", mutate: func(in *forkOKToTestInput) { in.AppliedHead = "sha7" }, reason: "already-applied-head"},
		{name: "force-pushed head earns one new label", mutate: func(in *forkOKToTestInput) { in.AppliedHead = "oldhead" }, want: true},
		{name: "still soaking", mutate: func(in *forkOKToTestInput) { in.CreatedAt = now.Add(-time.Minute) }, reason: "soaking"},
		{name: "age unknown", mutate: func(in *forkOKToTestInput) { in.CreatedAt = time.Time{} }, reason: "age-unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base()
			if tc.mutate != nil {
				tc.mutate(&in)
			}
			got, reason := forkOKToTestEligible(in)
			if got != tc.want {
				t.Fatalf("eligible = %v (%s), want %v", got, reason, tc.want)
			}
			if tc.reason != "" && reason != tc.reason {
				t.Fatalf("reason = %q, want %q", reason, tc.reason)
			}
		})
	}
}

func TestReconcileForkOKToTestOncePerHead(t *testing.T) {
	fx := validContributorFixture()
	fx.headRepo = "karibhou/widget"
	api := newContributorLaneAPI(t, &fx)
	defer api.Close()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	policy := ContributorLanePolicy{}
	engine := newContributorLaneEngine(api.URL, policy, clock, Options{})
	forkPolicy := ForkPRAutomationPolicy{OKToTestEnabled: true, OKToTestMinAge: 5 * time.Minute}
	pr := forkPRTestPull("sha7")

	applied, err := engine.reconcileForkOKToTest(context.Background(), "acme/widget", "acme", "widget", pr, forkPolicy)
	if err != nil || !applied {
		t.Fatalf("first apply = %v, %v", applied, err)
	}
	applied, err = engine.reconcileForkOKToTest(context.Background(), "acme/widget", "acme", "widget", pr, forkPolicy)
	if err != nil || applied {
		t.Fatalf("second apply = %v, %v; want no write on the same head", applied, err)
	}
	if !slices.Equal(fx.labelsAdded, []string{prowOkToTestLabel}) {
		t.Fatalf("labelsAdded = %v, want exactly one ok-to-test", fx.labelsAdded)
	}

	// A force-push is a new head and earns exactly one more label.
	pr.Head.SHA = gh.Ptr("sha8")
	applied, err = engine.reconcileForkOKToTest(context.Background(), "acme/widget", "acme", "widget", pr, forkPolicy)
	if err != nil || !applied {
		t.Fatalf("apply after force-push = %v, %v", applied, err)
	}
	if len(fx.labelsAdded) != 2 {
		t.Fatalf("labelsAdded = %v, want a second label for the new head", fx.labelsAdded)
	}
}

func TestReconcileForkOKToTestSkipsDraftAndBot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*gh.PullRequest)
	}{
		{name: "draft", mutate: func(pr *gh.PullRequest) { pr.Draft = gh.Ptr(true) }},
		{name: "bot", mutate: func(pr *gh.PullRequest) { pr.User = &gh.User{Login: gh.Ptr("dependabot[bot]"), Type: gh.Ptr("Bot")} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := validContributorFixture()
			fx.headRepo = "karibhou/widget"
			api := newContributorLaneAPI(t, &fx)
			defer api.Close()
			clock := &contributorLaneClock{at: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
			engine := newContributorLaneEngine(api.URL, ContributorLanePolicy{}, clock, Options{})
			pr := forkPRTestPull("sha7")
			tc.mutate(pr)
			applied, err := engine.reconcileForkOKToTest(context.Background(), "acme/widget", "acme", "widget", pr,
				ForkPRAutomationPolicy{OKToTestEnabled: true, OKToTestMinAge: time.Minute})
			if err != nil || applied {
				t.Fatalf("applied = %v, %v; want skip", applied, err)
			}
			if len(fx.labelsAdded) != 0 {
				t.Fatalf("labelsAdded = %v, want none", fx.labelsAdded)
			}
		})
	}
}

func TestClassifyForkRehome(t *testing.T) {
	cases := []struct {
		name   string
		in     forkRehomeInput
		want   bool
		reason string
	}{
		{
			name: "fork-head structural failure is eligible",
			in: forkRehomeInput{
				FromFork:                true,
				NativeQueuePolicyFailed: true,
				ForkGuardChecks:         []string{"native-queue-policy"},
			},
			want: true, reason: "fork-gate",
		},
		{
			name: "content failure on native-queue-policy is not eligible",
			in: forkRehomeInput{
				FromFork:                true,
				NativeQueuePolicyFailed: true,
			},
			reason: "gate-not-structural",
		},
		{
			name: "another fork guard without native-queue-policy is not eligible",
			in: forkRehomeInput{
				FromFork:                true,
				NativeQueuePolicyFailed: true,
				ForkGuardChecks:         []string{"Canary"},
			},
			reason: "gate-not-structural",
		},
		{
			name: "bot author",
			in: forkRehomeInput{
				FromFork:                true,
				BotAuthor:               true,
				NativeQueuePolicyFailed: true,
				ForkGuardChecks:         []string{"native-queue-policy"},
			},
			reason: "bot-author",
		},
		{
			name: "held",
			in: forkRehomeInput{
				FromFork:                true,
				Labels:                  []string{"needs-human"},
				NativeQueuePolicyFailed: true,
				ForkGuardChecks:         []string{"native-queue-policy"},
			},
			reason: "held:needs-human",
		},
		{
			name: "changes requested",
			in: forkRehomeInput{
				FromFork:                true,
				ChangesRequested:        true,
				NativeQueuePolicyFailed: true,
				ForkGuardChecks:         []string{"native-queue-policy"},
			},
			reason: "changes-requested",
		},
		{
			name: "draft",
			in: forkRehomeInput{
				FromFork:                true,
				Draft:                   true,
				NativeQueuePolicyFailed: true,
				ForkGuardChecks:         []string{"native-queue-policy"},
			},
			reason: "draft",
		},
		{
			name:   "gate not failing",
			in:     forkRehomeInput{FromFork: true},
			reason: "gate-not-failing",
		},
		{
			name: "not a fork",
			in: forkRehomeInput{
				NativeQueuePolicyFailed: true,
				ForkGuardChecks:         []string{"native-queue-policy"},
			},
			reason: "not-fork",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := classifyForkRehome(tc.in)
			if got != tc.want || (tc.reason != "" && reason != tc.reason) {
				t.Fatalf("classifyForkRehome = %v, %q; want %v, %q", got, reason, tc.want, tc.reason)
			}
		})
	}
}

func forkRehomeFixture() contributorLaneFixture {
	fx := validContributorFixture()
	fx.author = forkPRTestAuthor
	fx.headRepo = "karibhou/widget"
	fx.prUpdatedAt = "2026-12-06T10:00:00Z"
	fx.checkRuns = []map[string]any{
		{"id": 77, "name": "native-queue-policy", "status": "completed", "conclusion": "failure"},
		{"id": 78, "name": "build", "status": "completed", "conclusion": "success"},
	}
	fx.annotationsByRun = map[int64][]map[string]any{
		77: {{"annotation_level": "failure", "message": "Missing hive verify PR contents status on sha7"}},
	}
	return fx
}

func TestMaybeRehomeForkPRFakeClient(t *testing.T) {
	fx := forkRehomeFixture()
	api := newContributorLaneAPI(t, &fx)
	defer api.Close()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	engine := newContributorLaneEngine(api.URL, ContributorLanePolicy{}, clock, Options{})
	rehomed, err := engine.maybeRehomeForkPR(context.Background(), "acme/widget", "acme", "widget", forkPRTestPull("sha7"))
	if err != nil || !rehomed {
		t.Fatalf("rehomed = %v, %v", rehomed, err)
	}
	if len(fx.refsCreated) != 1 {
		t.Fatalf("refsCreated = %v, want one adoption branch", fx.refsCreated)
	}
	if ref := fx.refsCreated[0]["ref"]; ref != "refs/heads/hive/adopt-7" {
		t.Fatalf("branch ref = %v, want refs/heads/hive/adopt-7", ref)
	}
	if sha := fx.refsCreated[0]["sha"]; sha != "sha7" {
		t.Fatalf("branch sha = %v, want sha7", sha)
	}
	if len(fx.prsCreated) != 1 {
		t.Fatalf("prsCreated = %v, want one superseding PR", fx.prsCreated)
	}
	body, _ := fx.prsCreated[0]["body"].(string)
	for _, want := range []string{"Supersedes #7", "@" + forkPRTestAuthor, "original commits", "Fixes #42"} {
		if !strings.Contains(body, want) {
			t.Fatalf("superseding body %q lacks %q", body, want)
		}
	}
	commented := false
	for _, body := range fx.allComments {
		if strings.HasPrefix(body, AdoptionMarkerPrefix) && strings.Contains(body, "superseded_by=99") {
			commented = true
		}
	}
	if !commented {
		t.Fatalf("comments = %v, want the supersede marker naming #99", fx.allComments)
	}
	if fx.closed != 1 {
		t.Fatalf("closed = %d, want the original closed once", fx.closed)
	}
	if !slices.Contains(fx.labelsAdded, "hive/superseded") {
		t.Fatalf("labelsAdded = %v, want hive/superseded", fx.labelsAdded)
	}

	// A later pass on the same head sees the durable adoption record and
	// opens nothing again.
	again, err := engine.maybeRehomeForkPR(context.Background(), "acme/widget", "acme", "widget", forkPRTestPull("sha7"))
	if err != nil || again {
		t.Fatalf("second re-home = %v, %v; want no-op", again, err)
	}
	if len(fx.refsCreated) != 1 || len(fx.prsCreated) != 1 {
		t.Fatalf("second pass wrote: refs=%v prs=%v", fx.refsCreated, fx.prsCreated)
	}
}

func TestMaybeRehomeForkPRSkipsContentFailure(t *testing.T) {
	fx := forkRehomeFixture()
	fx.annotationsByRun[77] = []map[string]any{{"annotation_level": "failure", "message": "PR #7 is a draft"}}
	api := newContributorLaneAPI(t, &fx)
	defer api.Close()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	engine := newContributorLaneEngine(api.URL, ContributorLanePolicy{}, clock, Options{})
	rehomed, err := engine.maybeRehomeForkPR(context.Background(), "acme/widget", "acme", "widget", forkPRTestPull("sha7"))
	if err != nil || rehomed {
		t.Fatalf("rehomed = %v, %v; a content failure must not re-home", rehomed, err)
	}
	if len(fx.refsCreated) != 0 || len(fx.prsCreated) != 0 || fx.closed != 0 {
		t.Fatalf("actions happened on a content failure: refs=%v prs=%v closed=%d", fx.refsCreated, fx.prsCreated, fx.closed)
	}
}

// TestSweepForkPRAutomationContinuesPastListFailure pins hivecommons/hive#22228:
// one repository whose open-PR listing fails (a timeout in production) must
// not stop the pass from reaching the repositories after it, and the error
// must still be returned for the caller's warning and classification.
func TestSweepForkPRAutomationContinuesPastListFailure(t *testing.T) {
	fx := validContributorFixture()
	fx.headRepo = "karibhou/widget"
	inner := newContributorLaneAPI(t, &fx)
	defer inner.Close()
	brokenLists := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/broken/pulls" {
			brokenLists++
			http.Error(w, "list error", http.StatusInternalServerError)
			return
		}
		inner.Config.Handler.ServeHTTP(w, r)
	}))
	defer api.Close()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)}
	opts := Options{ForkPRAutomation: func() ForkPRAutomationPolicy {
		return ForkPRAutomationPolicy{OKToTestEnabled: true, OKToTestMinAge: 5 * time.Minute}
	}}
	engine := newContributorLaneEngineRepos(api.URL, []string{"broken", "widget"}, ContributorLanePolicy{}, clock, opts)

	result, err := engine.SweepForkPRAutomation(context.Background(), nil)
	if err == nil {
		t.Fatalf("err = nil, want the broken repo's listing error returned")
	}
	if brokenLists == 0 {
		t.Fatalf("broken repo was never listed; the test does not exercise the failure")
	}
	if result.Seen != 1 {
		t.Fatalf("result = %+v, want acme/widget's fork PR seen after acme/broken failed", result)
	}
}
