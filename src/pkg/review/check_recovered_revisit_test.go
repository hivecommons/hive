package review

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Another bot's PR (a digest bump from a bot that owns its branch) was
// returned for changes because the only build of a required check on its
// head died on a network error before any build step. The fix is withheld,
// a person re-runs the check and it passes, and nothing reviews the head
// again. The planner re-asks such a head once.
//
// Every collect restamps an aggregate's RecordedAt, so these tests restamp
// it on every cycle too (recoveredVerdict): only the report receipts keep
// when each report reached the relay.

// recoveredVerdictAt is when the head's changes_requested reports reached
// the relay; recoveredFailedAt is when the required check's first run
// failed, before it.
var (
	recoveredVerdictAt = time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC)
	recoveredFailedAt  = recoveredVerdictAt.Add(-10 * time.Minute)
)

// recoveredPR is login's PR whose CI snapshot, taken at observed, shows runs
// of the base's required checks on its head.
func recoveredPR(login string, observed time.Time, runs ...RequiredCheckRun) PullRequest {
	pr := otherBotPR("sha1", login)
	pr.RequiredChecks = runs
	pr.RequiredChecksObservedAt = observed
	return pr
}

func recoveredRun(name, conclusion string, completed time.Time) RequiredCheckRun {
	return RequiredCheckRun{Name: name, State: "completed", Conclusion: conclusion, CompletedAt: completed}
}

// recoveredOriginal are the receipts of the review that asked for changes:
// one report per default perspective, from r1's dispatch, all reaching the
// relay at recoveredVerdictAt.
func recoveredOriginal() []ReportReceipt {
	var out []ReportReceipt
	for _, p := range DefaultPerspectives {
		out = append(out, ReportReceipt{Perspective: p, Agent: "r1", DispatchedAt: recoveredVerdictAt.Add(-20 * time.Minute), ReceivedAt: recoveredVerdictAt})
	}
	return out
}

// recoveredVerdict is the artifact holding pr's changes_requested verdict
// (correctness asks for changes, the rest approve) with receipts, as a
// collect just before now leaves it: RecordedAt restamped, the
// first-recorded time and the receipts kept.
func recoveredVerdict(pr PullRequest, receipts []ReportReceipt, now time.Time) Artifact {
	agg := changesRequestedFor(pr)
	agg.RecordedAt = now.Add(-30 * time.Second)
	agg.FirstRecordedAt = recoveredVerdictAt.Add(time.Minute)
	agg.Perspectives = map[Perspective]Verdict{}
	for _, p := range DefaultPerspectives {
		agg.Perspectives[p] = VerdictApprove
	}
	agg.Perspectives[PerspectiveCorrectness] = VerdictChangesRequested
	agg.ReportReceipts = receipts
	return Artifact{Items: []Aggregate{agg}}
}

func recoveredCycle(pr PullRequest, receipts []ReportReceipt, state DispatchState, now time.Time) DispatchPlan {
	return recoveredCycleWith(pr, receipts, state, now, nil)
}

func recoveredCycleWith(pr PullRequest, receipts []ReportReceipt, state DispatchState, now time.Time, edit func(*DispatchOptions)) DispatchPlan {
	opts := otherBotOpts()
	opts.Now = now
	if edit != nil {
		edit(&opts)
	}
	return PlanDispatch([]PullRequest{pr}, recoveredVerdict(pr, receipts, now), state, opts)
}

// recoveredGreenAt is when a person's re-run of the required check passed.
var recoveredGreenAt = recoveredVerdictAt.Add(4 * time.Hour)

func recoveredGreenPR(login string, observed time.Time) PullRequest {
	return recoveredPR(login, observed, recoveredRun("build", "success", recoveredGreenAt))
}

// recoveredFirstTwoCycles runs the incident on login's PR: a cycle just
// after the verdict, while the required check's failed run is still its
// latest, then one after a person's re-run passed. It returns both plans.
func recoveredFirstTwoCycles(t *testing.T, login string) (red, green DispatchPlan) {
	t.Helper()
	redAt := recoveredVerdictAt.Add(5 * time.Minute)
	failed := recoveredPR(login, redAt.Add(-time.Minute), recoveredRun("build", "failure", recoveredFailedAt))
	red = recoveredCycle(failed, recoveredOriginal(), DispatchState{}, redAt)
	green = recoveredCycle(recoveredGreenPR(login, recoveredGreenCycleAt.Add(-time.Minute)), recoveredOriginal(), red.State, recoveredGreenCycleAt)
	return red, green
}

// recoveredGreenCycleAt is the cycle that sees the green re-run.
var recoveredGreenCycleAt = recoveredGreenAt.Add(10 * time.Minute)

// recoveredAnswer drives an asked head's re-review to its end. Starting
// from state, kicks planned at kickedAt and receipts, each round answers the
// kicks (a report per perspective asked, from the agent kicked, reaching the
// relay five minutes after last; stamped with that dispatch's time unless
// unstamped, as the relay leaves a report recorded before the kick was
// marked delivered) and runs the next cycle five minutes later, until a
// cycle plans no kick. It returns the state, the perspectives asked in
// order, the receipts and the last cycle's time. The head's ask must stay
// open while kicks are still planned.
func recoveredAnswer(t *testing.T, state DispatchState, kicks []DispatchKick, kickedAt, last time.Time, receipts []ReportReceipt, unstamped bool) (DispatchState, []Perspective, []ReportReceipt, time.Time, []CheckRecoveredEnd) {
	t.Helper()
	receipts = slices.Clone(receipts)
	var asked []Perspective
	var ended []CheckRecoveredEnd
	for round := 0; len(kicks) > 0; round++ {
		if round > 2*len(DefaultPerspectives) {
			t.Fatalf("re-review never ended: asked %v", asked)
		}
		for _, k := range kicks {
			for _, p := range kickPerspectives(k) {
				asked = append(asked, p)
				answer := ReportReceipt{Perspective: p, Agent: k.Agent, DispatchedAt: kickedAt, ReceivedAt: last.Add(5 * time.Minute)}
				if unstamped {
					answer.DispatchedAt = time.Time{}
				}
				i := slices.IndexFunc(receipts, func(r ReportReceipt) bool { return r.Perspective == p })
				if i >= 0 {
					receipts[i] = answer
				} else {
					receipts = append(receipts, answer)
				}
			}
		}
		last = last.Add(10 * time.Minute)
		next := recoveredCycle(recoveredGreenPR("depbot[bot]", last.Add(-time.Minute)), receipts, state, last)
		state, kicks, kickedAt = next.State, next.ReviewKicks, last
		ended = append(ended, next.CheckRecoveredEnded...)
		if len(kicks) > 0 && (len(state.CheckRecovered) != 1 || !state.CheckRecovered[0].AnsweredAt.IsZero()) {
			t.Fatalf("round %d: the ask ended with perspectives still to ask (asked %v): %+v", round, asked, state.CheckRecovered)
		}
	}
	return state, asked, receipts, last, ended
}

func TestCheckRecoveredRevisitAsksOncePerHead(t *testing.T) {
	red, green := recoveredFirstTwoCycles(t, "depbot[bot]")
	if len(red.ReviewKicks) != 0 || len(red.WithheldFixes) != 1 {
		t.Fatalf("red cycle: review kicks %d, withheld %d; want none and the other-bot refusal", len(red.ReviewKicks), len(red.WithheldFixes))
	}
	if len(red.State.CheckRecovered) != 1 || len(red.State.CheckRecovered[0].Checks) != 1 || red.State.CheckRecovered[0].Checks[0] != "build" || !red.State.CheckRecovered[0].RevisitAt.IsZero() {
		t.Fatalf("red cycle record = %+v, want build noted red at the verdict and no re-review yet", red.State.CheckRecovered)
	}

	if len(green.ReviewKicks) != 1 {
		t.Fatalf("green cycle: review kicks %d, want the re-review's first", len(green.ReviewKicks))
	}
	if k := green.ReviewKicks[0]; k.HeadSHA != "sha1" || k.Number != 7 {
		t.Fatalf("re-review kick %+v, want the same head", k)
	}
	if len(green.FixKicks) != 0 {
		t.Fatalf("a fix was kicked onto another bot's branch: %+v", green.FixKicks)
	}
	if len(green.CheckRecoveredRevisits) != 1 || green.CheckRecoveredRevisits[0].RevisitAt.IsZero() {
		t.Fatalf("plan.CheckRecoveredRevisits = %+v, want the asked head for the caller to log", green.CheckRecoveredRevisits)
	}
	for _, x := range green.FixExclusions {
		if x.Reason == FixDispatchExcludedRevisitCheckRecovered {
			t.Fatalf("the re-review was logged as a starved fix: %+v", x)
		}
	}

	// The re-review is in flight: later passes, each after a collect that
	// restamped RecordedAt, ask nothing and keep its pending rows.
	state, last := green.State, recoveredGreenCycleAt
	for i := 1; i <= 3; i++ {
		last = last.Add(10 * time.Minute)
		again := recoveredCycle(recoveredGreenPR("depbot[bot]", last.Add(-time.Minute)), recoveredOriginal(), state, last)
		if len(again.ReviewKicks) != 0 || len(again.CheckRecoveredRevisits) != 0 {
			t.Fatalf("pass %d in flight: review kicks %d, revisits %d; want none", i, len(again.ReviewKicks), len(again.CheckRecoveredRevisits))
		}
		if since := again.State.PendingSince("acme/hive", 7, "sha1"); since.IsZero() {
			t.Fatalf("pass %d in flight: the re-review's pending rows were dropped", i)
		}
		state = again.State
	}

	// The re-review runs to its end and asks for changes again, the same
	// verdict. No second re-review, however many cycles run.
	state, _, receipts, last, _ := recoveredAnswer(t, state, green.ReviewKicks, recoveredGreenCycleAt, last, recoveredOriginal(), false)
	for i := 1; i <= 3; i++ {
		last = last.Add(10 * time.Minute)
		after := recoveredCycle(recoveredGreenPR("depbot[bot]", last.Add(-time.Minute)), receipts, state, last)
		if len(after.ReviewKicks) != 0 || len(after.FixKicks) != 0 {
			t.Fatalf("pass %d after the re-review's changes_requested: review kicks %d fix kicks %d, want none", i, len(after.ReviewKicks), len(after.FixKicks))
		}
		state = after.State
	}
	if len(state.CheckRecovered) != 1 || state.CheckRecovered[0].AnsweredAt.IsZero() {
		t.Fatalf("record = %+v, want the re-review's answer recorded", state.CheckRecovered)
	}
}

// One reviewer, one perspective per kick (combined_perspectives off, the
// default): the re-review asks every perspective exactly once, in order, so
// the one that asked for changes is asked too even when it is not first,
// and the ask ends only after the last one answered.
func TestCheckRecoveredRevisitAsksEachPerspectiveOnce(t *testing.T) {
	_, green := recoveredFirstTwoCycles(t, "depbot[bot]")
	state, asked, _, _, ended := recoveredAnswer(t, green.State, green.ReviewKicks, recoveredGreenCycleAt, recoveredGreenCycleAt, recoveredOriginal(), false)
	if !slices.Equal(asked, DefaultPerspectives) {
		t.Fatalf("perspectives asked after the recovery = %v, want each of %v once", asked, DefaultPerspectives)
	}
	if len(state.CheckRecovered) != 1 || state.CheckRecovered[0].AnsweredAt.IsZero() {
		t.Fatalf("record = %+v, want the ask ended after the last perspective", state.CheckRecovered)
	}
	if want := (CheckRecoveredEnd{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictChangesRequested, Answered: len(DefaultPerspectives)}); len(ended) != 1 || ended[0] != want {
		t.Fatalf("plan.CheckRecoveredEnded = %+v, want one %+v for the caller to log", ended, want)
	}
}

// The relay stamps no dispatch time on a report recorded before its kick
// was marked delivered, so such an answer never reads as the re-review's.
// A perspective the re-review kicked is still never asked again, and the
// ask ends once every perspective was kicked and nothing is pending.
func TestCheckRecoveredRevisitUnstampedAnswerNotAskedAgain(t *testing.T) {
	_, green := recoveredFirstTwoCycles(t, "depbot[bot]")
	state, asked, _, _, ended := recoveredAnswer(t, green.State, green.ReviewKicks, recoveredGreenCycleAt, recoveredGreenCycleAt, recoveredOriginal(), true)
	if !slices.Equal(asked, DefaultPerspectives) {
		t.Fatalf("perspectives asked after the recovery = %v, want each of %v once", asked, DefaultPerspectives)
	}
	if len(state.CheckRecovered) != 1 || state.CheckRecovered[0].AnsweredAt.IsZero() || len(state.CheckRecovered[0].Kicked) != len(DefaultPerspectives) {
		t.Fatalf("record = %+v, want every perspective kicked once and the ask ended", state.CheckRecovered)
	}
	if want := (CheckRecoveredEnd{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictChangesRequested, KickedOnly: len(DefaultPerspectives)}); len(ended) != 1 || ended[0] != want {
		t.Fatalf("plan.CheckRecoveredEnded = %+v, want one %+v (every perspective only kicked)", ended, want)
	}
}

// A report that does not answer the re-review's own dispatch (an advisory
// or queue-mode review, or a review head's report without the decision)
// does not end the ask, and the re-review's row stays in flight.
func TestCheckRecoveredRevisitAdvisoryReportDoesNotEndAsk(t *testing.T) {
	_, green := recoveredFirstTwoCycles(t, "depbot[bot]")
	answered := recoveredGreenCycleAt.Add(5 * time.Minute)
	var receipts []ReportReceipt
	for _, p := range DefaultPerspectives {
		receipts = append(receipts,
			ReportReceipt{Perspective: p, Agent: "queue-reviewer", ReceivedAt: answered},
			ReportReceipt{Perspective: p, Agent: "r2", Head: "h1", DispatchedAt: recoveredGreenCycleAt, ReceivedAt: answered})
	}
	now := recoveredGreenCycleAt.Add(10 * time.Minute)
	plan := recoveredCycle(recoveredGreenPR("depbot[bot]", now.Add(-time.Minute)), receipts, green.State, now)
	if len(plan.State.CheckRecovered) != 1 || !plan.State.CheckRecovered[0].AnsweredAt.IsZero() {
		t.Fatalf("record = %+v, want the ask still open", plan.State.CheckRecovered)
	}
	if len(plan.ReviewKicks) != 0 || plan.State.PendingSince("acme/hive", 7, "sha1").IsZero() {
		t.Fatalf("review kicks %d, pending since %v; want the re-review's row still in flight and nothing new", len(plan.ReviewKicks), plan.State.PendingSince("acme/hive", 7, "sha1"))
	}
}

// A cycle that plans no kick for a due head (no free reviewer) does not
// spend the head's one ask: the next cycle with a reviewer asks.
func TestCheckRecoveredRevisitAskSpentOnlyByAKick(t *testing.T) {
	red, _ := recoveredFirstTwoCycles(t, "depbot[bot]")
	paused := func(o *DispatchOptions) { o.Agents[0].Paused = true }
	busyAt := recoveredGreenCycleAt
	busy := recoveredCycleWith(recoveredGreenPR("depbot[bot]", busyAt.Add(-time.Minute)), recoveredOriginal(), red.State, busyAt, paused)
	if len(busy.ReviewKicks) != 0 || len(busy.CheckRecoveredRevisits) != 0 {
		t.Fatalf("no reviewer: review kicks %d, revisits %+v; want none", len(busy.ReviewKicks), busy.CheckRecoveredRevisits)
	}
	if len(busy.State.CheckRecovered) != 1 || !busy.State.CheckRecovered[0].RevisitAt.IsZero() {
		t.Fatalf("no reviewer: record = %+v, want the ask unspent", busy.State.CheckRecovered)
	}
	freeAt := busyAt.Add(10 * time.Minute)
	free := recoveredCycle(recoveredGreenPR("depbot[bot]", freeAt.Add(-time.Minute)), recoveredOriginal(), busy.State, freeAt)
	if len(free.ReviewKicks) != 1 || len(free.CheckRecoveredRevisits) != 1 {
		t.Fatalf("reviewer back: review kicks %d, revisits %d; want the re-review's first kick", len(free.ReviewKicks), len(free.CheckRecoveredRevisits))
	}
}

// A required check already green when the review ran says the review's ask
// is about the code: no re-review, even when the check later failed and
// passed again.
func TestCheckRecoveredRevisitNotWhenGreenAtVerdict(t *testing.T) {
	cases := []struct {
		name string
		runs [][]RequiredCheckRun
	}{
		{"green throughout", [][]RequiredCheckRun{
			{recoveredRun("build", "success", recoveredFailedAt)},
			{recoveredRun("build", "success", recoveredFailedAt)},
		}},
		{"red only after the verdict", [][]RequiredCheckRun{
			{recoveredRun("build", "success", recoveredFailedAt)},
			{recoveredRun("build", "failure", recoveredVerdictAt.Add(time.Hour))},
			{recoveredRun("build", "success", recoveredVerdictAt.Add(4*time.Hour))},
		}},
		// The failed run completed before the verdict, but the only
		// snapshot showing it was taken before the verdict too: a re-run
		// may already have been under way when the review ran.
		{"red seen only before the verdict", [][]RequiredCheckRun{
			nil,
			{recoveredRun("build", "success", recoveredVerdictAt.Add(time.Hour))},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := DispatchState{}
			if tc.runs[0] == nil {
				early := recoveredPR("depbot[bot]", recoveredVerdictAt.Add(-time.Minute), recoveredRun("build", "failure", recoveredFailedAt))
				state = recoveredCycle(early, recoveredOriginal(), state, recoveredVerdictAt.Add(time.Minute)).State
				tc.runs = tc.runs[1:]
			}
			for i, runs := range tc.runs {
				now := recoveredVerdictAt.Add(time.Duration(i+1) * 2 * time.Hour)
				pr := recoveredPR("depbot[bot]", now.Add(-time.Minute), runs...)
				plan := recoveredCycle(pr, recoveredOriginal(), state, now)
				if len(plan.ReviewKicks) != 0 {
					t.Fatalf("cycle %d: review kicks %d, want none", i, len(plan.ReviewKicks))
				}
				state = plan.State
			}
		})
	}
}

// While a required check is still red, or a re-run of it is still going,
// the head is not asked again; the dashboard's bot_pr_review_rerun row
// reads the same CI and stays.
func TestCheckRecoveredRevisitNotWhileRed(t *testing.T) {
	later := recoveredVerdictAt.Add(4 * time.Hour)
	cases := []struct {
		name string
		runs []RequiredCheckRun
	}{
		{"still failed", []RequiredCheckRun{recoveredRun("build", "failure", recoveredFailedAt)}},
		{"re-run failed again", []RequiredCheckRun{recoveredRun("build", "timed_out", later)}},
		{"re-run in progress", []RequiredCheckRun{{Name: "build", State: "in_progress"}}},
		{"recovered, another required check failed", []RequiredCheckRun{recoveredRun("build", "success", later), recoveredRun("e2e", "failure", later)}},
		{"recovered, another required check running", []RequiredCheckRun{recoveredRun("build", "success", later), {Name: "e2e", State: "queued"}}},
		{"recovered, another required check of unknown producer", []RequiredCheckRun{recoveredRun("build", "success", later), {Name: "e2e", State: "unknown"}}},
		{"recovered, another required check cancelled", []RequiredCheckRun{recoveredRun("build", "success", later), recoveredRun("e2e", "cancelled", later)}},
		{"recovered, another required check stale", []RequiredCheckRun{recoveredRun("build", "success", later), recoveredRun("e2e", "stale", later)}},
		{"recovered, another required check action_required", []RequiredCheckRun{recoveredRun("build", "success", later), recoveredRun("e2e", "action_required", later)}},
		{"no CI evidence this cycle", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			red, _ := recoveredFirstTwoCycles(t, "depbot[bot]")
			pr := recoveredPR("depbot[bot]", later.Add(9*time.Minute), tc.runs...)
			plan := recoveredCycle(pr, recoveredOriginal(), red.State, later.Add(10*time.Minute))
			if len(plan.ReviewKicks) != 0 || len(plan.CheckRecoveredRevisits) != 0 {
				t.Fatalf("review kicks %d, revisits %+v; want none while a required check is red or running", len(plan.ReviewKicks), plan.CheckRecoveredRevisits)
			}
			if len(plan.State.CheckRecovered) != 1 || !plan.State.CheckRecovered[0].RevisitAt.IsZero() {
				t.Fatalf("record = %+v, want the red check kept and no re-review", plan.State.CheckRecovered)
			}
		})
	}
}

// A security perspective that asked for changes is never re-asked because a
// build went green, even when a required check was red at the verdict: a
// softer re-review would replace the finding. No record, no kick.
func TestCheckRecoveredRevisitNotForSecurityFinding(t *testing.T) {
	for _, v := range []Verdict{VerdictChangesRequested, VerdictRequiresHuman} {
		t.Run(string(v), func(t *testing.T) {
			cycle := func(pr PullRequest, state DispatchState, now time.Time) DispatchPlan {
				art := recoveredVerdict(pr, recoveredOriginal(), now)
				art.Items[0].Perspectives[PerspectiveSecurity] = v
				opts := otherBotOpts()
				opts.Now = now
				return PlanDispatch([]PullRequest{pr}, art, state, opts)
			}
			redAt := recoveredVerdictAt.Add(5 * time.Minute)
			red := cycle(recoveredPR("depbot[bot]", redAt.Add(-time.Minute), recoveredRun("build", "failure", recoveredFailedAt)), DispatchState{}, redAt)
			green := cycle(recoveredGreenPR("depbot[bot]", recoveredGreenCycleAt.Add(-time.Minute)), red.State, recoveredGreenCycleAt)
			if len(red.State.CheckRecovered) != 0 || len(green.State.CheckRecovered) != 0 || len(green.ReviewKicks) != 0 {
				t.Fatalf("records %+v / %+v, review kicks %d; want no record and no kick", red.State.CheckRecovered, green.State.CheckRecovered, len(green.ReviewKicks))
			}
		})
	}
}

// A re-review the head's verdict takes off this path (here requires_human,
// before every perspective answered) ends there: the record is closed and
// logged with that verdict, and when the head later returns to
// changes_requested with the check red and green again, the closed record
// is not picked up again and nothing is asked.
func TestCheckRecoveredRevisitClosedByOtherVerdict(t *testing.T) {
	_, green := recoveredFirstTwoCycles(t, "depbot[bot]")
	held := recoveredGreenCycleAt.Add(10 * time.Minute)
	pr := recoveredGreenPR("depbot[bot]", held.Add(-time.Minute))
	art := recoveredVerdict(pr, recoveredOriginal(), held)
	art.Items[0].Verdict = VerdictRequiresHuman
	for p, v := range art.Items[0].Perspectives {
		if v == VerdictChangesRequested {
			art.Items[0].Perspectives[p] = VerdictRequiresHuman
		}
	}
	opts := otherBotOpts()
	opts.Now = held
	closed := PlanDispatch([]PullRequest{pr}, art, green.State, opts)
	if want := (CheckRecoveredEnd{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictRequiresHuman, KickedOnly: len(DefaultPerspectives)}); len(closed.CheckRecoveredEnded) != 1 || closed.CheckRecoveredEnded[0] != want {
		t.Fatalf("plan.CheckRecoveredEnded = %+v, want one %+v", closed.CheckRecoveredEnded, want)
	}
	if len(closed.State.CheckRecovered) != 1 || closed.State.CheckRecovered[0].AnsweredAt.IsZero() {
		t.Fatalf("record = %+v, want it closed", closed.State.CheckRecovered)
	}

	state, last := closed.State, held
	for i, runs := range [][]RequiredCheckRun{
		{recoveredRun("build", "failure", held.Add(-5*time.Minute))},
		{recoveredRun("build", "success", held.Add(2*time.Hour))},
		{recoveredRun("build", "success", held.Add(2*time.Hour))},
	} {
		last = last.Add(time.Hour)
		plan := recoveredCycle(recoveredPR("depbot[bot]", last.Add(-time.Minute), runs...), recoveredOriginal(), state, last)
		if len(plan.ReviewKicks) != 0 || len(plan.CheckRecoveredRevisits) != 0 || len(plan.CheckRecoveredEnded) != 0 {
			t.Fatalf("cycle %d back at changes_requested: review kicks %d, revisits %d, ends %d; want none", i, len(plan.ReviewKicks), len(plan.CheckRecoveredRevisits), len(plan.CheckRecoveredEnded))
		}
		state = plan.State
	}
}

// A head the security review routed to a person, or one whose verdict puts
// a question to a person, is not re-asked either, though security's own
// perspective verdict reads approve: no record, no kick.
func TestCheckRecoveredRevisitNotForSecurityRoutedToPerson(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Aggregate)
	}{
		{"security routed to a person", func(a *Aggregate) { a.SecurityRoutedToPerson = true }},
		{"security human summary", func(a *Aggregate) {
			a.HumanSummaries = []string{string(PerspectiveSecurity) + RequiresHumanSummarySeparator + "a person must read the token scope"}
		}},
		{"decision question for a person", func(a *Aggregate) {
			a.DecisionRequested, a.DecisionQuestion = true, "Should this token be allowed to write packages?"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cycle := func(pr PullRequest, state DispatchState, now time.Time) DispatchPlan {
				art := recoveredVerdict(pr, recoveredOriginal(), now)
				tc.edit(&art.Items[0])
				opts := otherBotOpts()
				opts.Now = now
				return PlanDispatch([]PullRequest{pr}, art, state, opts)
			}
			redAt := recoveredVerdictAt.Add(5 * time.Minute)
			red := cycle(recoveredPR("depbot[bot]", redAt.Add(-time.Minute), recoveredRun("build", "failure", recoveredFailedAt)), DispatchState{}, redAt)
			green := cycle(recoveredGreenPR("depbot[bot]", recoveredGreenCycleAt.Add(-time.Minute)), red.State, recoveredGreenCycleAt)
			if len(red.State.CheckRecovered) != 0 || len(green.State.CheckRecovered) != 0 || len(green.ReviewKicks) != 0 {
				t.Fatalf("records %+v / %+v, review kicks %d; want no record and no kick", red.State.CheckRecovered, green.State.CheckRecovered, len(green.ReviewKicks))
			}
		})
	}
}

// A person's PR, the hive's own and a bot's PR the hive is answerable for
// in the same shape are never re-asked: only another bot's withheld head.
func TestCheckRecoveredRevisitOnlyForAnotherBot(t *testing.T) {
	attributed := func(pr PullRequest) PullRequest { pr.AuthorAgent = "scanner"; return pr }
	adopted := func(pr PullRequest) PullRequest { pr.Labels = []string{"stage/074-adopted-by-hive"}; return pr }
	superseded := func(pr PullRequest) PullRequest { pr.SupersededByHive = true; return pr }
	same := func(pr PullRequest) PullRequest { return pr }
	cases := []struct {
		name  string
		login string
		edit  func(PullRequest) PullRequest
	}{
		{"person", "maint1", same},
		{"hive ai_author", "hive-bot[bot]", same},
		{"bot PR with agent attribution", "depbot[bot]", attributed},
		{"bot PR adopted in place", "depbot[bot]", adopted},
		{"bot PR adopted by supersession", "depbot[bot]", superseded},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			redAt := recoveredVerdictAt.Add(5 * time.Minute)
			failed := tc.edit(recoveredPR(tc.login, redAt.Add(-time.Minute), recoveredRun("build", "failure", recoveredFailedAt)))
			red := recoveredCycle(failed, recoveredOriginal(), DispatchState{}, redAt)
			green := recoveredCycle(tc.edit(recoveredGreenPR(tc.login, recoveredGreenCycleAt.Add(-time.Minute))), recoveredOriginal(), red.State, recoveredGreenCycleAt)
			if len(green.ReviewKicks) != 0 || len(green.State.CheckRecovered) != 0 {
				t.Fatalf("review kicks %d, records %+v; want neither", len(green.ReviewKicks), green.State.CheckRecovered)
			}
		})
	}
}

// The per-head cap is in the dispatch state file: a restart between the ask
// and the answer, or after it, asks nothing more, even when the check goes
// red again and green again after the re-review.
func TestCheckRecoveredRevisitCapSurvivesReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review-dispatch-state.json")
	_, green := recoveredFirstTwoCycles(t, "depbot[bot]")
	if len(green.ReviewKicks) != 1 {
		t.Fatalf("green cycle: review kicks %d, want 1", len(green.ReviewKicks))
	}
	reload := func(state DispatchState) DispatchState {
		t.Helper()
		if err := WriteDispatchState(path, state); err != nil {
			t.Fatalf("write state: %v", err)
		}
		loaded, err := LoadDispatchState(path)
		if err != nil {
			t.Fatalf("load state: %v", err)
		}
		return loaded
	}

	state := reload(green.State)
	if len(state.CheckRecovered) != 1 || state.CheckRecovered[0].RevisitAt.IsZero() {
		t.Fatalf("reloaded record = %+v, want the asked head", state.CheckRecovered)
	}
	inFlightAt := recoveredGreenCycleAt.Add(10 * time.Minute)
	inFlight := recoveredCycle(recoveredGreenPR("depbot[bot]", inFlightAt.Add(-time.Minute)), recoveredOriginal(), state, inFlightAt)
	if len(inFlight.ReviewKicks) != 0 {
		t.Fatalf("after a restart with the re-review in flight: review kicks %d, want none", len(inFlight.ReviewKicks))
	}

	// The re-review runs to its end across restarts; then the check goes
	// red and a later re-run passes. The head had its one re-review.
	state, _, receipts, last, _ := recoveredAnswer(t, reload(inFlight.State), green.ReviewKicks, recoveredGreenCycleAt, inFlightAt, recoveredOriginal(), false)
	state = reload(state)
	last = last.Add(10 * time.Minute)
	redAgain := recoveredPR("depbot[bot]", last.Add(-time.Minute), recoveredRun("build", "failure", last.Add(-20*time.Minute)))
	state = reload(recoveredCycle(redAgain, receipts, state, last).State)
	last = last.Add(3 * time.Hour)
	greenAgain := recoveredPR("depbot[bot]", last.Add(-time.Minute), recoveredRun("build", "success", last.Add(-time.Hour)))
	if final := recoveredCycle(greenAgain, receipts, state, last); len(final.ReviewKicks) != 0 {
		t.Fatalf("after a reload and a second recovery: review kicks %d, want none (one re-review per head)", len(final.ReviewKicks))
	}
}

// A new head is a new decision: the record for the old head is pruned with
// the head, and the new head is judged by its own verdict.
func TestCheckRecoveredRevisitRecordPrunedWithHead(t *testing.T) {
	_, green := recoveredFirstTwoCycles(t, "depbot[bot]")
	moved := otherBotPR("sha2", "depbot[bot]")
	opts := otherBotOpts()
	opts.Now = recoveredVerdictAt.Add(6 * time.Hour)
	plan := PlanDispatch([]PullRequest{moved}, Artifact{}, green.State, opts)
	if len(plan.State.CheckRecovered) != 0 {
		t.Fatalf("records after the head moved = %+v, want none", plan.State.CheckRecovered)
	}
}
