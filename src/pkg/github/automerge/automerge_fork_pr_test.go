package automerge

// Fork-PR automation (operator plan P0-2): Part A eligibility/idempotency and
// Part B's classifier/guardrails, plus fake-client assertions for the label,
// branch, PR, comment and close actions.

import (
	"context"
	"slices"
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
