package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// laneRow is the row of a reviewed, green pull request with a lane's record
// read the way the build reads it.
func laneRow(reason string, rec stagelabels.Record) StageTrackerItem {
	it := consistencyPR(50, "passing", reviewStateApproved)
	it.CIActivity.ChecksPassed, it.CIActivity.ChecksTotal = 90, 90
	it.Author, it.Reason = "sam", reason
	stageTrackerSetMergeKinds(&it, github.PullRequest{HeadSHA: it.Head}, nil, nil, "", rec)
	return it
}

// hivecommons/hive#27976 on 2026-12-29: approved, admitted by the merge lane
// and waiting for a refresh slot, and the row asked the owner to decide on an
// "outside contributor". The row reads the lane's own answer.
func TestARowTheLaneAdmittedWaitsItsTurnAndAsksNothing(t *testing.T) {
	now := time.Now()
	admitted := stagelabels.Record{LaneAuthorHead: consistencyHead, LaneAuthorLane: "trusted-author", LaneAuthorAt: now}
	for _, mode := range ruleModes {
		for _, reason := range []string{"base-refresh:refresh-slots-in-use", "base-refresh:merge-guard"} {
			s := settledRow(mode, now, laneRow(reason, admitted))
			if s.NeedsDecision || s.Approve != "" || s.Outcome == nil || s.Outcome.State != string(askpolicy.StateMoving) {
				t.Errorf("%s, %s: %+v, want no ask", mode, reason, s)
			}
			if s.Stage != simpleStageMerge || s.Fact != simpleFactTrainSlot {
				t.Errorf("%s, %s: %s, %q; want the merge queue, waiting its turn", mode, reason, s.Stage, s.Fact)
			}
			if s.Surface == nil || len(s.Surface.Buttons) != 0 {
				t.Errorf("%s, %s: surface %+v, want no buttons", mode, reason, s.Surface)
			}
		}
	}

	// Without the lane's word on this head the author is an outsider's still.
	other, stale := admitted, admitted
	other.LaneAuthorHead = "another-head"
	stale.LaneAuthorAt = now.Add(-2 * stagelabels.LaneAuthorMaxAge)
	for name, rec := range map[string]stagelabels.Record{"no lane accepted the author": {}, "accepted on another head": other, "not renewed": stale} {
		for _, mode := range ruleModes {
			wantWholeAsk(t, name+", "+mode, settledRow(mode, now, laneRow("untrusted-author-role", rec)), "outside contributor")
		}
	}

	// An accepted author does not answer a security flag.
	for _, mode := range ruleModes {
		flagged := laneRow("sentinel-decision", admitted)
		flagged.SentinelAlert = true
		wantWholeAsk(t, "security flag, "+mode, settledRow(mode, now, flagged), "ecurity")
	}
}

// hivecommons/hive#27930: the security review wants a person. Its "sign-off"
// was read as a missing commit sign-off, so the rule sent the pull request
// back to its author and the row said nothing the owner could use.
func TestASecurityReviewThatWantsAPersonIsNotAMissingSignOff(t *testing.T) {
	now := time.Now()
	it := laneRow("reviewer-verdict:requires_human", stagelabels.Record{LaneAuthorHead: consistencyHead, LaneAuthorLane: "contributor-lane", LaneAuthorAt: now})
	it.Stage, it.NeedsHuman = trackerNumberNeedsDecision, true
	it.ReviewActivity = consistencyActivity(reviewStateHumanDecision)
	it.ReviewActivity.PerspectivesDone, it.ReviewActivity.PerspectivesTotal = 5, 5
	it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: reviewPerspectiveSecurity, Verdict: reviewVerdictRequiresHuman}}
	it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonReview}}
	it.MergeBlocker = stageTrackerMergeBlockerFor(it)
	if it.MergeBlocker == nil || it.MergeBlocker.Kind != mergeBlockerSignOff {
		t.Fatalf("blocker = %+v, want the reviewer's sign-off", it.MergeBlocker)
	}
	if f := stageTrackerAskFacts(it); f.SignOffMissing {
		t.Fatal("the reviewer's sign-off reads as a missing commit sign-off")
	}
	for _, mode := range ruleModes {
		s := settledRow(mode, now, it)
		if !s.NeedsDecision || !s.Security || s.Why == "" || s.Surface == nil || len(s.Surface.Buttons) == 0 {
			t.Errorf("%s: %+v, want the security question with its buttons", mode, s)
		}
		if s.Outcome == nil || s.Outcome.Ask != string(askpolicy.AskPRSecurity) {
			t.Errorf("%s: outcome %+v, want the security ask", mode, s.Outcome)
		}
	}
	// A commit that really lacks its sign-off is still the author's.
	unsigned := laneRow("dco-missing", stagelabels.Record{})
	if f := stageTrackerAskFacts(unsigned); !f.SignOffMissing {
		t.Fatal("dco-missing no longer reads as a missing commit sign-off")
	}
}

// The owner's three rows on 2026-12-29 (hivecommons/hive#27870, #27926 and
// #27930): each pull request stood under its issue, whose row is the one the
// page shows. The pull request was parked and had its reason and buttons; the
// issue's row read "Review · passed" with neither.
func TestAnIssueRowCarriesItsPullRequestsWholeAsk(t *testing.T) {
	parked := laneRow("label:needs-human", stagelabels.Record{LaneAuthorHead: consistencyHead, LaneAuthorAt: time.Now()})
	parked.Stage, parked.Labels, parked.NeedsHuman, parked.WaitingOnYou = trackerNumberNeedsDecision, []string{"needs-human"}, true, true
	parked.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}, Actions: []string{decisionActionApprove}}
	parked.DecisionNeeded = &StageTrackerDecision{Question: "A person must decide (marked needs-human). Approve, give direction, or close?", BlockerReason: "label:needs-human",
		Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, "")}}
	outsider := laneRow("", stagelabels.Record{})
	for name, pr := range map[string]StageTrackerItem{"parked": parked, "asking": outsider} {
		issue := StageTrackerItem{Repo: pr.Repo, Number: 3, Kind: "issue", Stage: stagelabels.CoveredByPR.Number(),
			LinkedPRs: []StageTrackerLinkedPR{{Number: pr.Number, Head: pr.Head, State: "open", DrawnUnder: 3}}}
		for _, items := range [][]StageTrackerItem{{issue, pr}, {pr, issue}} {
			for _, mode := range ruleModes {
				resp := settledRows(mode, time.Now(), items...)
				var row, own StageTrackerSimple
				for _, it := range resp.Items {
					if it.Kind == "issue" {
						row = *it.Simple
					} else {
						own = *it.Simple
					}
				}
				if !own.NeedsDecision || own.Why == "" || own.Surface == nil || len(own.Surface.Buttons) == 0 {
					t.Fatalf("%s, %s: the pull request's row is %+v, want an ask", name, mode, own)
				}
				if row.PR != pr.Number || !row.NeedsDecision || row.Why != own.Why || row.Approve != own.Approve || row.Surface == nil || len(row.Surface.Buttons) != len(own.Surface.Buttons) {
					t.Errorf("%s, %s: the issue's row is %+v, want its pull request's: %+v", name, mode, row, own)
				}
			}
		}
	}
}

func settledRows(mode string, now time.Time, items ...StageTrackerItem) StageTrackerResponse {
	cfg := &config.Config{}
	cfg.Decisions.OneRule = &config.OneRuleConfig{Mode: mode}
	resp := StageTrackerResponse{GeneratedAt: now, Items: append([]StageTrackerItem(nil), items...)}
	(&Server{deps: &Dependencies{Config: cfg}}).stageTrackerApplyConsistency(&resp)
	return resp
}
