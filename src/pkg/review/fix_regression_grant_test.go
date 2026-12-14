package review

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/outputschema"
)

// Danathar/goodreads-mcp#546 (hivecommons/hive#23643): the 6th fix attempt
// closed the finding it was kicked for, and the review of the head it pushed
// found a regression that attempt introduced, with the fix spelled out.
const (
	regressionRepo     = "acme/hive"
	regressionNumber   = 7
	regressionFixHead  = "b997c83" // the head attempt 6 was kicked for
	regressionHead     = "0fe670f" // the head attempt 6 pushed
	regressionEarlier  = "heredoc body is not checked for denied commands"
	regressionNewTitle = "_simple_commands stack pops on any ')' operator"
	regressionNewFix   = "Refused at base b997c83 and allowed at head 0fe670f. Make the stack aware of case/esac. Add denied rows for both commands."
)

func regressionFinding(p Perspective, title, summary string) PerspectiveFinding {
	return PerspectiveFinding{Perspective: p, Finding: outputschema.Finding{Title: title, Severity: outputschema.SeverityHigh, Summary: summary}}
}

func regressionAggregate(head string, findings ...PerspectiveFinding) Aggregate {
	return Aggregate{Repo: regressionRepo, Number: regressionNumber, HeadSHA: head, Verdict: VerdictChangesRequested, FixCycle: true,
		HiveAuthoredKnown: true, HiveAuthored: true, Findings: findings}
}

// regressionState records six delivered fix attempts, the last one kicked
// for regressionFixHead.
func regressionState(dispatched time.Time) DispatchState {
	var st DispatchState
	for n := 1; n <= escalation.MaxReEngagements; n++ {
		head := fmt.Sprintf("head%d", n)
		if n == escalation.MaxReEngagements {
			head = regressionFixHead
		}
		st.FixAttempts = append(st.FixAttempts, FixAttempt{Repo: regressionRepo, Number: regressionNumber, HeadSHA: head, Agent: DefaultFixerAgent, Attempts: n, Dispatched: dispatched.Add(time.Duration(n) * time.Minute)})
	}
	return st
}

func regressionArtifact(cur Aggregate) Artifact {
	earlier := regressionAggregate(regressionFixHead, regressionFinding(PerspectiveCorrectness, regressionEarlier, "Add the heredoc body to the denied-command scan."))
	return Artifact{Items: []Aggregate{earlier, cur}}
}

func hasExhaustedExclusion(plan DispatchPlan) bool {
	for _, e := range plan.FixExclusions {
		if e.Reason == FixDispatchExcludedAttemptsExhausted {
			return true
		}
	}
	return false
}

func TestRegressionIntroducedByLastAttemptEarnsOneFocusedFix(t *testing.T) {
	dispatched := time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)
	state := regressionState(dispatched)
	artifact := regressionArtifact(regressionAggregate(regressionHead, regressionFinding(PerspectiveSecurity, regressionNewTitle, regressionNewFix)))
	opts := fixGateOpts(false)
	opts.Now = dispatched.Add(time.Hour)

	status := FixDispatchStatusFor(state, regressionRepo, regressionNumber, regressionHead)
	if !status.Exhausted() {
		t.Fatalf("status = %+v, want exhausted before the grant", status)
	}
	if granted := status.WithRegressionGrant(state, artifact, regressionRepo, regressionNumber, regressionHead); granted.Exhausted() {
		t.Fatalf("status with the grant = %+v, want fixable so the PR is not parked or re-authored", granted)
	}

	plan := PlanDispatch([]PullRequest{dispatchPR(regressionHead)}, artifact, state, opts)
	if hasExhaustedExclusion(plan) || len(plan.FixKicks) != 1 {
		t.Fatalf("kicks = %+v exclusions = %+v, want one granted fix", plan.FixKicks, plan.FixExclusions)
	}
	msg := plan.FixKicks[0].Message
	for _, want := range []string{RegressionFixReason, regressionNewTitle, "Make the stack aware of case/esac", "Hive-Fix-Attempt: 7/7"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("granted fix prompt lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, regressionEarlier) {
		t.Fatalf("granted fix prompt carries the closed earlier finding:\n%s", msg)
	}
	if last := plan.State.Fixes[len(plan.State.Fixes)-1]; last.Attempts != escalation.MaxReEngagements+RegressionGrantAttempts {
		t.Fatalf("granted fix recorded as attempt %d, want %d", last.Attempts, escalation.MaxReEngagements+RegressionGrantAttempts)
	}

	// The granted attempt pushed a head whose review finds something new
	// again: the grant is spent, so it parks.
	spent := state
	spent.FixAttempts = append(append([]FixAttempt(nil), state.FixAttempts...), FixAttempt{Repo: regressionRepo, Number: regressionNumber, HeadSHA: regressionHead, Agent: DefaultFixerAgent, Attempts: escalation.MaxReEngagements + 1, Dispatched: opts.Now})
	next := regressionAggregate("a1b2c3d", regressionFinding(PerspectiveCorrectness, "esac row matches too eagerly", "Use the word boundary the base used."))
	spentArtifact := Artifact{Items: append(artifact.Items, next)}
	plan = PlanDispatch([]PullRequest{dispatchPR("a1b2c3d")}, spentArtifact, spent, opts)
	if len(plan.FixKicks) != 0 || !hasExhaustedExclusion(plan) {
		t.Fatalf("after the grant: kicks = %+v exclusions = %+v, want exhausted", plan.FixKicks, plan.FixExclusions)
	}
	if s := FixDispatchStatusFor(spent, regressionRepo, regressionNumber, "a1b2c3d").WithRegressionGrant(spent, spentArtifact, regressionRepo, regressionNumber, "a1b2c3d"); !s.Exhausted() {
		t.Fatalf("status after the grant = %+v, want exhausted", s)
	}
}

func TestRegressionGrantRefusedHeadsStillPark(t *testing.T) {
	dispatched := time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC)
	newFinding := regressionFinding(PerspectiveSecurity, regressionNewTitle, regressionNewFix)
	for _, tc := range []struct {
		name  string
		cur   Aggregate
		state func(DispatchState) DispatchState
	}{
		{
			name: "review repeats the earlier unfixed finding",
			cur:  regressionAggregate(regressionHead, newFinding, regressionFinding(PerspectiveCorrectness, "  Heredoc body is NOT checked for denied commands", "Add the heredoc body to the scan.")),
		},
		{
			name: "blocking summary says the earlier finding is still present",
			cur: func() Aggregate {
				a := regressionAggregate(regressionHead, newFinding)
				a.BlockSummaries = []string{"correctness: the heredoc bypass is still present at the new head"}
				return a
			}(),
		},
		{
			name: "new finding names no concrete fix",
			cur:  regressionAggregate(regressionHead, regressionFinding(PerspectiveSecurity, "parser looks fragile", "Something about the parser seems off.")),
		},
		{
			name: "review blocks with no structured finding",
			cur:  regressionAggregate(regressionHead),
		},
		{
			name: "last attempt was kicked for this same head",
			cur:  regressionAggregate(regressionHead, newFinding),
			state: func(st DispatchState) DispatchState {
				st.FixAttempts[len(st.FixAttempts)-1].HeadSHA = regressionHead
				return st
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := regressionState(dispatched)
			if tc.state != nil {
				state = tc.state(state)
			}
			artifact := regressionArtifact(tc.cur)
			opts := fixGateOpts(false)
			opts.Now = dispatched.Add(time.Hour)
			plan := PlanDispatch([]PullRequest{dispatchPR(regressionHead)}, artifact, state, opts)
			if len(plan.FixKicks) != 0 || !hasExhaustedExclusion(plan) {
				t.Fatalf("kicks = %+v exclusions = %+v, want exhausted", plan.FixKicks, plan.FixExclusions)
			}
			if s := FixDispatchStatusFor(state, regressionRepo, regressionNumber, regressionHead).WithRegressionGrant(state, artifact, regressionRepo, regressionNumber, regressionHead); !s.Exhausted() {
				t.Fatalf("status = %+v, want exhausted", s)
			}
		})
	}
}
