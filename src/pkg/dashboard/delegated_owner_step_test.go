package dashboard

import (
	"context"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// hivecommons/hive#26177: a person's PR whose issue a merged PR already fixed.
// The dialog said "Recommend only: close it as superseded" over "Let hive do
// that", and pressing it changed nothing, twice.
func TestDelegatedConfirmedCloseActs(t *testing.T) {
	const chosen = `{"type":"pr","chosen":"Let hive do that · previewed close-superseded"}`
	newMock := func(prior ...string) *repoItemDecisionMock {
		return &repoItemDecisionMock{prForeign: true, prLabels: []string{"author/human", "stage/085-needs-decision"}, prBody: "Fixes #42", fixedIssueClosedBy: 41, priorComments: prior}
	}
	recommended := delegatedecision.CommentBody(delegatedecision.Run(delegatedecision.Input{Kind: delegatedecision.KindPR, Number: 8, HumanAuthor: true, CIGreen: true,
		SupersededBy: &delegatedecision.MergedCloser{PR: 41, Issue: 42}}), "h1", "writer")
	if !delegatedecision.KeptParkComment(recommended) {
		t.Fatalf("an unconfirmed close must only recommend: %s", recommended)
	}
	for name, mock := range map[string]*repoItemDecisionMock{"first click": newMock(), "click after an earlier recommendation": newMock(recommended)} {
		t.Run(name, func(t *testing.T) {
			srv := newDelegatedServer(t, mock)
			in, err := srv.gatherDelegatedInput(context.Background(), "testorg/testrepo", 8, "pr", delegatedDecisionRequest{})
			if err != nil || !in.PersonAuthored() || in.SupersededBy == nil {
				t.Fatalf("fixture: err=%v person=%v superseded=%+v", err, in.PersonAuthored(), in.SupersededBy)
			}
			plan := srv.delegatedPlanFromInput(context.Background(), in, nil, srv.delegatedCommentsOnce(context.Background(), in.Repo, in.Number), srv.decideDelegated, "pr", false, delegatedDecisionRequest{})
			if plan.Cannot || !strings.HasPrefix(plan.Summary, "Close #8 as superseded by #41") {
				t.Fatalf("plan = %+v", plan)
			}
			job := decodeDelegatedJob(t, postDelegated(t, srv, 8, "writer", chosen, nil))
			if job.Decision == nil || job.Decision.Verdict != delegatedecision.VerdictCloseSuperseded || job.Result.Action != rowActionClosed {
				t.Fatalf("job = %+v result = %+v", job, job.Result)
			}
			if len(mock.edits) != 1 || mock.edits[0]["state"] != "closed" || len(mock.comments) != 1 || !strings.Contains(mock.comments[0], "#41") {
				t.Fatalf("edits=%v comments=%v", mock.edits, mock.comments)
			}
		})
	}
}

// The operator confirmed the issue's plan, not each nested PR's: the
// per-PR fan-out never carries that confirmation, so a person's
// already-fixed PR under the issue is only recommended, never closed.
func TestDelegatedFanOutChosenDoesNotConfirmNestedPRs(t *testing.T) {
	mock := &repoItemDecisionMock{prForeign: true, prLabels: []string{"author/human", "stage/085-needs-decision"}, prBody: "Fixes #42", fixedIssueClosedBy: 41}
	srv := newDelegatedServer(t, mock)
	job := decodeDelegatedJob(t, postDelegated(t, srv, 7, "writer", `{"type":"issue","prs":[9,8],"chosen":"Let hive do that · previewed close-superseded"}`, nil))
	if len(job.Items) != 2 {
		t.Fatalf("items = %+v (want the per-PR fan-out)", job.Items)
	}
	for _, it := range job.Items {
		if it.Decision == nil || it.Decision.Verdict != delegatedecision.VerdictRecommendOnly || it.Decision.Rule != delegatedecision.RuleAlreadyFixed {
			t.Fatalf("item #%d decision = %+v, want already-fixed recommend-only", it.Number, it.Decision)
		}
		if it.Result == nil || it.Result.Action != rowActionRecommended {
			t.Fatalf("item #%d result = %+v", it.Number, it.Result)
		}
	}
	if len(mock.edits) != 0 {
		t.Fatalf("a fan-out must not close a person's PR on the issue's confirmation: edits=%v", mock.edits)
	}
}

// Every rule that leaves the step to the owner previews that step with a
// button that takes it, and a repeated click says it again.
func TestDelegatedOwnerSteps(t *testing.T) {
	srv := newDelegatedServer(t, &repoItemDecisionMock{})
	pr := func(edit func(*delegatedecision.Input)) delegatedecision.Input {
		in := delegatedecision.Input{Repo: "testorg/testrepo", Kind: delegatedecision.KindPR, Number: 8, HeadSHA: "abc1234", ContributorOnline: true, CIGreen: true}
		edit(&in)
		return in
	}
	issue := func(edit func(*delegatedecision.Input)) delegatedecision.Input {
		in := pr(edit)
		in.Kind = delegatedecision.KindIssue
		return in
	}
	superseded := &delegatedecision.MergedCloser{PR: 41, Issue: 42}
	for _, tc := range []struct {
		name, rule, action string
		in                 delegatedecision.Input
	}{
		{"hive policy", "hive-policy", decisionActionApprove, issue(func(in *delegatedecision.Input) { in.Title = "Change hive.yaml defaults" })},
		{"owner only", "owner-only", decisionActionOwnerWillDo, issue(func(in *delegatedecision.Input) { in.Title = "Rotate the deploy token" })},
		{"person only", delegatedecision.RuleHumanOnly, decisionActionApprove, pr(func(in *delegatedecision.Input) { in.SecurityRequiresPerson = true })},
		{"sentinel", "sentinel-untrusted", gateActionConfirmSentinel, pr(func(in *delegatedecision.Input) { in.SentinelAlert = true })},
		{"claim conflict", delegatedecision.RuleSameIssueClaimConflict, decisionActionApprove, pr(func(in *delegatedecision.Input) { in.ClaimConflictWith = 9 })},
		{"abandoned", delegatedecision.RuleAbandonedStale, decisionActionCloseWontfix, pr(func(in *delegatedecision.Input) { in.Abandoned = true })},
		{"adopted, security finding", delegatedecision.RuleAdoptedSecurityFinding, decisionActionDirection, pr(func(in *delegatedecision.Input) {
			in.AdoptedByHive, in.ReviewerRequiresHuman, in.SecurityFinding = true, true, true
		})},
		{"adopted, cannot push", delegatedecision.RuleAdoptedPushRefused, decisionActionOpen, pr(func(in *delegatedecision.Input) {
			in.AdoptedByHive, in.AdoptedPushRefused, in.CIGreen, in.ContributorOnline = true, "fork-rehome-refused", false, false
		})},
		{"paused repo", delegatedecision.RuleAlreadyFixed, decisionActionOpen, pr(func(in *delegatedecision.Input) { in.RepoPaused, in.SupersededBy = true, superseded })},
		{"paused repo, duplicate", delegatedecision.RuleOnePRPerIssue, decisionActionOpen, pr(func(in *delegatedecision.Input) { in.RepoPaused, in.TrainDuplicateOf = true, 9 })},
		{"contributor's PR competes", "prefer-contributor", decisionActionOpen, pr(func(in *delegatedecision.Input) {
			in.HiveAuthored = true
			in.Competing = []delegatedecision.CompetingPR{{Number: 9, Mergeable: true, Current: true}}
		})},
		{"superseder stopped", delegatedecision.RuleHiveSuperseder, decisionActionOpen, pr(func(in *delegatedecision.Input) {
			in.HiveAuthored, in.HiveSuperseding, in.HiveSupersederHardStop = true, true, "sentinel-alert"
		})},
		{"fork guard", delegatedecision.RuleForkGuard, decisionActionOpen, pr(func(in *delegatedecision.Input) {
			in.CIGreen, in.ForkGuardChecks, in.RedChecks = false, []string{"e2e"}, []string{"e2e"}
		})},
		{"held", delegatedecision.RuleHold, decisionActionRelease, issue(func(in *delegatedecision.Input) { in.Labels = []string{"hold"} })},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := delegatedecision.Run(tc.in)
			if d.Rule != tc.rule || !delegatedecision.LeavesToOwner(d) {
				t.Fatalf("decision = %+v, want rule %q left to the owner", d, tc.rule)
			}
			plan := &delegatedDecisionPlan{Summary: "Recommend only: x", Consequences: []string{"Hive posts a comment and nothing else."}}
			srv.delegatedPlanOwnerStep(plan, tc.in, d)
			if !plan.Cannot || plan.OwnerAction == nil || plan.OwnerAction.Action != tc.action || !plan.OwnerAction.Enabled {
				t.Fatalf("plan = %+v action = %+v, want %q", plan, plan.OwnerAction, tc.action)
			}
			if plan.Summary == "" || strings.Contains(plan.Summary, "ecommend") || len(plan.Consequences) != 0 {
				t.Fatalf("summary = %q then %v", plan.Summary, plan.Consequences)
			}
			res := delegatedDecisionEffectResult(rowActionTarget(tc.in.Repo, rowActionTargetPR, 8), tc.in, d, false, delegatedDecisionNow(), delegatedDecisionNow(), 0, "", nil)
			if res.Action != rowActionRecommended || !strings.HasPrefix(res.Outcome, delegatedCannotLead) {
				t.Fatalf("a repeated click answers %+v", res)
			}
		})
	}
}

func TestDelegatedLeftBehindText(t *testing.T) {
	file := func(name, previous string) *gh.CommitFile {
		return &gh.CommitFile{Filename: gh.Ptr(name), PreviousFilename: gh.Ptr(previous)}
	}
	landed := []*gh.CommitFile{file("a.go", ""), file("new.go", "old.go")}
	if got := delegatedLeftBehindText([]*gh.CommitFile{file("a.go", ""), file("old.go", "")}, landed, 41); got != "" {
		t.Fatalf("everything landed, got %q", got)
	}
	got := delegatedLeftBehindText([]*gh.CommitFile{file("a.go", ""), file("probe`.sh", "")}, landed, 41)
	if !strings.Contains(got, "that #41 did not: `probe.sh`.") {
		t.Fatalf("got %q", got)
	}
}

func TestDelegatedCloseConfirmed(t *testing.T) {
	for chosen, want := range map[string]bool{
		"":                 false,
		"Let hive do that": false,
		"Let hive do that · previewed close-superseded": true,
		"Let hive do that · previewed approve":          false,
	} {
		if got := delegatedCloseConfirmed(chosen); got != want {
			t.Errorf("%q: got %v", chosen, got)
		}
	}
}

// hivecommons/hive#27810, with #27251 as the fixture: the row asked the
// right question ("A worker says this issue is blocked: slice 6, a Quorum
// pod validation run … with real Discord credentials"), and the "Let hive
// decide" dialog answered a fixed secret-rotation step that named no secret
// and told the owner to remove labels the issue did not carry. The dialog
// now states the item's own question, whole and uncut, says who does it, and
// offers the four ways out.
func TestDelegatedOwnerOnlyPlanStatesTheItemsOwnQuestion(t *testing.T) {
	srv := newDelegatedServer(t, &repoItemDecisionMock{})
	const question = "A worker says this issue is blocked: slice 6, a Quorum pod validation run on a real Kubernetes cluster with real Discord credentials. Say what to do next, or close it?"
	in := delegatedecision.Input{Repo: "testorg/testrepo", Kind: delegatedecision.KindIssue, Number: 251,
		Title: "Quorum pod validation on a real cluster", Question: question}
	d := delegatedecision.Run(in)
	if d.Verdict != delegatedecision.VerdictOwnerOnly || d.Rule != "owner-only" {
		t.Fatalf("decision = %+v, want the owner-only park for the fixture", d)
	}
	plan := &delegatedDecisionPlan{Summary: "Leave this to the owner.", Consequences: []string{"Hive labels #251 needs-owner and holds it."}}
	srv.delegatedPlanOwnerStep(plan, in, d)
	if !plan.Cannot {
		t.Fatal("the owner-only plan must be a step the hive cannot take")
	}
	if !strings.Contains(plan.Summary, question) {
		t.Fatalf("summary = %q, want the item's own question, whole and uncut", plan.Summary)
	}
	if strings.Contains(plan.Summary, "secret") || strings.Contains(plan.Summary, "remove `") {
		t.Fatalf("summary = %q, want no unchecked fixed sentence: the fixture names no secret and carries neither parking label", plan.Summary)
	}
	if plan.OwnerAction == nil || plan.OwnerAction.Label != delegatedOwnerStepDoIt || !plan.OwnerAction.Enabled {
		t.Fatalf("owner action = %+v, want the enabled %q button", plan.OwnerAction, delegatedOwnerStepDoIt)
	}
	var actions []string
	for _, a := range plan.Alternatives {
		actions = append(actions, a.Action)
	}
	want := []string{decisionActionGiveBackToAgents, decisionActionHold, decisionActionCloseWontfix}
	if len(actions) != len(want) {
		t.Fatalf("alternatives = %v, want the other three ways out %v", actions, want)
	}
	for i := range want {
		if actions[i] != want[i] || !plan.Alternatives[i].Enabled {
			t.Fatalf("alternatives = %+v, want %q enabled at %d", plan.Alternatives, want[i], i)
		}
	}
	if plan.OwnerAction.Action != decisionActionOwnerWillDo {
		t.Fatalf("owner action = %+v, want the press to be recorded", plan.OwnerAction)
	}
	// The endpoint refuses a pull request, so the button is not offered there.
	pr := in
	pr.Kind = delegatedecision.KindPR
	prPlan := &delegatedDecisionPlan{}
	srv.delegatedPlanOwnerStep(prPlan, pr, d)
	for _, a := range prPlan.Alternatives {
		if a.Action == decisionActionGiveBackToAgents {
			t.Fatalf("alternatives on a pull request = %+v, want no hand-over", prPlan.Alternatives)
		}
	}
	if len(prPlan.Alternatives) != 2 {
		t.Fatalf("alternatives on a pull request = %+v, want hold and close", prPlan.Alternatives)
	}
}
