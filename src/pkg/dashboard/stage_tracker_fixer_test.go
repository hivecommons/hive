package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/evidence"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#15744: a hive PR the fix dispatcher refuses must not
// read "Fixing · @bot" at 070, and at 085 its lead answer is Re-author.

func TestStageTrackerApplyFixerStatusExhausted(t *testing.T) {
	exhausted := review.FixDispatchStatus{Reason: review.FixDispatchExcludedAttemptsExhausted, Attempts: 6}
	base := func() StageTrackerItem {
		return StageTrackerItem{
			Repo: "hivecommons/hive", Number: 15308, Kind: "pr", Stage: trackerNumberFixing,
			Caption:    "Fixing",
			Modifiers:  []string{modNeedsRebase},
			StageActor: &StageTrackerActor{Kind: StageActorHive, Login: "hivecommons-hive[bot]"},
		}
	}

	it := base()
	stageTrackerApplyFixerStatus(&it, exhausted, nil)
	if !strings.HasPrefix(it.Caption, "Remediation paused — fixer gave up after 6 attempts") || !strings.Contains(it.Caption, "conflicting with the base branch") {
		t.Fatalf("caption = %q", it.Caption)
	}
	if it.StageActor.Kind != StageActorNone || it.StageActor.Login != "" || it.Actor != "maintainer" {
		t.Fatalf("actor = %+v (row actor %q)", it.StageActor, it.Actor)
	}

	// A worker on the PR means a fix really is running: leave the row alone.
	busy := base()
	workers := map[string]stageTrackerWorker{"hivecommons/hive#15308": {}}
	stageTrackerApplyFixerStatus(&busy, exhausted, workers)
	if busy.Caption != "Fixing" || busy.StageActor.Kind != StageActorHive {
		t.Fatalf("busy row changed: %q %+v", busy.Caption, busy.StageActor)
	}

	// Active / not-excluded dispatch: unchanged.
	active := base()
	stageTrackerApplyFixerStatus(&active, review.FixDispatchStatus{Active: true, Agent: "claude"}, nil)
	if active.Caption != "Fixing" || active.StageActor.Kind != StageActorHive {
		t.Fatalf("active row changed: %q %+v", active.Caption, active.StageActor)
	}

	// Off the fixing stage: unchanged.
	parked := base()
	parked.Stage = trackerNumberNeedsDecision
	stageTrackerApplyFixerStatus(&parked, exhausted, nil)
	if parked.Caption != "Fixing" {
		t.Fatalf("085 row changed: %q", parked.Caption)
	}
}

func TestStageTrackerFixerExhaustedCaption(t *testing.T) {
	if got := stageTrackerFixerExhaustedCaption(6, "tests fail on arm64\nsecond line"); got != "fixer gave up after 6 attempts — tests fail on arm64" {
		t.Fatalf("caption = %q", got)
	}
	if got := stageTrackerFixerExhaustedCaption(3, ""); got != "fixer gave up after 3 attempts" {
		t.Fatalf("caption = %q", got)
	}
}

// The hive re-authors its own exhausted PR by itself, so the 085 card on a
// hive-authored PR never offers "re-author": Give direction leads, close
// reads "not planned". A contributor's PR (adopted in place) is covered by
// TestDecisionForPRFixerExhaustedContributorLeadsWithApprove.
func TestDecisionForPRFixerExhaustedNoReauthorOnHivePR(t *testing.T) {
	it := StageTrackerItem{
		Repo: "hivecommons/hive", Number: 15308, Kind: "pr", Stage: trackerNumberNeedsDecision,
		AuthorKind: authorKindHive,
		Reason:     stagelabels.FixerExhaustedReason(6),
	}
	d := decisionForPR(it, &review.Aggregate{HumanSummaries: []string{"tests fail on arm64"}}, "", false)
	if d == nil || !strings.Contains(d.Question, "6 attempts") || !strings.Contains(d.Question, "tests fail on arm64") || strings.Contains(d.Question, "Re-author") {
		t.Fatalf("decision = %+v", d)
	}
	if len(d.Options) == 0 || d.Options[0].Action != decisionActionDirection || !d.Options[0].Lead || !d.Options[0].Enabled {
		t.Fatalf("lead option = %+v", d.Options)
	}
	var sawClose bool
	for i, o := range d.Options {
		if o.Action == "decide:re-author" || o.Action == decisionActionAdopt {
			t.Fatalf("hive-authored PR offered %q at %d: %+v", o.Action, i, d.Options)
		}
		if o.Action == decisionActionDirection && i != 0 {
			t.Fatalf("duplicate direction option at %d: %+v", i, d.Options)
		}
		if o.Action == decisionActionCloseWontfix {
			sawClose = true
			if i == 0 || o.Lead || o.Label != "Close as not planned" {
				t.Fatalf("close option = %+v at %d", o, i)
			}
		}
	}
	if !sawClose {
		t.Fatalf("no close-as-not-planned option: %+v", d.Options)
	}
}

// A contributor's PR the hive adopted in place parks at 085 fixer-exhausted
// too. At the cap the dispatcher refuses every fix, a person's direction
// included, and the head's verdict is the fix cycle cap's requires_human:
// Approve leads, enabled, and neither Give direction (it would reach no
// fixer) nor Adopt (the hive owns the branch already) is offered.
func TestDecisionForPRFixerExhaustedContributorLeadsWithApprove(t *testing.T) {
	for _, kind := range []string{authorKindClanker, authorKindHuman} {
		it := StageTrackerItem{
			Repo: "acme/widgets", Number: 7, Kind: "pr", Stage: trackerNumberNeedsDecision,
			AuthorKind: kind, Author: "contributor",
			Reason: stagelabels.FixerExhaustedReason(6),
		}
		d := decisionForPR(it, &review.Aggregate{Verdict: review.VerdictRequiresHuman, HumanSummaries: []string{"Close error is dropped"}}, "", false)
		if d == nil || !strings.Contains(d.Question, "6 attempts") || !strings.Contains(d.Question, "Approve it to merge as is") || strings.Contains(d.Question, "Give direction") {
			t.Fatalf("%s: decision = %+v", kind, d)
		}
		if len(d.Options) == 0 || d.Options[0].Action != decisionActionApprove || !d.Options[0].Lead || !d.Options[0].Enabled {
			t.Fatalf("%s: lead option = %+v", kind, d.Options)
		}
		for i, o := range d.Options {
			if o.Action == decisionActionDirection || o.Action == decisionActionAdopt || o.Action == "decide:re-author" {
				t.Fatalf("%s: offered %q at %d: %+v", kind, o.Action, i, d.Options)
			}
			if o.Action == decisionActionApprove && i != 0 {
				t.Fatalf("%s: duplicate approve option at %d: %+v", kind, i, d.Options)
			}
		}
	}
}

// hivecommons/hive#23537: when one perspective requested changes (or
// rejected) and another perspective approved with an advisory finding, the
// fixer-exhausted summary, activity blocker, and decision question must quote
// the blocking perspective instead of the approving one.
func TestStageTrackerFixerExhaustedSummaryPrefersBlockingPerspective(t *testing.T) {
	t.Run("changes_requested finding beats earlier approving finding", func(t *testing.T) {
		agg := &review.Aggregate{
			Verdict: review.VerdictChangesRequested,
			Perspectives: map[review.Perspective]review.Verdict{
				"A": review.VerdictApprove,
				"B": review.VerdictChangesRequested,
			},
			Findings: []review.PerspectiveFinding{
				{Perspective: "A", Finding: outputschema.Finding{Title: "X"}},
				{Perspective: "B", Finding: outputschema.Finding{Title: "Y"}},
			},
		}
		if got := stageTrackerFixerExhaustedSummary(agg); got != "Y" {
			t.Fatalf("stageTrackerFixerExhaustedSummary = %q, want %q", got, "Y")
		}
	})

	t.Run("reject finding beats earlier approving finding", func(t *testing.T) {
		agg := &review.Aggregate{
			Verdict: review.VerdictReject,
			Perspectives: map[review.Perspective]review.Verdict{
				"correctness": review.VerdictApprove,
				"security":    review.VerdictReject,
			},
			Findings: []review.PerspectiveFinding{
				{Perspective: "correctness", Finding: outputschema.Finding{Title: "X"}},
				{Perspective: "security", Finding: outputschema.Finding{Title: "Z"}},
			},
		}
		if got := stageTrackerFixerExhaustedSummary(agg); got != "Z" {
			t.Fatalf("stageTrackerFixerExhaustedSummary = %q, want %q", got, "Z")
		}
	})

	t.Run("blocking BlockSummaries beats approving finding when blocker has no structured finding", func(t *testing.T) {
		agg := &review.Aggregate{
			Verdict: review.VerdictChangesRequested,
			Perspectives: map[review.Perspective]review.Verdict{
				"correctness":      review.VerdictApprove,
				"intent-alignment": review.VerdictChangesRequested,
			},
			Findings: []review.PerspectiveFinding{
				{Perspective: "correctness", Finding: outputschema.Finding{Title: "X"}},
			},
			BlockSummaries: []string{"intent-alignment: The mutation job fails on survivors"},
		}
		if got := stageTrackerFixerExhaustedSummary(agg); got != "intent-alignment: The mutation job fails on survivors" {
			t.Fatalf("stageTrackerFixerExhaustedSummary = %q, want intent-alignment block summary", got)
		}
	})

	t.Run("in-scope blocking finding beats out-of-scope blocking finding", func(t *testing.T) {
		agg := &review.Aggregate{
			Verdict: review.VerdictChangesRequested,
			Perspectives: map[review.Perspective]review.Verdict{
				"A": review.VerdictApprove,
				"B": review.VerdictChangesRequested,
			},
			Findings: []review.PerspectiveFinding{
				{Perspective: "A", Finding: outputschema.Finding{Title: "X"}},
				{Perspective: "B", Finding: outputschema.Finding{Title: "pre-existing", ReviewScope: "out-of-scope"}},
				{Perspective: "B", Finding: outputschema.Finding{Title: "Y", ReviewScope: "in-scope"}},
			},
		}
		if got := stageTrackerFixerExhaustedSummary(agg); got != "Y" {
			t.Fatalf("stageTrackerFixerExhaustedSummary = %q, want %q", got, "Y")
		}
	})

	t.Run("blocking finding beats non-blocking HumanSummaries", func(t *testing.T) {
		agg := &review.Aggregate{
			Verdict: review.VerdictRequiresHuman,
			Perspectives: map[review.Perspective]review.Verdict{
				"A": review.VerdictRequiresHuman,
				"B": review.VerdictChangesRequested,
			},
			HumanSummaries: []string{"A requires human: advisory note"},
			Findings: []review.PerspectiveFinding{
				{Perspective: "B", Finding: outputschema.Finding{Title: "Y"}},
			},
		}
		if got := stageTrackerFixerExhaustedSummary(agg); got != "Y" {
			t.Fatalf("stageTrackerFixerExhaustedSummary = %q, want %q", got, "Y")
		}
	})

	t.Run("falls back to existing order when blocking perspective carries no text", func(t *testing.T) {
		agg := &review.Aggregate{
			Verdict: review.VerdictChangesRequested,
			Perspectives: map[review.Perspective]review.Verdict{
				"A": review.VerdictApprove,
				"B": review.VerdictChangesRequested,
			},
			Findings: []review.PerspectiveFinding{
				{Perspective: "A", Finding: outputschema.Finding{Title: "X"}},
			},
		}
		if got := stageTrackerFixerExhaustedSummary(agg); got != "X" {
			t.Fatalf("stageTrackerFixerExhaustedSummary = %q, want fallback %q", got, "X")
		}
	})
}

func TestFixerExhaustedDecisionQuestionAndReviewBlockerQuoteBlockingPerspective(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	agg := &review.Aggregate{
		Repo:           "acme/widgets",
		Number:         540,
		HeadSHA:        "51b5ece",
		Verdict:        review.VerdictChangesRequested,
		FixAttempts:    6,
		MaxFixAttempts: 6,
		Perspectives: map[review.Perspective]review.Verdict{
			"correctness":      review.VerdictApprove,
			"intent-alignment": review.VerdictChangesRequested,
		},
		Findings: []review.PerspectiveFinding{
			{Perspective: "correctness", Finding: outputschema.Finding{Title: "approving advisory finding"}},
			{Perspective: "intent-alignment", Finding: outputschema.Finding{Title: "mutation job fails on survivors"}},
		},
	}

	it := StageTrackerItem{
		Repo: "acme/widgets", Number: 540, Kind: "pr", Stage: trackerNumberNeedsDecision,
		AuthorKind: authorKindHive,
		Reason:     stagelabels.FixerExhaustedReason(6),
	}
	d := decisionForPR(it, agg, "", false)
	if d == nil || !strings.Contains(d.Question, "mutation job fails on survivors") || strings.Contains(d.Question, "approving advisory finding") {
		t.Fatalf("decision question = %+v", d)
	}

	pr := github.PullRequest{Repo: "acme/widgets", Number: 540, HeadSHA: "51b5ece"}
	bundle := &evidence.Bundle{
		Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, UpdatedAt: now,
		Verdicts: []evidence.Verdict{
			{Perspective: "correctness", Verdict: "approve", RecordedAt: now},
			{Perspective: "intent-alignment", Verdict: "changes_requested", RecordedAt: now},
		},
	}
	act := stageTrackerReviewActivity(pr, bundle, agg, review.DispatchState{}, nil, now)
	if act.Blocker != "mutation job fails on survivors" {
		t.Fatalf("review activity blocker = %q, want %q", act.Blocker, "mutation job fails on survivors")
	}

	capped := *agg
	capped.Verdict = review.VerdictRequiresHuman
	capped.RequiresHuman = true
	capped.Reasons = []string{"fix cycle cap reached (6/6)"}
	cappedAct := stageTrackerReviewActivity(pr, bundle, &capped, review.DispatchState{}, nil, now)
	if cappedAct.Blocker != "mutation job fails on survivors" {
		t.Fatalf("capped review activity blocker = %q, want %q", cappedAct.Blocker, "mutation job fails on survivors")
	}
}

// hivecommons/hive#23538: right after Give direction on a fixer-exhausted PR
// the tracker row and the overview card still said the hive would not
// re-kick it, while the dispatcher was about to kick the fix the direction
// earns. Both read the grant now, and read exhausted again once it is spent.
func TestStageTrackerFixerStatusHonorsDirectionGrant(t *testing.T) {
	const repo, number, head = "acme/widget", 90, "ccc"
	lastFix := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	state := review.DispatchState{FixAttempts: []review.FixAttempt{{Repo: repo, Number: number, HeadSHA: head, Agent: "scanner", Attempts: escalation.MaxReEngagements, Dispatched: lastFix}}}
	pr := github.PullRequest{Number: number, HeadSHA: head}

	store := review.NewHumanChangeRequests("")
	prev := repoItemDecisionChangeRequests
	repoItemDecisionChangeRequests = func() review.HumanChangeRequestStore { return store }
	t.Cleanup(func() { repoItemDecisionChangeRequests = prev })

	if got := stageTrackerFixerStatus(state, nil, review.RerouteView{}, repo, number, head); !got.Exhausted() {
		t.Fatalf("no direction: status = %+v, want exhausted", got)
	}
	if _, excluded := cardFixerExcluded(state, review.RerouteView{}, nil, repo, pr); !excluded {
		t.Fatal("no direction: card not excluded")
	}

	direction := review.HumanChangeRequest{Repo: repo, Number: number, HeadSHA: head, Source: review.HumanChangeRequestSourceDecision, Actor: "octo", Body: "drop the retry loop", RecordedAt: lastFix.Add(time.Hour)}
	if err := store.Record(direction); err != nil {
		t.Fatal(err)
	}
	if got := stageTrackerFixerStatus(state, nil, review.RerouteView{}, repo, number, head); got.Excluded() {
		t.Fatalf("direction after the last fix: status = %+v, want fixable", got)
	}
	if why, excluded := cardFixerExcluded(state, review.RerouteView{}, nil, repo, pr); excluded {
		t.Fatalf("direction after the last fix: card excluded (%q)", why)
	}

	spent := state
	spent.FixAttempts = append(append([]review.FixAttempt(nil), state.FixAttempts...), review.FixAttempt{Repo: repo, Number: number, HeadSHA: head, Agent: "scanner", Attempts: escalation.MaxReEngagements + 1, Dispatched: direction.RecordedAt.Add(time.Minute)})
	if got := stageTrackerFixerStatus(spent, nil, review.RerouteView{}, repo, number, head); !got.Exhausted() {
		t.Fatalf("grant spent: status = %+v, want exhausted", got)
	}
}

// The reroute policy's read side: an exhausted head reads fixable while the
// probe names a fixer agent its recorded attempts never ran on, and
// exhausted again once the budget is spent or no untried agent exists.
func TestStageTrackerFixerStatusHonorsRerouteGrant(t *testing.T) {
	const repo, number, head = "acme/widget", 91, "ddd"
	state := review.DispatchState{FixAttempts: []review.FixAttempt{{Repo: repo, Number: number, HeadSHA: head, Agent: "scanner", Attempts: escalation.MaxReEngagements}}}
	view := review.RerouteView{Attempts: 1, Probe: func(review.DispatchState, string, int) string { return "quality" }}

	if got := stageTrackerFixerStatus(state, nil, review.RerouteView{}, repo, number, head); !got.Exhausted() {
		t.Fatalf("reroute off: status = %+v, want exhausted", got)
	}
	if got := stageTrackerFixerStatus(state, nil, view, repo, number, head); got.Exhausted() {
		t.Fatalf("untried agent available: status = %+v, want fixable", got)
	}
	if _, excluded := cardFixerExcluded(state, view, nil, repo, github.PullRequest{Number: number, HeadSHA: head}); excluded {
		t.Fatal("untried agent available: card excluded")
	}

	noCandidate := review.RerouteView{Attempts: 1, Probe: func(review.DispatchState, string, int) string { return "" }}
	if got := stageTrackerFixerStatus(state, nil, noCandidate, repo, number, head); !got.Exhausted() {
		t.Fatalf("no untried agent: status = %+v, want exhausted", got)
	}

	spent := state
	spent.FixAttempts = append(append([]review.FixAttempt(nil), state.FixAttempts...), review.FixAttempt{Repo: repo, Number: number, HeadSHA: head, Agent: "quality", Attempts: escalation.MaxReEngagements + 1})
	if got := stageTrackerFixerStatus(spent, nil, view, repo, number, head); !got.Exhausted() {
		t.Fatalf("budget spent: status = %+v, want exhausted", got)
	}
}
