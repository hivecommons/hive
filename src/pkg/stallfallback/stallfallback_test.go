package stallfallback

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hop is one stage entry in a test history.
func hop(from, to stagelabels.Stage, reason, head string, at time.Time) stagelabels.Hop {
	return stagelabels.Hop{From: from, Stage: to, Reason: reason, Head: head, At: at}
}

// crux210History is the live sequence from hivecommons/crux#210: five moves
// over 29 hours, every one of them on author-permission-missing.
func crux210History() []stagelabels.Hop {
	start := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	return []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.NeedsDecision, ReasonAuthorPermissionMissing, "abc123", start),
		hop(stagelabels.NeedsDecision, stagelabels.ReturnedToContributor, ReasonAuthorPermissionMissing, "abc123", start.Add(6*time.Hour)),
		hop(stagelabels.ReturnedToContributor, stagelabels.NeedsDecision, ReasonAuthorPermissionMissing, "abc123", start.Add(12*time.Hour)),
		hop(stagelabels.NeedsDecision, stagelabels.ReturnedToContributor, ReasonAuthorPermissionMissing, "abc123", start.Add(18*time.Hour)),
		hop(stagelabels.ReturnedToContributor, stagelabels.NeedsDecision, ReasonAuthorPermissionMissing, "abc123", start.Add(29*time.Hour)),
	}
}

// TestCrux210SequenceAdoptsExactlyOnce pins the live case: 085 -> 072 -> 085
// -> 072 -> 085 on the same reason ends in adoption exactly once, and a
// recurrence after adoption escalates to needs-human rather than adopting
// again, so the item never ping-pongs back through the same stage.
func TestCrux210SequenceAdoptsExactlyOnce(t *testing.T) {
	history := crux210History()
	reason, head := ReasonAuthorPermissionMissing, "abc123"

	if got, want := Cycles(history, reason, head), 3; got != want {
		t.Fatalf("Cycles = %d, want %d", got, want)
	}

	// First look after the budget is spent: adopt, once.
	rec := stagelabels.Record{History: history, Reason: reason}
	action, stall, ok := Next(rec, reason, head)
	if !ok || action != Adopt {
		t.Fatalf("Next = (%q, ok=%v), want adopt", action, ok)
	}
	if !stall.Spent || stall.Budget != 1 || stall.Cycles != 3 {
		t.Fatalf("stall = %+v, want spent at budget 1 with 3 cycles", stall)
	}

	// The sweep performed the adoption and wrote the ledger.
	rec.StallReason, rec.StallHead, rec.StallAction, rec.StallCycles = ReasonAuthorPermissionMissing, head, string(Adopt), stall.Cycles

	// It recurred on the same head: escalate to needs-human, never adopt
	// a second time.
	action, stall, ok = Next(rec, reason, head)
	if !ok || action != NeedsHuman {
		t.Fatalf("second Next = (%q, ok=%v), want a single needs-human escalation", action, ok)
	}
	if !stall.Applied || stall.AppliedAction != Adopt {
		t.Fatalf("stall.Applied = %v action %q, want the recorded adopt", stall.Applied, stall.AppliedAction)
	}

	// The escalation is the end of the ladder: no further action.
	rec.StallAction = string(NeedsHuman)
	if action, _, ok := Next(rec, reason, head); ok {
		t.Fatalf("after needs-human Next = %q, want no further action", action)
	}
}

// TestSentinelReasonNeverAutoAdopts: a sentinel block is a person's call on
// every cycle; the table can never answer adopt or reroute for it.
func TestSentinelReasonNeverAutoAdopts(t *testing.T) {
	for _, reason := range []string{ReasonSentinelBlocked, ReasonSentinelDecision, "sentinel-alert"} {
		rule := RuleFor(reason)
		if rule.Action != NeedsHuman || !rule.NeverAuto {
			t.Fatalf("RuleFor(%q) = %+v, want needs-human and NeverAuto", reason, rule)
		}
		history := crux210History()
		for i := range history {
			history[i].Reason = reason
		}
		rec := stagelabels.Record{History: history}
		action, stall, ok := Next(rec, reason, "abc123")
		if !ok || action != NeedsHuman {
			t.Fatalf("%q: Next = (%q, ok=%v), want needs-human", reason, action, ok)
		}
		if action == Adopt || action == Reroute {
			t.Fatalf("%q answered %q; a sentinel reason must never auto-adopt or reroute", reason, action)
		}
		if stall.Actor != ActorOperator {
			t.Fatalf("%q actor = %q, want %q", reason, stall.Actor, ActorOperator)
		}
	}
}

// TestUnknownReasonDefaultsToNeedsHuman: an unmapped reason is tolerated for
// the default budget, then escalates to a person instead of looping.
func TestUnknownReasonDefaultsToNeedsHuman(t *testing.T) {
	reason, head := "some-new-reason:detail", "abc123"
	rule := RuleFor(reason)
	if rule.Action != NeedsHuman || rule.Budget != defaultRule.Budget || rule.Actor != ActorOperator {
		t.Fatalf("RuleFor(unknown) = %+v, want the needs-human default", rule)
	}

	// Below the budget: nothing yet.
	history := []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.ReturnedToContributor, reason, head, time.Now()),
	}
	if action, _, ok := Next(stagelabels.Record{History: history}, reason, head); ok {
		t.Fatalf("below budget Next = %q, want no action", action)
	}

	// The second re-entry reaches the default budget of 2: needs-human
	// exactly once.
	history = append(history, hop(stagelabels.ReturnedToContributor, stagelabels.NeedsDecision, reason, head, time.Now()))
	history = append(history, hop(stagelabels.NeedsDecision, stagelabels.ReturnedToContributor, reason, head, time.Now()))
	history = append(history, hop(stagelabels.ReturnedToContributor, stagelabels.NeedsDecision, reason, head, time.Now()))
	rec := stagelabels.Record{History: history}
	action, stall, ok := Next(rec, reason, head)
	if !ok || action != NeedsHuman || !stall.Spent {
		t.Fatalf("at budget Next = (%q, ok=%v, spent=%v), want needs-human", action, ok, stall.Spent)
	}
	rec.StallReason, rec.StallHead, rec.StallAction = reason, head, string(NeedsHuman)
	if action, _, ok := Next(rec, reason, head); ok {
		t.Fatalf("after needs-human Next = %q, want no further action", action)
	}
}

// TestCounterResetsOnNewHead: a new revision is new work, so a long history
// on the old head contributes no cycles to the new one.
func TestCounterResetsOnNewHead(t *testing.T) {
	reason := ReasonAuthorPermissionMissing
	history := crux210History()
	if got := Cycles(history, reason, "abc123"); got != 3 {
		t.Fatalf("Cycles on old head = %d, want 3", got)
	}
	// Two moves on the new head: the first entry of 085 and 072 only.
	history = append(history, hop(stagelabels.NeedsDecision, stagelabels.ReturnedToContributor, reason, "def456", time.Now()))
	history = append(history, hop(stagelabels.ReturnedToContributor, stagelabels.NeedsDecision, reason, "def456", time.Now()))
	if got := Cycles(history, reason, "def456"); got != 0 {
		t.Fatalf("Cycles on new head = %d, want 0 (restart)", got)
	}
	rec := stagelabels.Record{History: history, StallReason: reason, StallHead: "abc123", StallAction: string(Adopt)}
	if action, _, ok := Next(rec, reason, "def456"); ok {
		t.Fatalf("new head Next = %q, want no action (budget restarts)", action)
	}
}

// TestRulesNameActorAndOutcome: every row the table can answer says who acts
// and what happens when the budget is spent, and the default terminates.
func TestRulesNameActorAndOutcome(t *testing.T) {
	rules := Rules()
	if len(rules) < 2 {
		t.Fatalf("Rules() = %d rows, want the table plus the default", len(rules))
	}
	for _, r := range rules {
		if r.Budget <= 0 {
			t.Errorf("rule %q has budget %d, want > 0", r.Reason, r.Budget)
		}
		if r.Actor != ActorHive && r.Actor != ActorOperator {
			t.Errorf("rule %q actor = %q, want hive or operator", r.Reason, r.Actor)
		}
		if r.Outcome == "" {
			t.Errorf("rule %q has no outcome", r.Reason)
		}
		switch r.Action {
		case Adopt, Reroute, NeedsHuman:
		default:
			t.Errorf("rule %q has unknown action %q", r.Reason, r.Action)
		}
	}
	if rules[len(rules)-1].Action != NeedsHuman {
		t.Errorf("default action = %q, want needs-human", rules[len(rules)-1].Action)
	}
	if ExhaustedReason("author-permission-missing(detail)") != ExhaustedReasonPrefix+"author-permission-missing" {
		t.Errorf("ExhaustedReason = %q", ExhaustedReason("author-permission-missing(detail)"))
	}
}

// TestRuleForPrefixAndEmpty: a reason carrying a detail matches its table
// row, and an empty reason gets the needs-human default rather than a panic
// or a no-op.
func TestRuleForPrefixAndEmpty(t *testing.T) {
	if r := RuleFor("contributor-lane:no_dca/abc123"); r.Action != Reroute || r.Budget != 2 {
		t.Fatalf("no_dca detail matched %+v, want the reroute rule", r)
	}
	if r := RuleFor(ReasonContributorNoDCO); r.Action != Reroute || r.Budget != 2 {
		t.Fatalf("no_dco matched %+v, want the reroute rule", r)
	}
	if r := RuleFor(" author-permission-missing(x) "); r.Action != Adopt || r.Budget != 1 {
		t.Fatalf("parenthesised reason matched %+v, want the adopt rule", r)
	}
	if r := RuleFor("   "); r.Action != NeedsHuman || !r.NeverAuto {
		t.Fatalf("empty reason matched %+v, want the needs-human default", r)
	}
	if got := Cycles([]stagelabels.Hop{{Stage: stagelabels.NeedsDecision, Reason: "x", Head: "h"}}, "", "h"); got != 0 {
		t.Fatalf("Cycles with an empty reason = %d, want 0", got)
	}
}

// TestNoDCOBudgetReroutesThenEscalates: the reroute rule waits two cycles,
// reroutes once, and a recurrence after the reroute asks a person instead of
// rerouting again.
func TestNoDCOBudgetReroutesThenEscalates(t *testing.T) {
	reason, head := ReasonContributorNoDCO, "abc123"
	history := []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.ReturnedToContributor, reason, head, time.Now()),
		hop(stagelabels.ReturnedToContributor, stagelabels.NeedsDecision, reason, head, time.Now()),
		hop(stagelabels.NeedsDecision, stagelabels.ReturnedToContributor, reason, head, time.Now()),
	}
	rec := stagelabels.Record{History: history}
	if action, stall, ok := Next(rec, reason, head); ok || action != "" || stall.Cycles != 1 || stall.Spent {
		t.Fatalf("at one cycle Next = (%q, ok=%v, %+v), want no action before the budget", action, ok, stall)
	}
	history = append(history, hop(stagelabels.ReturnedToContributor, stagelabels.NeedsDecision, reason, head, time.Now()))
	rec = stagelabels.Record{History: history}
	action, stall, ok := Next(rec, reason, head)
	if !ok || action != Reroute || !stall.Spent || stall.Cycles != 2 {
		t.Fatalf("at budget Next = (%q, ok=%v, %+v), want reroute", action, ok, stall)
	}
	rec.StallReason, rec.StallHead, rec.StallAction = reason, head, string(Reroute)
	if action, _, ok := Next(rec, reason, head); !ok || action != NeedsHuman {
		t.Fatalf("after reroute Next = (%q, ok=%v), want one needs-human escalation", action, ok)
	}
	if !ShouldAct(stagelabels.Record{History: history}, reason, head) {
		t.Fatal("ShouldAct = false at the budget")
	}
	if ShouldAct(stagelabels.Record{}, reason, head) {
		t.Fatal("ShouldAct = true with no history")
	}
	if got, want := ExhaustedReason(reason), ExhaustedReasonPrefix+reason; got != want {
		t.Fatalf("ExhaustedReason = %q, want %q", got, want)
	}
}

// TestEvaluateReportsAppliedAction: Evaluate reads the record's ledger, and a
// terminal needs-human ledger entry answers no action while still reporting
// Applied.
func TestEvaluateReportsAppliedAction(t *testing.T) {
	reason, head := ReasonAuthorPermissionMissing, "abc123"
	rec := stagelabels.Record{
		History:     crux210History(),
		StallReason: reason,
		StallHead:   head,
		StallAction: stagelabels.StallActionNeedsHuman,
	}
	stall := Evaluate(rec, reason, head)
	if !stall.Applied || stall.AppliedAction != NeedsHuman || !stall.Spent {
		t.Fatalf("Evaluate = %+v, want applied needs-human and spent", stall)
	}
	if action, _, ok := Next(rec, reason, head); ok {
		t.Fatalf("Next = %q, want no action on a terminal ledger", action)
	}
	if ShouldAct(rec, reason, head) {
		t.Fatal("ShouldAct = true on a terminal ledger")
	}
}

// TestCIInFlightFlapNeverFiresFallback pins Danathar/dns-failover#305
// (2026-12-21): the stage flapped 050 <-> 060 on ci-in-flight while a
// non-required job ran for 65 minutes, and the default rule parked the
// approved, required-green PR for a person after 2 cycles.
func TestCIInFlightFlapNeverFiresFallback(t *testing.T) {
	start := time.Date(2026, 12, 21, 11, 37, 3, 0, time.UTC)
	head := "4faba313105892878a367774c27b9bea04b222ea"
	reason := "ci-in-flight:Agent tooling"
	history := []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.ReviewPending, "required-check-pending:agent-tooling", head, start),
		hop(stagelabels.ReviewPending, stagelabels.Reviewed, reason, head, start.Add(18*time.Minute+51*time.Second)),
		hop(stagelabels.Reviewed, stagelabels.ReviewPending, reason, head, start.Add(25*time.Minute+6*time.Second)),
		hop(stagelabels.ReviewPending, stagelabels.Reviewed, reason, head, start.Add(26*time.Minute+40*time.Second)),
		hop(stagelabels.Reviewed, stagelabels.ReviewPending, reason, head, start.Add(53*time.Minute+27*time.Second)),
	}
	if got, want := Cycles(history, reason, head), 2; got != want {
		t.Fatalf("Cycles = %d, want %d (the live count)", got, want)
	}
	rec := stagelabels.Record{History: history, Reason: reason}
	action, stall, ok := Next(rec, reason, head)
	if ok || action != "" {
		t.Fatalf("Next = (%q, ok=%v), want no fallback while a workflow run is in flight", action, ok)
	}
	if stall.Spent {
		t.Fatalf("stall.Spent = true, want false for reason %q", reason)
	}
}

// TestFailedRunFlapStillFiresFallback guards the neighbour: the same flap on
// a finished, failed run is still a stall and still reaches a person.
func TestFailedRunFlapStillFiresFallback(t *testing.T) {
	start := time.Date(2026, 12, 21, 11, 37, 3, 0, time.UTC)
	head := "4faba313105892878a367774c27b9bea04b222ea"
	reason := "ci-failed-run:CI=failure"
	history := []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.ReviewPending, reason, head, start),
		hop(stagelabels.ReviewPending, stagelabels.Reviewed, reason, head, start.Add(10*time.Minute)),
		hop(stagelabels.Reviewed, stagelabels.ReviewPending, reason, head, start.Add(20*time.Minute)),
		hop(stagelabels.ReviewPending, stagelabels.Reviewed, reason, head, start.Add(30*time.Minute)),
	}
	rec := stagelabels.Record{History: history, Reason: reason}
	action, _, ok := Next(rec, reason, head)
	if !ok || action != NeedsHuman {
		t.Fatalf("Next = (%q, ok=%v), want needs-human for a failed run that keeps flapping", action, ok)
	}
}

func TestNextLiftedNeedsHumanIsTerminal(t *testing.T) {
	reason, head := ReasonAuthorPermissionMissing, "abc123"
	rec := stagelabels.Record{
		History:     crux210History(),
		StallReason: reason,
		StallHead:   head,
		StallAction: stagelabels.StallActionNeedsHumanLifted,
	}
	stall := Evaluate(rec, reason, head)
	if !stall.Spent || !stall.Applied || string(stall.AppliedAction) != stagelabels.StallActionNeedsHumanLifted {
		t.Fatalf("Evaluate = %+v, want spent with the lifted action applied", stall)
	}
	if action, _, ok := Next(rec, reason, head); ok {
		t.Fatalf("Next after a lifted needs-human = %q, want no action (no re-park of the same head)", action)
	}
	// A new head is a new loop: the lift does not carry over.
	if _, ok := rec.StallFallbackFor(reason, "other-head"); ok {
		t.Fatal("lifted record answered for a different head")
	}
}

// TestMergeQueueWaitFlapNeverFiresFallback pins hivecommons/hive#26348
// (2026-12-23): an approved PR moved 050 -> 080 -> 050 -> 080 on one head
// while a release was in progress, and the default rule labelled it
// needs-human after 2 cycles. hivecommons/hive#26328 and #26027 were
// parked the same way on base-refresh:refresh-slots-in-use. Both reasons
// end without anyone acting, so the fallback must not fire on them.
func TestMergeQueueWaitFlapNeverFiresFallback(t *testing.T) {
	start := time.Date(2026, 12, 23, 8, 10, 41, 0, time.UTC)
	head := "03c80f820314337aebc5ec684e3cf041fb76f3aa"
	for _, reason := range []string{"release-in-progress", "base-refresh:refresh-slots-in-use"} {
		history := []stagelabels.Hop{
			hop(stagelabels.None, stagelabels.ReviewPending, reason, head, start),
			hop(stagelabels.ReviewPending, stagelabels.AwaitingMergeAdmission, reason, head, start.Add(46*time.Minute+39*time.Second)),
			hop(stagelabels.AwaitingMergeAdmission, stagelabels.ReviewPending, reason, head, start.Add(92*time.Minute+45*time.Second)),
			hop(stagelabels.ReviewPending, stagelabels.AwaitingMergeAdmission, reason, head, start.Add(126*time.Minute+18*time.Second)),
		}
		if got, want := Cycles(history, reason, head), 2; got != want {
			t.Fatalf("%s: Cycles = %d, want %d (the live count)", reason, got, want)
		}
		rec := stagelabels.Record{History: history, Reason: reason}
		action, stall, ok := Next(rec, reason, head)
		if ok || action != "" {
			t.Fatalf("%s: Next = (%q, ok=%v), want no fallback while the merge lane is only waiting", reason, action, ok)
		}
		if stall.Spent {
			t.Fatalf("%s: stall.Spent = true, want false", reason)
		}
	}
}

// TestOtherBaseRefreshReasonStillFiresFallback guards the neighbour: only
// the two named waits are exempt. Any other base-refresh reason that flaps
// is still a stall and still reaches a person.
func TestOtherBaseRefreshReasonStillFiresFallback(t *testing.T) {
	start := time.Date(2026, 12, 23, 8, 10, 41, 0, time.UTC)
	head := "03c80f820314337aebc5ec684e3cf041fb76f3aa"
	reason := "base-refresh:merge-guard"
	history := []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.ReviewPending, reason, head, start),
		hop(stagelabels.ReviewPending, stagelabels.AwaitingMergeAdmission, reason, head, start.Add(10*time.Minute)),
		hop(stagelabels.AwaitingMergeAdmission, stagelabels.ReviewPending, reason, head, start.Add(20*time.Minute)),
		hop(stagelabels.ReviewPending, stagelabels.AwaitingMergeAdmission, reason, head, start.Add(30*time.Minute)),
	}
	rec := stagelabels.Record{History: history, Reason: reason}
	action, _, ok := Next(rec, reason, head)
	if !ok || action != NeedsHuman {
		t.Fatalf("Next = (%q, ok=%v), want needs-human for a base-refresh reason that is not a named wait", action, ok)
	}
}

// TestPreMergeSoakFlapNeverFiresFallback pins projectbluefin/utah-packages#1647
// (2026-12-27): an approved, green PR waited out its pre-merge soak while the
// merge train also had it queued behind another PR, so successive passes wrote
// 095 contributor-lane:soaking and 080 merge-train:queued-behind in turn. The
// default rule labelled it needs-human. The soak ends on a clock, so the
// fallback must not fire on it.
func TestPreMergeSoakFlapNeverFiresFallback(t *testing.T) {
	at := func(h, m, s int) time.Time { return time.Date(2026, 12, 27, h, m, s, 0, time.UTC) }
	head := "b7603765fff0b88093f634b737f9df98ff15f517"
	soak := "contributor-lane:soaking"
	four := "merge-train:queued-behind#1642:2/4:0/0:upstream-sources.json,supply-chain-provenance.md"
	two := "merge-train:queued-behind#1642:2/2:0/0:upstream-sources.json,supply-chain-provenance.md"
	history := []stagelabels.Hop{
		hop(stagelabels.NeedsDecision, stagelabels.PreMergeSoak, soak, head, at(19, 9, 48)),
		hop(stagelabels.PreMergeSoak, stagelabels.AwaitingMergeAdmission, four, head, at(19, 13, 9)),
		hop(stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, soak, head, at(19, 58, 26)),
		hop(stagelabels.PreMergeSoak, stagelabels.AwaitingMergeAdmission, two, head, at(20, 0, 2)),
		hop(stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, soak, head, at(20, 5, 20)),
		hop(stagelabels.PreMergeSoak, stagelabels.AwaitingMergeAdmission, two, head, at(20, 8, 3)),
		hop(stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, soak, head, at(20, 11, 21)),
	}
	if got, want := Cycles(history, soak, head), 3; got != want {
		t.Fatalf("Cycles = %d, want %d (the live count)", got, want)
	}
	action, stall, ok := Next(stagelabels.Record{History: history, Reason: soak}, soak, head)
	if ok || action != "" || stall.Spent {
		t.Fatalf("soak: Next = (%q, ok=%v, spent=%v), want no fallback while the PR waits out its soak", action, ok, stall.Spent)
	}
}

// TestMergeTrainQueueFlapNeverFiresFallback covers the other half of the same
// loop: the PR waits its turn behind another PR in the merge train. That wait
// ends when the train moves, so the fallback must not fire on it either.
func TestMergeTrainQueueFlapNeverFiresFallback(t *testing.T) {
	start := time.Date(2026, 12, 27, 20, 0, 2, 0, time.UTC)
	head := "b7603765fff0b88093f634b737f9df98ff15f517"
	soak := "contributor-lane:soaking"
	queued := "merge-train:queued-behind#1642:2/2:0/0:upstream-sources.json,supply-chain-provenance.md"
	history := []stagelabels.Hop{
		hop(stagelabels.PreMergeSoak, stagelabels.AwaitingMergeAdmission, queued, head, start),
		hop(stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, soak, head, start.Add(5*time.Minute)),
		hop(stagelabels.PreMergeSoak, stagelabels.AwaitingMergeAdmission, queued, head, start.Add(8*time.Minute)),
		hop(stagelabels.AwaitingMergeAdmission, stagelabels.PreMergeSoak, soak, head, start.Add(11*time.Minute)),
		hop(stagelabels.PreMergeSoak, stagelabels.AwaitingMergeAdmission, queued, head, start.Add(14*time.Minute)),
	}
	if got, want := Cycles(history, queued, head), 2; got != want {
		t.Fatalf("Cycles = %d, want %d", got, want)
	}
	action, stall, ok := Next(stagelabels.Record{History: history, Reason: queued}, queued, head)
	if ok || action != "" || stall.Spent {
		t.Fatalf("queued-behind: Next = (%q, ok=%v, spent=%v), want no fallback while the PR waits its turn in the merge train", action, ok, stall.Spent)
	}
}

// TestMergeTrainRebaseExhaustedStillFiresFallback guards the neighbour: only
// the queued-behind wait is exempt. A train state that needs a person and
// flaps is still a stall and still reaches one.
func TestMergeTrainRebaseExhaustedStillFiresFallback(t *testing.T) {
	start := time.Date(2026, 12, 27, 20, 0, 2, 0, time.UTC)
	head := "b7603765fff0b88093f634b737f9df98ff15f517"
	reason := "merge-train:rebase-exhausted#1642:2/2:2/2:upstream-sources.json"
	history := []stagelabels.Hop{
		hop(stagelabels.None, stagelabels.AwaitingMergeAdmission, reason, head, start),
		hop(stagelabels.AwaitingMergeAdmission, stagelabels.NeedsDecision, reason, head, start.Add(5*time.Minute)),
		hop(stagelabels.NeedsDecision, stagelabels.AwaitingMergeAdmission, reason, head, start.Add(10*time.Minute)),
		hop(stagelabels.AwaitingMergeAdmission, stagelabels.NeedsDecision, reason, head, start.Add(15*time.Minute)),
	}
	action, _, ok := Next(stagelabels.Record{History: history, Reason: reason}, reason, head)
	if !ok || action != NeedsHuman {
		t.Fatalf("Next = (%q, ok=%v), want needs-human for a merge-train reason that is not the queue wait", action, ok)
	}
}

// TestIncidentWaitFlapNeverFiresFallback: a pull request red because of an
// open shared-CI incident flapped 060 <-> 050 on one head and the default rule
// labelled it needs-human after 2 cycles (Danathar/exult#681). The hive holds
// it until the incident closes, so there is nothing for a person to do on it.
func TestIncidentWaitFlapNeverFiresFallback(t *testing.T) {
	start := time.Date(2026, 12, 29, 0, 48, 46, 0, time.UTC)
	head := "0889f23f8020fabd8ff700458a3888a23f4a7880"
	for _, reason := range []string{"shared-ci-incident:682", "base-branch-red:ci-android"} {
		history := []stagelabels.Hop{
			hop(stagelabels.AwaitingMergeAdmission, stagelabels.Reviewed, reason, head, start),
			hop(stagelabels.Reviewed, stagelabels.ReviewPending, reason, head, start.Add(81*time.Minute+29*time.Second)),
			hop(stagelabels.ReviewPending, stagelabels.Reviewed, reason, head, start.Add(83*time.Minute+3*time.Second)),
			hop(stagelabels.Reviewed, stagelabels.ReviewPending, reason, head, start.Add(109*time.Minute+42*time.Second)),
		}
		if got, want := Cycles(history, reason, head), 2; got != want {
			t.Fatalf("%s: Cycles = %d, want %d (the live count)", reason, got, want)
		}
		rec := stagelabels.Record{History: history, Reason: reason}
		action, stall, ok := Next(rec, reason, head)
		if ok || action != "" {
			t.Fatalf("%s: Next = (%q, ok=%v), want no fallback while the PR waits on an incident", reason, action, ok)
		}
		if stall.Spent {
			t.Fatalf("%s: stall.Spent = true, want false", reason)
		}
	}
}
