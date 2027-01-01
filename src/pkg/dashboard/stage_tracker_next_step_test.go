package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/blocker"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const nextStepClaimStallTest = 2 * time.Hour

func nextStepIssue(edit func(*StageTrackerItem)) StageTrackerItem {
	opened := time.Now().Add(-72 * time.Hour)
	it := StageTrackerItem{Repo: "testorg/testrepo", Number: 7, Kind: "issue", Stage: 10, CreatedAt: &opened, StageSince: &opened, Modifiers: []string{}}
	if edit != nil {
		edit(&it)
	}
	return it
}

func nextStepAgo(d time.Duration) *time.Time {
	t := time.Now().Add(-d)
	return &t
}

// Every bucket measured on the live hive, and the rows that are moving.
func TestStageTrackerNextStepStuck(t *testing.T) {
	withheld := func(reason string) func(*StageTrackerItem) {
		return func(it *StageTrackerItem) { it.Withheld = &StageTrackerWithheld{Reason: reason, Short: reason} }
	}
	claimed := func(kind string, since time.Duration) func(*StageTrackerItem) {
		return func(it *StageTrackerItem) {
			it.Stage, it.Claimant = 20, &StageTrackerClaimant{Kind: kind, Login: "dana", Since: nextStepAgo(since)}
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		want string // "" = the next step is being taken
	}{
		{"on offer to workers", nil, ""},
		{"blocked label", func(it *StageTrackerItem) { it.Stage, it.Modifiers = 5, []string{modBlocked} }, nextStepBlocked},
		{"blocked on an owner action", func(it *StageTrackerItem) { it.Stage, it.BlockedOwnerReason = 5, "needs an owner action: a key" }, nextStepBlocked},
		{"parked, outside the pipeline", func(it *StageTrackerItem) { it.Stage, it.Reason = 0, "parked on a person: stage/045-needs-decision" }, nextStepParked},
		{"the hive's own gate label is a question, not a hold", func(it *StageTrackerItem) {
			it.Stage, it.Labels, it.Modifiers = 5, []string{"decision-needed"}, []string{modHold}
		}, nextStepGate},
		{"a person's hold", func(it *StageTrackerItem) {
			it.Stage, it.Labels, it.Modifiers = 5, []string{"decision-needed", "hold"}, []string{modHold}
		}, ""},
		{"the gate label beside another hive's stale pause", func(it *StageTrackerItem) {
			it.Stage, it.Labels, it.Modifiers = 5, []string{"decision-needed", "hive-pause/gone"}, []string{modHold}
		}, nextStepGate},
		{"filtered", func(it *StageTrackerItem) {
			it.Stage, it.Bucket, it.Reason = 5, repoWorkBucketFiltered, "outside the pipeline: filtered"
		}, nextStepFiltered},
		{"tracker", withheld(withheldReasonTracker), nextStepTracker},
		{"umbrella", withheld(withheldReasonUmbrella), nextStepTracker},
		{"proposal", func(it *StageTrackerItem) { it.Stage = 18 }, nextStepProposal},
		{"withheld for a person", withheld(withheldReasonHumanOnly), nextStepWithheld},
		{"a pause that ends by itself", withheld(withheldReasonCooldown), ""},
		{"in flight", withheld(withheldReasonInFlight), ""},
		{"a person just claimed it", withheld(withheldReasonHumanClaim), ""},
		{"owner grace, fresh", func(it *StageTrackerItem) {
			withheld(contributorAdmissionReasonOwnerGrace)(it)
			it.CreatedAt = nextStepAgo(5 * time.Minute)
		}, ""},
		{"owner grace, outlived", withheld(contributorAdmissionReasonOwnerGrace), nextStepWithheld},
		{"new", func(it *StageTrackerItem) { it.Stage, it.CreatedAt = 0, nextStepAgo(time.Minute) }, ""},
		{"no stage yet, but on offer", func(it *StageTrackerItem) { it.Stage = 0 }, ""},
		{"never placed", func(it *StageTrackerItem) { it.Stage, it.Bucket = 0, "other" }, nextStepUnplaced},
		{"worker's fresh claim", claimed(claimantKindClanker, time.Hour), ""},
		{"worker's stale claim", claimed(claimantKindClanker, 24*time.Hour), nextStepClaim},
		{"person's stale claim", claimed(claimantKindPerson, 24*time.Hour), nextStepClaim},
		{"covered by an open pull request", func(it *StageTrackerItem) {
			claimed(claimantKindClanker, 24*time.Hour)(it)
			it.LinkedPRs = []StageTrackerLinkedPR{{Number: 9, Stage: 50}}
		}, ""},
		{"a pull request", func(it *StageTrackerItem) { it.Kind = "pr" }, ""},
		{"worked on before", withheld(contributorAdmissionReasonIssueChurn), nextStepRemainder},
		{"worked on before, and a person decided it", func(it *StageTrackerItem) {
			withheld(contributorAdmissionReasonIssueChurn)(it)
			it.decisionRecorded = true
		}, ""},
		{"decided, then blocked on something new", func(it *StageTrackerItem) {
			it.decisionRecorded, it.Stage, it.Modifiers = true, 5, []string{modBlocked}
		}, nextStepBlocked},
		{"an advisory", func(it *StageTrackerItem) { it.Stage, it.Advisory = 0, &StageTrackerAdvisory{} }, ""},
		{"a covered stage", func(it *StageTrackerItem) { it.Stage = 40 }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := nextStepIssue(tc.edit)
			got := ""
			if step := stageTrackerNextStepStuck(it, time.Now(), nextStepClaimStallTest); step != nil {
				got = step.Kind
				if step.Why == "" || strings.Contains(step.Why, "@") {
					t.Errorf("why = %q", step.Why)
				}
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			resp := consistencyApply(it)
			row := resp.Items[0]
			consistencyInvariants(t, tc.name, row)
			if row.Simple.NeedsDecision != (tc.want != "") {
				t.Fatalf("simple = %+v", row.Simple)
			}
			if tc.want != "" && !slices.ContainsFunc(row.DecisionNeeded.Options, func(o StageTrackerDecisionOption) bool {
				return o.Action == decisionActionDelegate && o.Enabled
			}) {
				t.Fatalf("no enabled Let hive decide: %+v", row.DecisionNeeded)
			}
			if n := resp.Consistency.ByRule[conflictRuleNextStepNoControl]; n != 0 {
				t.Fatalf("%d stuck rows without a control", n)
			}
		})
	}
}

func TestStageTrackerWithheldActionableUsesOpenColumn(t *testing.T) {
	for _, reason := range []string{
		withheldReasonTracker,
		withheldReasonUmbrella,
		withheldReasonHumanOnly,
		withheldReasonCooldown,
		contributorAdmissionReasonMergedClaimStale,
	} {
		t.Run(reason, func(t *testing.T) {
			resp := consistencyApply(nextStepIssue(func(it *StageTrackerItem) {
				it.Withheld = &StageTrackerWithheld{Reason: reason, Short: reason}
			}))
			row := resp.Items[0]
			if row.Stage != stagelabels.Actionable.Number() {
				t.Fatalf("native stage = %d, want %d", row.Stage, stagelabels.Actionable.Number())
			}
			if row.Simple == nil || row.Simple.Stage != simpleStageOpen {
				t.Fatalf("simple row = %+v, want Open", row.Simple)
			}
			if got := stageTrackerItemColumn(&row); got != trackerColumnOpen {
				t.Fatalf("presentation column = %d, want Open (%d)", got, trackerColumnOpen)
			}
		})
	}
}

// The consistency rule counts a stuck row that lost its control.
func TestStageTrackerNextStepUncontrolled(t *testing.T) {
	it := nextStepIssue(func(it *StageTrackerItem) { it.Stage = 18 })
	stageTrackerSetNextStep(&it, time.Now(), nextStepClaimStallTest)
	if !stageTrackerNextStepUncontrolled(it, StageTrackerSimple{Stage: simpleStageOpen}) {
		t.Fatal("a stuck row that asks nothing must be counted")
	}
	if !stageTrackerNextStepUncontrolled(it, StageTrackerSimple{NeedsDecision: true, nextStep: it.nextStep}) {
		t.Fatal("a stuck row whose decision offers nothing must be counted")
	}
	if !stageTrackerNextStepUncontrolled(it, StageTrackerSimple{NeedsDecision: true, nextStep: it.nextStep, Answer: "x"}) {
		t.Fatal("an answered row with no owner action must be counted")
	}
}

// Pressing "Let hive decide" ends in one comment and a row that reads
// differently, for every bucket.
func TestNextStepDecideOutcomes(t *testing.T) {
	const worker = "dana"
	blocked := func(it *StageTrackerItem) { it.Stage, it.Modifiers = 5, []string{modBlocked} }
	claimed := func(it *StageTrackerItem) {
		it.Stage, it.Claimant = 20, &StageTrackerClaimant{Kind: claimantKindClanker, Login: worker, Since: nextStepAgo(24 * time.Hour), Source: claimantSourceClaimLedger}
	}
	for _, tc := range []struct {
		name    string
		edit    func(*StageTrackerItem)
		mock    *repoItemDecisionMock
		claim   claims.Kind
		rule    string
		says    string
		removed string
		closes  bool
		free    bool   // the claim is gone afterwards
		column  string // the lit chevron afterwards
	}{
		{name: "blocked, its blocker closed", edit: blocked, mock: &repoItemDecisionMock{issueLabels: []string{"blocked"}, fixedIssueClosedBy: 41, priorComments: []string{"<!-- hive:blocked-on issue=testorg/testrepo#42 -->"}},
			rule: delegatedecision.RuleBlockerResolved, says: "unblocked: #42 is done", removed: "blocked", column: simpleStageActionable},
		{name: "blocked, its blocker still open", edit: blocked, mock: &repoItemDecisionMock{issueLabels: []string{"blocked"}, issueBody: "This is blocked until #42 lands."},
			rule: delegatedecision.CannotDecideRule(nextStepBlocked), says: "waiting for #42 to be done", column: simpleStageOpen},
		{name: "a dormant tracker names its event", edit: blocked, mock: &repoItemDecisionMock{issueLabels: []string{"blocked"}, priorComments: []string{`<!-- hive:blocked-on kind=owner-action reason="the first outside report" -->`}},
			rule: delegatedecision.CannotDecideRule(nextStepBlocked), says: "waiting for the first outside report", column: simpleStageOpen},
		{name: "blocked and nothing says why", edit: blocked, mock: &repoItemDecisionMock{issueLabels: []string{"blocked"}},
			rule: delegatedecision.CannotDecideRule(nextStepBlocked), says: "blocked, and nobody recorded why", column: simpleStageOpen},
		{name: "a resolved blocker on a credential issue is the owner's", edit: blocked, mock: &repoItemDecisionMock{issueTitle: "Rotate the deploy token", issueLabels: []string{"blocked"}, fixedIssueClosedBy: 41, issueBody: "Blocked on #42"},
			rule: delegatedecision.CannotDecideRule(nextStepBlocked), says: nextStepSecurityAsk, column: simpleStageOpen},
		{name: "parked on a missing permission", edit: func(it *StageTrackerItem) {
			it.Stage, it.Reason, it.Blocker = 0, "parked on a person: stage/045-needs-decision", &StageTrackerBlocker{Kind: string(blocker.CapabilityWorkflowsPermission)}
		}, mock: &repoItemDecisionMock{issueLabels: []string{"stage/045-needs-decision"}},
			rule: delegatedecision.CannotDecideRule(nextStepParked), says: "workflow", column: simpleStageOpen},
		{name: "a resolved blocker on an issue that mentions credentials", edit: blocked, mock: &repoItemDecisionMock{issueLabels: []string{"blocked"}, fixedIssueClosedBy: 41, issueBody: "Blocked on #42. The bridge holds the credentials."},
			rule: delegatedecision.RuleBlockerResolved, says: "#42 is done", removed: "blocked", column: simpleStageActionable},
		{name: "blocked past the age limit, one open blocker in two spellings", edit: func(it *StageTrackerItem) {
			blocked(it)
			it.BlockedOn, it.StageSince = []string{"testrepo#42"}, nextStepAgo(2*blockedWaitAskAfter)
		}, mock: &repoItemDecisionMock{issueLabels: []string{"blocked"}, priorComments: []string{"<!-- hive:blocked-on issue=testorg/testrepo#42 -->"}},
			rule: delegatedecision.CannotDecideRule(nextStepBlocked), says: "waiting for #42 to be done", column: simpleStageOpen},
		{name: "an instruction that mentions waiting is no blocker", edit: blocked, mock: &repoItemDecisionMock{issueLabels: []string{"blocked"}, issueBody: "If your task instructions say not to wait for CI, that applies only after the PR is open. A test waits for CI."},
			rule: delegatedecision.CannotDecideRule(nextStepBlocked), says: "blocked, and nobody recorded why", column: simpleStageOpen},
		{name: "a tracker that names no children", edit: func(it *StageTrackerItem) {
			it.Withheld = &StageTrackerWithheld{Reason: withheldReasonTracker, Short: "tracker"}
		}, rule: delegatedecision.CannotDecideRule(nextStepTracker), says: "names no child issues", column: simpleStageOpen},
		{name: "a dependency GitHub still lists, past the age limit", edit: func(it *StageTrackerItem) {
			it.Stage, it.BlockedOn, it.StageSince = 5, []string{"testorg/testrepo#42"}, nextStepAgo(2*blockedWaitAskAfter)
		}, rule: delegatedecision.CannotDecideRule(nextStepBlocked), says: "waiting for #42 to be done", column: simpleStageOpen},
		{name: "the hive's gate label", edit: func(it *StageTrackerItem) {
			it.Stage, it.Labels, it.Modifiers = 5, []string{"decision-needed"}, []string{modHold}
		}, mock: &repoItemDecisionMock{issueLabels: []string{"decision-needed"}},
			rule: delegatedecision.CannotDecideRule(nextStepGate), says: "answer it there, then release the issue", column: simpleStageOpen},
		{name: "parked on hive policy", edit: func(it *StageTrackerItem) { it.Stage, it.Reason = 0, "parked on a person: stage/045-needs-decision" },
			mock: &repoItemDecisionMock{issueTitle: "Change hive.yaml defaults", issueLabels: []string{"stage/045-needs-decision"}},
			rule: delegatedecision.CannotDecideRule(nextStepParked), says: "approve", column: simpleStageOpen},
		{name: "filtered", edit: func(it *StageTrackerItem) {
			it.Stage, it.Bucket, it.BucketReason = 5, repoWorkBucketFiltered, "meta-tracker"
		}, mock: &repoItemDecisionMock{issueLabels: []string{"meta-tracker"}},
			rule: delegatedecision.CannotDecideRule(nextStepFiltered), says: "leave it out (meta-tracker)", column: simpleStageOpen},
		{name: "worked on before", edit: func(it *StageTrackerItem) {
			it.Withheld = &StageTrackerWithheld{Reason: contributorAdmissionReasonIssueChurn, Short: "churn"}
		}, rule: delegatedecision.CannotDecideRule(nextStepRemainder), says: "say what is left, approve it to hand it out as it is, or close it", column: simpleStageOpen},
		{name: "withheld for a person", edit: func(it *StageTrackerItem) {
			it.Withheld = &StageTrackerWithheld{Reason: withheldReasonHumanOnly, Short: "owner-only"}
		}, rule: delegatedecision.CannotDecideRule(nextStepWithheld), says: "only a person can do", column: simpleStageOpen},
		{name: "waits for its author", edit: func(it *StageTrackerItem) { it.Stage = 17 },
			rule: delegatedecision.CannotDecideRule(nextStepAuthor), says: "its author has not said", column: simpleStageActionable},
		{name: "waits for triage", edit: func(it *StageTrackerItem) { it.Stage = 15 },
			rule: delegatedecision.CannotDecideRule(nextStepTriage), says: "a maintainer has not accepted it", column: simpleStageActionable},
		{name: "likely done", edit: func(it *StageTrackerItem) { it.Stage, it.Labels = 0, []string{github.LikelyDoneLabel} }, mock: &repoItemDecisionMock{issueLabels: []string{github.LikelyDoneLabel}},
			rule: delegatedecision.CannotDecideRule(nextStepLikelyDone), says: "a merged pull request may have finished it", column: simpleStageOpen},
		{name: "never placed", edit: func(it *StageTrackerItem) { it.Stage, it.Bucket = 0, "other" },
			rule: delegatedecision.CannotDecideRule(nextStepUnplaced), says: "nothing has placed it", column: simpleStageOpen},
		{name: "proposal without criteria", edit: func(it *StageTrackerItem) { it.Stage = 18 }, mock: &repoItemDecisionMock{issueTitle: "A stage ladder", issueLabels: []string{"rfc"}},
			rule: delegatedecision.CannotDecideRule(nextStepProposal), column: simpleStageActionable},
		{name: "proposal with acceptance criteria", edit: func(it *StageTrackerItem) { it.Stage = 18 }, mock: &repoItemDecisionMock{issueTitle: "A stage ladder", issueLabels: []string{"rfc"}, issueBody: "## Acceptance criteria\n- one owner per stage"},
			rule: delegatedecision.RuleProposalAccepted, says: "accepted as written", column: simpleStageActionable},
		{name: "a worker's stale claim", edit: claimed, claim: claims.KindContributor,
			rule: delegatedecision.RuleStaleClaim, says: "claim released", free: true, column: simpleStageActionable},
		{name: "a stale claim on verified work", edit: claimed, claim: claims.KindContributor, mock: &repoItemDecisionMock{issueLabels: []string{github.VerifyCloseLabel}},
			rule: delegatedecision.RuleClaimAlreadyDone, says: "already verified", closes: true, removed: "needs-reporter-confirmation", column: simpleStageClaimed},
		{name: "a stale claim whose worker waits for the owner", edit: claimed, claim: claims.KindContributor, mock: &repoItemDecisionMock{priorComments: []string{`<!-- hive:blocked-on kind=owner-action reason="publish the package" -->`}},
			rule: delegatedecision.CannotDecideRule(nextStepClaim), says: "publish the package", column: simpleStageClaimed},
		{name: "a person's stale claim", edit: claimed, claim: claims.KindHuman,
			rule: delegatedecision.CannotDecideRule(nextStepClaim), says: "dana took it", column: simpleStageClaimed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prevPath := operatorActionsPath
			operatorActionsPath = filepath.Join(t.TempDir(), "actions.json")
			t.Cleanup(func() { operatorActionsPath = prevPath })
			mock := tc.mock
			if mock == nil {
				mock = &repoItemDecisionMock{}
			}
			srv := newDelegatedServer(t, mock)
			upstreamOfTheOneRule(srv)
			if tc.claim != "" {
				l, err := claims.New("", claims.Policy{}, claims.Hooks{})
				if err != nil {
					t.Fatal(err)
				}
				// Taken a day ago and renewed every half hour since: the
				// renewals keep it alive and prove nothing.
				for ago := 24 * time.Hour; ago >= 0; ago -= 30 * time.Minute {
					l.SetNow(func() time.Time { return time.Now().Add(-ago) })
					if _, err := l.Claim(claims.Request{Repo: "testorg/testrepo", Issue: 7, Holder: worker, Kind: tc.claim, TTL: time.Hour}); err != nil {
						t.Fatal(err)
					}
				}
				l.SetNow(time.Now)
				srv.deps.IssueClaims = l
			}
			it := nextStepIssue(tc.edit)
			resp := StageTrackerResponse{Items: []StageTrackerItem{it}}
			srv.stageTrackerApplyConsistency(&resp)
			before := *resp.Items[0].Simple
			srv.stageTrackerCacheMu.Lock()
			srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = resp.Items, time.Now()
			srv.stageTrackerCacheMu.Unlock()

			w := postDelegated(t, srv, 7, "writer", `{"type":"issue"}`, nil)
			if w.Code != http.StatusOK {
				t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
			}
			job := decodeDelegatedJob(t, w)
			if job.Status != delegatedJobStatusDone || job.Decision == nil || job.Decision.Rule != tc.rule || job.Result == nil || !strings.Contains(strings.ToLower(job.Result.Outcome), strings.ToLower(tc.says)) {
				t.Fatalf("job = %+v decision=%+v result=%+v", job, job.Decision, job.Result)
			}
			if len(mock.comments) != 1 {
				t.Fatalf("want exactly one comment, got %v", mock.comments)
			}
			if c := mock.comments[0]; !strings.Contains(strings.ToLower(c), strings.ToLower(tc.says)) || strings.Contains(c, "@") || strings.ContainsAny(c, "—–") || strings.Contains(c, "/hive ") {
				t.Fatalf("comment = %q", c)
			}
			if strings.Join(mock.removed, ",") != tc.removed || (len(mock.edits) > 0) != tc.closes || len(mock.merges)+len(mock.reviews) != 0 {
				t.Fatalf("removed=%v edits=%v", mock.removed, mock.edits)
			}
			if tc.claim != "" {
				if _, held := srv.deps.IssueClaims.Lookup("testorg/testrepo", 7); held == tc.free {
					t.Fatalf("claim held=%v, want free=%v", held, tc.free)
				}
			}

			// The next read of the board: the same labels, the recorded answer.
			// Tests run the job inline, so settle it the way the live job does.
			if err := srv.operatorActions().Record("testorg/testrepo", 7, OperatorAction{Action: operatorActionLetHiveDecide, At: time.Now().UTC(), Outcome: operatorActionOutcomePending}); err != nil {
				t.Fatal(err)
			}
			srv.settleOperatorAction("testorg/testrepo", 7, &job)
			next := StageTrackerResponse{Items: []StageTrackerItem{it}}
			srv.applyOperatorActions(next.Items, time.Now())
			srv.stageTrackerApplyConsistency(&next)
			after := *next.Items[0].Simple
			if after.Stage != tc.column {
				t.Fatalf("after = %+v, want column %q", after, tc.column)
			}
			if before.Stage == after.Stage && before.Fact == after.Fact && before.Answer == after.Answer {
				t.Fatalf("the row reads the same before and after: %+v", after)
			}
			if delegatedecision.IsCannotDecide(tc.rule) {
				if !strings.Contains(strings.ToLower(after.Answer), strings.ToLower(tc.says)) || len(after.Actions) == 0 || after.Approve != "" {
					t.Fatalf("after = %+v, want the answer and the owner's own actions", after)
				}
				if slices.ContainsFunc(after.Actions, func(a StageTrackerSimpleAction) bool { return a.ID == decisionActionDelegate }) {
					t.Fatal("the same button is offered again")
				}
			} else if after.NeedsDecision || after.Fact == "" {
				t.Fatalf("after = %+v, want a moved row that asks for nothing", after)
			}
			if n := next.Consistency.ByRule[conflictRuleNextStepNoControl]; n != 0 {
				t.Fatalf("%d stuck rows without a control", n)
			}
		})
	}
}

// Asking again gives the same answer without a second comment.
func TestNextStepAnswerIsPostedOnce(t *testing.T) {
	d := delegatedecision.CannotDecide(nextStepBlocked, "blocked, and nobody recorded why")
	mock := &repoItemDecisionMock{issueLabels: []string{"blocked"}, priorComments: []string{delegatedecision.CommentBody(d, "h1", "writer")}}
	srv := newDelegatedServer(t, mock)
	resp := consistencyApply(nextStepIssue(func(it *StageTrackerItem) { it.Stage, it.Modifiers = 5, []string{modBlocked} }))
	srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = resp.Items, time.Now()
	job := decodeDelegatedJob(t, postDelegated(t, srv, 7, "writer", `{"type":"issue"}`, nil))
	if job.Decision == nil || job.Decision.Text != d.Text || len(mock.comments) != 0 {
		t.Fatalf("job=%+v comments=%v", job.Decision, mock.comments)
	}
}

// A new holder, or another reason, outruns an answer: the button is back.
func TestNextStepAnswerIsOutrun(t *testing.T) {
	it := nextStepIssue(func(it *StageTrackerItem) { it.Stage, it.Modifiers = 5, []string{modBlocked} })
	it.LastOperatorAction = &StageTrackerOperatorAction{Action: operatorActionLetHiveDecide, Outcome: operatorActionOutcomeApplied, At: time.Now(),
		Rule: delegatedecision.CannotDecideRule(nextStepTracker), Detail: "old"}
	if s := consistencyApply(it).Items[0].Simple; s.Answer != "" || !s.NeedsDecision {
		t.Fatalf("simple = %+v", s)
	}
}

// A worker who took the issue after it was released is shown as working.
func TestNextStepReleasedThenClaimed(t *testing.T) {
	it := nextStepIssue(func(it *StageTrackerItem) { it.Stage, it.StageSince = 20, nextStepAgo(time.Minute) })
	it.LastOperatorAction = &StageTrackerOperatorAction{Action: operatorActionLetHiveDecide, Outcome: operatorActionOutcomeApplied, At: time.Now().Add(-10 * time.Minute), Rule: delegatedecision.RuleStaleClaim}
	if s := consistencyApply(it).Items[0].Simple; s.Stage != simpleStageClaimed || s.Fact != "" || s.NeedsDecision {
		t.Fatalf("simple = %+v", s)
	}
}

func TestStageTrackerSimpleActionWire(t *testing.T) {
	raw, _ := json.Marshal(StageTrackerSimple{Answer: "a", Actions: []StageTrackerSimpleAction{{"hold", "Put on hold"}}})
	var got map[string]any
	_ = json.Unmarshal(raw, &got)
	if !reflect.DeepEqual(got["actions"], []any{map[string]any{"id": "hold", "label": "Put on hold"}}) {
		t.Fatalf("wire = %s", raw)
	}
}

// A board that lags behind GitHub does not send the owner to undo a block that
// is already gone.
func TestNextStepAlreadyUnblocked(t *testing.T) {
	mock := &repoItemDecisionMock{issueLabels: []string{"stage/010-actionable"}}
	srv := newDelegatedServer(t, mock)
	resp := consistencyApply(nextStepIssue(func(it *StageTrackerItem) {
		it.Stage, it.Labels, it.Modifiers = 5, []string{"blocked"}, []string{modBlocked}
	}))
	srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = resp.Items, time.Now()
	job := decodeDelegatedJob(t, postDelegated(t, srv, 7, "writer", `{"type":"issue"}`, nil))
	if job.Decision == nil || job.Decision.Rule != delegatedecision.RuleBlockerResolved || len(mock.comments)+len(mock.removed) != 0 {
		t.Fatalf("job=%+v comments=%v removed=%v", job.Decision, mock.comments, mock.removed)
	}
}

// A hold placed since the board was built stops the decision, in any of its
// spellings; the hive's own question does not.
func TestNextStepLiveHoldWins(t *testing.T) {
	for label, wantStopped := range map[string]bool{"hold": true, "hive-pause/h1": true, "do-not-merge": true, "decision-needed": false} {
		srv := newDelegatedServer(t, &repoItemDecisionMock{})
		resp := consistencyApply(nextStepIssue(func(it *StageTrackerItem) { it.Stage, it.Modifiers = 5, []string{modBlocked} }))
		srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = resp.Items, time.Now()
		_, asks := srv.nextStepRowFor(delegatedecision.Input{Repo: "testorg/testrepo", Number: 7, Kind: delegatedecision.KindIssue, Labels: []string{"blocked", label}})
		if asks == wantStopped {
			t.Errorf("%s: asks=%v", label, asks)
		}
	}
}

// A churned issue its own lane already asks about keeps that ask, and is not
// counted as a row without a control.
func TestNextStepYieldsToTheChurnAsk(t *testing.T) {
	it := nextStepIssue(func(it *StageTrackerItem) {
		it.issueChurnReason, it.NeedsHuman, it.WaitingOnYou, it.WaitKind = "3 merged pull requests", true, true, waitKindOther
		it.Withheld = &StageTrackerWithheld{Reason: contributorAdmissionReasonIssueChurn, Short: "churn"}
	})
	it.DecisionNeeded = decisionForIssueChurn(it, false)
	resp := consistencyApply(it)
	s := resp.Items[0].Simple
	if !s.NeedsDecision || s.nextStep != nil || s.Approve == "" || resp.Consistency.ByRule[conflictRuleNextStepNoControl] != 0 {
		t.Fatalf("simple = %+v, consistency = %+v", s, resp.Consistency)
	}
}

// One worker finding is one ask, with the worker's words kept whole.
func TestNextStepYieldsToAWorkerFinding(t *testing.T) {
	it := nextStepIssue(func(it *StageTrackerItem) {
		it.Withheld = &StageTrackerWithheld{Reason: withheldReasonHumanOnly, Short: "owner-only"}
		it.workerFinding = "A worker says this issue is blocked: the key is missing"
	})
	s := consistencyApply(it).Items[0].Simple
	if !s.NeedsDecision || s.nextStep != nil || s.Why != simpleWhyWorker || s.WhyFull != it.workerFinding {
		t.Fatalf("simple = %+v, want the worker's sentence alone", s)
	}
}

// A row the hive just moved keeps the words of that move over the general
// fact of a recorded decision.
func TestNextStepMoveKeepsItsOwnFact(t *testing.T) {
	it := nextStepIssue(func(it *StageTrackerItem) {
		it.decisionRecorded = true
		it.LastOperatorAction = &StageTrackerOperatorAction{Action: operatorActionLetHiveDecide, Rule: delegatedecision.RuleBlockerResolved, Outcome: operatorActionOutcomeApplied, At: time.Now()}
	})
	if s := consistencyApply(it).Items[0].Simple; s.Fact != nextStepMoves[delegatedecision.RuleBlockerResolved].fact {
		t.Fatalf("simple = %+v, want the move's own fact", s)
	}
}

// The preview of an answer the hive cannot act on does not promise to do it.
func TestNextStepPlanNamesWhatThePressDoes(t *testing.T) {
	srv := newDelegatedServer(t, &repoItemDecisionMock{})
	resp := consistencyApply(nextStepIssue(func(it *StageTrackerItem) { it.Stage = 17 }))
	srv.stageTrackerCache.items, srv.stageTrackerCache.generatedAt = resp.Items, time.Now()
	var plan delegatedDecisionPlan
	in := delegatedecision.Input{Repo: "testorg/testrepo", Number: 7, Kind: delegatedecision.KindIssue}
	if !srv.nextStepPlan(context.Background(), &plan, in, srv.delegatedCommentsOnce(context.Background(), in.Repo, in.Number)) {
		t.Fatal("the early-stage rule did not answer")
	}
	if plan.Primary != nextStepSayButton || plan.Cannot {
		t.Fatalf("plan = %+v, want the button to say what it does and still record the answer", plan)
	}
}

// A comment that names more blockers than one decision reads is not worked
// through, and never lifts the block.
func TestNextStepBoundsTheBlockersItReads(t *testing.T) {
	var refs strings.Builder
	for n := 0; n <= nextStepBlockersMax; n++ {
		refs.WriteString(github.BlockedOnMarker("testorg/testrepo", 1000+n) + "\n")
	}
	row := nextStepIssue(func(it *StageTrackerItem) { it.Stage, it.Modifiers = 5, []string{modBlocked} })
	cannot := func(ask string) nextStepDecision {
		return nextStepDecision{Decision: delegatedecision.CannotDecide(nextStepBlocked, ask)}
	}
	srv := newDelegatedServer(t, &repoItemDecisionMock{})
	d, err := srv.decideNextStepBlocked(context.Background(), row, delegatedecision.Input{Repo: "testorg/testrepo", Number: 7}, []string{refs.String()}, time.Now(), cannot)
	if err != nil || d.liftBlocked || !strings.Contains(d.Text, "names 21 blockers") {
		t.Fatalf("decision = %+v, err = %v", d, err)
	}
}

// The dashboard's list of rules whose outcome is one sentence matches
// delegatedecision.IsEarlyStageRule.
func TestEarlyStageRulesMatchTheSimpleView(t *testing.T) {
	src, err := os.ReadFile("static-src/js/tracker-row-simple.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`STAGE_TRACKER_SIMPLE_SENTENCE_RE = /(.+)/;`).FindSubmatch(src)
	if m == nil {
		t.Fatal("STAGE_TRACKER_SIMPLE_SENTENCE_RE not found")
	}
	js := regexp.MustCompile(string(m[1]))
	rules := []string{delegatedecision.CannotDecideRule(nextStepBlocked), "default-approve", "hive-policy"}
	for _, e := range delegatedecision.Glossary() {
		rules = append(rules, e.Slug)
	}
	for _, rule := range rules {
		if js.MatchString(rule) != delegatedecision.IsEarlyStageRule(rule) {
			t.Errorf("%q: the Simple view and IsEarlyStageRule disagree", rule)
		}
	}
}

// The answered blocked row offers "Unblock": pressing it lifts `blocked`, not
// only records an approval, and the row reads unblocked only while the label
// it lifted is what the board still shows.
func TestNextStepUnblockLiftsTheLabel(t *testing.T) {
	prevPath := operatorActionsPath
	operatorActionsPath = filepath.Join(t.TempDir(), "actions.json")
	t.Cleanup(func() { operatorActionsPath = prevPath })
	if got := nextStepOwnerActions(nextStepBlocked)[0]; got.ID != decisionActionApprove || got.Label != "Unblock" {
		t.Fatalf("blocked owner action = %+v", got)
	}
	mock := &repoItemDecisionMock{issueLabels: []string{"blocked"}}
	srv := newRepoItemDecisionServer(t, mock)
	body, _ := json.Marshal(map[string]any{"items": []map[string]any{{"repo": "testorg/testrepo", "kind": "issue", "number": 7, "stage": 5,
		"labels": []string{"blocked"}, "simple": map[string]any{"needs_decision": true}}}})
	srv.status = &StatusPayload{}
	srv.stageTrackerCacheMu.Lock()
	srv.stageTrackerCache.body, srv.stageTrackerCache.generatedAt = body, time.Now()
	srv.stageTrackerCacheMu.Unlock()

	w := postRepoItemDecision(t, srv, 7, "writer", `{"decision":"approve"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
	resp := decodeDecisionResponse(t, w.Body.Bytes())
	if resp.Result == nil || !strings.Contains(resp.Result.Outcome, "parking labels lifted") {
		t.Fatalf("result = %+v", resp.Result)
	}
	mock.mu.Lock()
	removed := strings.Join(mock.removed, ",")
	mock.mu.Unlock()
	if removed != "blocked" {
		t.Fatalf("removed = %q, want blocked", removed)
	}

	approved := &StageTrackerOperatorAction{Action: operatorActionApprove, Outcome: operatorActionOutcomeApplied, At: time.Now()}
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		fact string
	}{
		{"the lifted label", func(it *StageTrackerItem) {
			it.Stage, it.Labels, it.Modifiers = 5, []string{"blocked"}, []string{modBlocked}
		}, "unblocked"},
		// An approval lifts no dependency GitHub lists: the row goes on
		// waiting for it, and asks again only past the age limit.
		{"a dependency GitHub lists", func(it *StageTrackerItem) { it.Stage, it.BlockedOn = 5, []string{"testorg/testrepo#42"} }, simpleFactBlocked},
		{"a dependency GitHub lists, past the age limit", func(it *StageTrackerItem) {
			it.Stage, it.BlockedOn, it.StageSince = 5, []string{"testorg/testrepo#42"}, nextStepAgo(2*blockedWaitAskAfter)
		}, simpleFactBlocked},
		{"a withheld issue", func(it *StageTrackerItem) {
			it.Withheld = &StageTrackerWithheld{Reason: withheldReasonHumanOnly, Short: "owner-only"}
		}, ""},
	} {
		it := nextStepIssue(tc.edit)
		it.LastOperatorAction = approved
		s := consistencyApply(it).Items[0].Simple
		if s.Fact != tc.fact || (tc.fact != "unblocked" && tc.name != "a dependency GitHub lists") != s.NeedsDecision {
			t.Errorf("%s: simple = %+v, want fact %q", tc.name, s, tc.fact)
		}
		if tc.name == "a withheld issue" && s.Approve != "" {
			t.Errorf("%s: Approve offered where it moves nothing: %+v", tc.name, s)
		}
	}
}

func TestNextStepBlockedAnswerIsAClause(t *testing.T) {
	for in, want := range map[string]string{"Waiting for #42 to be done.": "waiting for #42 to be done", "": "blocked, and nobody recorded why"} {
		if got := nextStepBlockedAnswer(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
