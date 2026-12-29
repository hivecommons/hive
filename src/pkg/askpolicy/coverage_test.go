package askpolicy

import (
	"context"
	"strings"
	"testing"
	"time"
)

// Every reason the table knows states a fact, and no reason alone asks.
func TestEveryKnownReasonStatesAFactAndNeverAsksAlone(t *testing.T) {
	reasons := []string{}
	for reason := range reasonMeanings {
		reasons = append(reasons, reason)
	}
	for _, p := range reasonPrefixes {
		reasons = append(reasons, p.prefix+"detail")
	}
	for _, reason := range reasons {
		if !ReasonKnown(reason) {
			t.Errorf("%q is in the table and unknown", reason)
		}
		// A head with red CI is never ready, so nothing here may ask, except
		// the asks that stand ahead of readiness: a workflow-run approval, a
		// read failure, a security flag and a trust hold.
		f := ApplyReason(Facts{Kind: KindPR, Author: TrustHive, CI: CIRed}, reason)
		if ask := Decide(f); ask != nil && !ask.RunApproval && f.Unreadable == "" && !f.SentinelFlag && !f.AuthorHold {
			t.Errorf("reason %q asked on a red head: %+v", reason, ask)
		}
		o := Resolve(f, nil)
		if o.State == "" || (o.Line() == "" && o.State != StateHeld && o.State != StateDone) {
			t.Errorf("reason %q resolves to nothing: %+v", reason, o)
		}
	}
	// A caller's own facts are kept.
	f := ApplyReason(Facts{Kind: KindPR, Author: TrustTrusted, MergeKind: MergeKindPolicy, OwnerOnlyStep: "mine", SecurityReviewRequiresPerson: true}, "author-permission-missing")
	f = ApplyReason(f, "human-merge-path")
	f = ApplyReason(f, "no-app-bot-login")
	f = ApplyReason(f, "reviewer-verdict:requires_human")
	if f.Author != TrustTrusted || f.MergeKind != MergeKindPolicy || f.OwnerOnlyStep != "mine" || f.ReviewRequiresPerson {
		t.Fatalf("ApplyReason overwrote a caller's fact: %+v", f)
	}
}

func TestLimitsAndLines(t *testing.T) {
	var zero Limits
	for _, k := range StepKinds {
		limit, unbounded := zero.Of(k)
		if !unbounded && limit <= 0 {
			t.Errorf("step %q has no bound and is not unbounded", k)
		}
		if line := StepLine(Step{Kind: k, Why: "why"}); !strings.Contains(line, "why") {
			t.Errorf("StepLine(%q) = %q", k, line)
		}
		if line := StepLine(Step{Kind: k}); line == "" {
			t.Errorf("StepLine(%q) with no reason is empty", k)
		}
	}
	if line := StepLine(Step{Why: "only the reason"}); line != "only the reason" {
		t.Fatalf("StepLine with no step = %q", line)
	}
	if zero.blockerWait(false) != DefaultBlockerWait || zero.blockerWait(true) != DefaultOutsideEventWait {
		t.Fatal("zero limits must mean the defaults")
	}
	set := Limits{BlockerWait: time.Hour, OutsideEventWait: 2 * time.Hour}
	if set.blockerWait(false) != time.Hour || set.blockerWait(true) != 2*time.Hour {
		t.Fatal("set limits must be used")
	}
	// Settings with zero limits still bound every step.
	bare := Settings{SecurityReviewAsks: true}
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	if step := bare.NextStep(Facts{Kind: KindIssue, BlockedOn: "#1", WaitingSince: now.Add(-20 * 24 * time.Hour), Now: now}, nil); step.Kind != StepRecheckDependency {
		t.Fatalf("zero limits, 20 days on a blocker: %+v", step)
	}
	if (Facts{}).now().IsZero() {
		t.Fatal("facts with no time read now")
	}
	if !KnownMergeKind(MergeKindForwardMerge) || KnownMergeKind("nope") {
		t.Fatal("KnownMergeKind")
	}
	if got := (OwnerWait{What: " set the secret "}).Line(); got != OwnerWaitPrefix+"set the secret" {
		t.Fatalf("OwnerWait.Line = %q", got)
	}
	if got := (Stuck{Obstacle: "CI is red"}).Line(); got != "Stuck: CI is red" {
		t.Fatalf("Stuck.Line with nothing tried = %q", got)
	}
	if (Outcome{}).Line() != "" {
		t.Fatal("an empty outcome has no line")
	}
}

func TestOutcomeFiltersAndGrants(t *testing.T) {
	moving := Resolve(readyPR(TrustHive), nil)
	asks := Resolve(readyPR(TrustUntrusted), nil)
	outside := Resolve(Facts{Kind: KindIssue, BlockedOn: "#2"}, nil)
	stuck := Resolve(Facts{Kind: KindIssue, WorkerFailed: true}, Tried{StepRedispatch: 99, StepEscalate: 99})
	for _, tc := range []struct {
		o      Outcome
		filter string
	}{{moving, FilterMoving}, {asks, FilterWaitingForYou}, {outside, FilterWaitingOutside}, {stuck, FilterStuck}} {
		for _, f := range []string{FilterMoving, FilterWaitingForYou, FilterWaitingOutside, FilterStuck, "nothing"} {
			if got := tc.o.Filter(f); got != (f == tc.filter) {
				t.Errorf("outcome %q under filter %q = %v", tc.o.State, f, got)
			}
		}
	}
	if Delegable(nil) || Delegable(&Ask{Kind: AskPRSecurity}) || !Delegable(&Ask{Kind: AskIssueChoice}) {
		t.Fatal("Delegable")
	}
	if _, ok := GrantFrom(context.Background()); ok {
		t.Fatal("a bare context carries no grant")
	}
	ctx := WithGrant(context.Background(), Grant{Source: GrantSourcePerson})
	if g, ok := GrantFrom(ctx); !ok || g.Source != GrantSourcePerson || g.Ask != nil {
		t.Fatalf("grant = %+v %v", g, ok)
	}
	for _, source := range []string{GrantSourceRule, GrantSourceStageWriter, GrantSourceMigration} {
		if source == "" {
			t.Fatal("a grant source has no name")
		}
	}
	if len(CommentCommands) != 5 || len(ChevronStages) != 7 {
		t.Fatalf("commands %v stages %v", CommentCommands, ChevronStages)
	}
	if got := OnlySharedCIFailures([]SharedCIFailureCheck{{Check: ""}, {Check: " "}}, map[string]int{"x": 3}); got != "" {
		t.Fatalf("a head with no named red check waits on nothing shared: %q", got)
	}
	if _, ok := VerbOf("decide:adopt"); ok {
		t.Fatal("a deprecated action has no verb")
	}
}

func TestParkedIsCountedAsWaitingForYou(t *testing.T) {
	h := Summarise([]Outcome{{State: StateParked}, Resolve(readyPR(TrustHive), nil)})
	if h.Parked != 1 || h.WaitingForYou != 1 || h.Moving != 1 || !strings.Contains(h.Line, "still parked 1") {
		t.Fatalf("health = %+v", h)
	}
	if !(Outcome{State: StateParked}).Filter(FilterWaitingForYou) {
		t.Fatal("a parked row is in the waiting-for-you filter")
	}
	ctx := WithIntent(context.Background(), Intent{Producer: "p", Facts: Facts{Kind: KindIssue}})
	if got, ok := IntentFrom(ctx); !ok || got.Producer != "p" {
		t.Fatalf("intent = %+v %v", got, ok)
	}
	if _, ok := IntentFrom(context.Background()); ok {
		t.Fatal("a bare context carries no intent")
	}
}
