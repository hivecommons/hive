package stagelabels

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
)

func readyEvidence() Evidence {
	return Evidence{
		Head:        "abc1234567890",
		Verdict:     VerdictApproved,
		Checks:      CheckSummary{Total: 55, Green: 55, Known: true},
		DCO:         DCOYes,
		Soak:        2 * time.Hour,
		SoakElapsed: 2 * time.Hour,
		Cause:       CauseTrust,
	}
}

// TestRouteHumanReady: every gate green and only trust in the way → 090,
// with the digest the entry comment quotes (hivecommons/hive#12528).
func TestRouteHumanReady(t *testing.T) {
	r := RouteHuman(readyEvidence())
	if r.Stage != ReadyForHumanMerge || len(r.Reasons) != 0 || r.LaneReason != "" {
		t.Fatalf("route = %+v", r)
	}
	if r.Summary != "verdict approved @abc1234, 55/55 checks green, DCO yes, soak 2h0m0s elapsed" {
		t.Fatalf("summary = %q", r.Summary)
	}
	got := ReadyComment(r, "`role/newcomer` (below require_tiers)")
	if !strings.HasPrefix(got, ReadyCommentMarker+"\nReady for a human merge: verdict approved @abc1234") || !strings.Contains(got, "Blocked only by `role/newcomer` (below require_tiers).") {
		t.Fatalf("ReadyComment = %q", got)
	}
	if strings.Contains(strings.ToLower(got), "approve\n") {
		t.Fatal("comment must never read as a review approval")
	}
}

// TestRouteHumanFixEvidence: each "do-not-merge" reason sends the PR back
// to the author (071 for a human, 072 for a clanker, 070 when the hive wrote
// it), listing the concrete reason and a lane-vocabulary reason for the nudge.
func TestRouteHumanFixEvidence(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Evidence)
		reason string
		lane   string
	}{
		{"changes_requested", func(e *Evidence) { e.Verdict = VerdictChangesRequested }, "verdict changes_requested @abc1234", LaneReasonChangesRequested},
		{"red check", func(e *Evidence) {
			e.Checks = CheckSummary{Total: 3, Green: 1, Red: []string{"lint", "unit"}, Known: true}
		}, "red checks: lint, unit", "check-failing:lint"},
		{"dco no", func(e *Evidence) { e.DCO = DCONo }, "DCO sign-off missing", LaneReasonDCOMissing},
		{"conflict", func(e *Evidence) { e.Conflict = true }, "merge conflict with the base branch", LaneReasonConflicting},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := readyEvidence()
			tc.mutate(&e)
			r := RouteHuman(e)
			if r.Stage != NeedsAuthor || len(r.Reasons) != 1 || r.Reasons[0] != tc.reason || r.LaneReason != tc.lane {
				t.Fatalf("route = %+v", r)
			}
			e.AuthorKind = authorkind.Clanker
			if r := RouteHuman(e); r.Stage != ReturnedToContributor || r.LaneReason != tc.lane {
				t.Fatalf("clanker route = %+v", r)
			}
			e.AuthorKind = authorkind.Hive
			if r := RouteHuman(e); r.Stage != Fixing {
				t.Fatalf("hive-kind route = %+v", r)
			}
			e.AuthorKind = authorkind.Unknown
			e.SelfAuthored = true
			if r := RouteHuman(e); r.Stage != Fixing {
				t.Fatalf("self-authored route = %+v", r)
			}
		})
	}
	// Fix evidence beats everything else, even a hold or a sentinel alert
	// (#12471: sentinel + conflicts → 07x, the author must rebase first).
	e := readyEvidence()
	e.Sentinel, e.Conflict = true, true
	e.Holds = []string{"hold"}
	if r := RouteHuman(e); r.Stage != NeedsAuthor || r.LaneReason != LaneReasonConflicting {
		t.Fatalf("sentinel+conflict route = %+v", r)
	}
	// Several reasons are all listed; the first sets the lane reason.
	e = readyEvidence()
	e.Verdict, e.DCO = VerdictChangesRequested, DCONo
	if r := RouteHuman(e); len(r.Reasons) != 2 || r.LaneReason != LaneReasonChangesRequested {
		t.Fatalf("multi-reason route = %+v", r)
	}
	// Red CI on a clanker's PR goes back to the clanker (072) even when the
	// reviewer also said requires_human: a failing check is the author's to
	// fix first and never alone parks the PR at 085 (hivecommons/hive#15722).
	e = readyEvidence()
	e.AuthorKind = authorkind.Clanker
	e.Verdict = VerdictRequiresHuman
	e.Checks = CheckSummary{Total: 2, Green: 1, Red: []string{"unit"}, Known: true}
	if r := RouteHuman(e); r.Stage != ReturnedToContributor || r.LaneReason != "check-failing:unit" {
		t.Fatalf("clanker red CI + requires_human route = %+v", r)
	}
}

// TestRouteHumanPendingStaysAtReview: no current-head verdict, on any head
// or one nothing has reported on yet, is 050; an approved head nothing has
// reported on is 060. Never 090 either way.
func TestRouteHumanPendingStaysAtReview(t *testing.T) {
	e := readyEvidence()
	e.Verdict = VerdictPending
	if r := RouteHuman(e); r.Stage != ReviewPending {
		t.Fatalf("pending verdict route = %+v", r)
	}
	e.HeadFresh = true
	e.Checks = CheckSummary{Known: true}
	if r := RouteHuman(e); r.Stage != ReviewPending {
		t.Fatalf("fresh head + pending verdict route = %+v", r)
	}
	// A fresh head with an approve verdict for it was 050 "no reviewer
	// verdict" here, which the same head left for 060 whenever the check
	// read failed. The reviewer has answered for this head, so it waits at
	// 060 for its checks, still never 090.
	e = readyEvidence()
	e.HeadFresh = true
	e.Checks = CheckSummary{Known: true}
	if r := RouteHuman(e); r.Stage != Reviewed || !containsString(r.Reasons, "no check has reported on this head yet") {
		t.Fatalf("fresh head + approve route = %+v", r)
	}
	// A hold rides the same 060 as a gate.
	e.Holds = []string{"hold"}
	if r := RouteHuman(e); r.Stage != Reviewed || len(r.Gates) == 0 {
		t.Fatalf("fresh head + approve + hold route = %+v", r)
	}
	// A requires_human verdict for that head is an answer as well: the PR
	// is a decision, not a wait (hivecommons/hive#13115).
	e = readyEvidence()
	e.HeadFresh = true
	e.Checks = CheckSummary{Known: true}
	e.Verdict = VerdictRequiresHuman
	if r := RouteHuman(e); r.Stage != NeedsDecision {
		t.Fatalf("fresh head + requires_human route = %+v", r)
	}
	e.Cause = CauseDecision
	if r := RouteHuman(e); r.Stage != NeedsDecision {
		t.Fatalf("fresh head + requires_human decision route = %+v", r)
	}
}

func TestRouteHumanPausedReviewersWait(t *testing.T) {
	e := readyEvidence()
	e.Verdict, e.ReviewPaused = VerdictPending, true
	r := RouteHuman(e)
	if r.Stage != ReviewPending || len(r.Reasons) != 1 || r.Reasons[0] != ReviewersPausedReason {
		t.Fatalf("paused reviewers = %+v", r)
	}
	for _, want := range []string{"reviewer agents are paused", "Claude sign-in expired", "signs the hive back in"} {
		if !strings.Contains(r.Reasons[0], want) {
			t.Fatalf("pause reason missing %q: %s", want, r.Reasons[0])
		}
	}
	if strings.Contains(r.Reasons[0], "never") || strings.Contains(r.Reasons[0], "no reviewer agent is configured") {
		t.Fatalf("pause described as permanent: %+v", r)
	}
	e.Verdict = VerdictApproved
	if r := RouteHuman(e); r.Stage != ReadyForHumanMerge {
		t.Fatalf("pause must not erase an approval: %+v", r)
	}
	e.Verdict = VerdictRequiresHuman
	if r := RouteHuman(e); r.Stage != NeedsDecision {
		t.Fatalf("pause must not erase a real decision: %+v", r)
	}
	e.Verdict, e.DecisionParked = VerdictPending, true
	if r := RouteHuman(e); r.Stage != NeedsDecision {
		t.Fatalf("pause must not release an explicit decision park: %+v", r)
	}
}

// TestRouteHumanApprovedFreshHeadIsReviewed: a sentinel-blocked
// contributor PR whose head the reviewer approved, while its workflow runs
// wait for a maintainer's "Approve and run", so nothing has reported on
// it. The route is 060 with the sentinel as the gate whether the check
// read succeeded (fresh head, required check missing or required set
// unknown) or failed: the same head no longer flips 050 and 060 on the
// read. A head with no verdict yet is still 050, and a requires_human
// verdict still asks for the decision.
func TestRouteHumanApprovedFreshHeadIsReviewed(t *testing.T) {
	const sentinelGate = "a sentinel alert is open on this PR"
	base := func() Evidence {
		return Evidence{
			Head:       "aff9bf545ee76ef183279676b17eb59f2bcc7a01",
			Verdict:    VerdictApproved,
			HeadFresh:  true,
			Checks:     CheckSummary{Known: true, Missing: []string{"Unit tests"}},
			Sentinel:   true,
			Cause:      CauseTrust,
			AuthorKind: authorkind.Clanker,
		}
	}
	cases := []struct {
		name   string
		mutate func(*Evidence)
		want   Stage
		reason string
	}{
		{"fresh head, required check missing", func(*Evidence) {}, Reviewed, "no check has reported on this head yet"},
		{"fresh head, required set unknown", func(e *Evidence) { e.Checks.Missing = nil }, Reviewed, "no check has reported on this head yet"},
		{"check read failed", func(e *Evidence) { e.HeadFresh, e.Checks = false, CheckSummary{} }, Reviewed, "checks could not be read"},
		{"fresh head, no verdict yet", func(e *Evidence) { e.Verdict = VerdictPending }, ReviewPending, "no reviewer verdict for this head yet"},
		{"fresh head, requires_human", func(e *Evidence) { e.Verdict = VerdictRequiresHuman }, NeedsDecision, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := base()
			tc.mutate(&e)
			r := RouteHuman(e)
			if r.Stage != tc.want {
				t.Fatalf("stage = %v, want %v (route %+v)", r.Stage, tc.want, r)
			}
			if r.Stage == ReadyForHumanMerge {
				t.Fatalf("route = %+v: a head nothing has reported on is never 090", r)
			}
			if tc.reason != "" && !containsString(r.Reasons, tc.reason) {
				t.Fatalf("reasons = %v, want %q", r.Reasons, tc.reason)
			}
			if !containsString(r.Gates, sentinelGate) {
				t.Fatalf("gates = %v, want the sentinel gate kept", r.Gates)
			}
		})
	}
}

// TestRouteHumanGates: holds prevent 090, while a sentinel alone remains a
// gate on the progress stage. Earlier author and pending stages are preserved.
func TestRouteHumanGates(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Evidence)
		want   string
		stage  Stage
	}{
		{"sentinel", func(e *Evidence) { e.Sentinel = true }, "a sentinel alert is open on this PR", ReadyForHumanMerge},
		{"hold", func(e *Evidence) { e.Holds = Holds([]string{"Hold", "kind/bug"}) }, "the `hold` label is set", NeedsDecision},
		{"do-not-merge family", func(e *Evidence) { e.Holds = Holds([]string{"do-not-merge/work-in-progress"}) }, "the `do-not-merge/work-in-progress` label is set", NeedsDecision},
		{"needs-decision", func(e *Evidence) { e.Holds = Holds([]string{"needs-decision"}) }, "the `needs-decision` label is set", NeedsDecision},
		{"ready-for-review", func(e *Evidence) { e.Holds = Holds([]string{"ready-for-review"}) }, "the `ready-for-review` label is set", ReadyForHumanMerge},
		{"decision-needed", func(e *Evidence) { e.Holds = Holds([]string{"decision-needed"}) }, "the `decision-needed` label is set", NeedsDecision},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := readyEvidence()
			tc.mutate(&e)
			r := RouteHuman(e)
			if r.Stage != tc.stage || !containsString(r.Reasons, tc.want) || !containsString(r.Gates, tc.want) {
				t.Fatalf("route = %+v", r)
			}
			if tc.stage == NeedsDecision {
				if got := DecisionActions(r); !strings.Contains(got, "remove that label") {
					t.Fatalf("DecisionActions = %q", got)
				}
			} else if got := ReadyComment(r, "`role/newcomer`"); !strings.Contains(got, "Held: "+tc.want+". The hive never merges this head while the gate stands.") || strings.Contains(got, "Blocked only by") {
				t.Fatalf("ReadyComment = %q", got)
			}
			// The gate rides every stage: CI pending keeps 060, no verdict
			// keeps 050, a changes_requested verdict goes back to the author
			// without the gate in the author's instruction.
			pending := e
			pending.Checks = CheckSummary{Total: 55, Green: 54, Pending: 1, Known: true}
			if r := RouteHuman(pending); r.Stage != Reviewed || !containsString(r.Reasons, tc.want) {
				t.Fatalf("pending route = %+v", r)
			}
			fresh := e
			fresh.Verdict = VerdictPending
			if r := RouteHuman(fresh); r.Stage != ReviewPending || !containsString(r.Reasons, tc.want) {
				t.Fatalf("fresh route = %+v", r)
			}
			red := e
			red.Verdict = VerdictChangesRequested
			if r := RouteHuman(red); r.Stage != NeedsAuthor || containsString(r.Reasons, tc.want) || !containsString(r.Gates, tc.want) {
				t.Fatalf("changes_requested route = %+v", r)
			}
		})
	}
	e := readyEvidence()
	e.Sentinel = true
	e.Holds = []string{"hold"}
	r := RouteHuman(e)
	if r.Stage != NeedsDecision || len(r.Gates) != 2 || !strings.Contains(DecisionActions(r), "remove that label") {
		t.Fatalf("multi-gate route = %+v / %q", r, DecisionActions(r))
	}
	// A hive superseding PR's own hard stop already names the gate at 085.
	hs := readyEvidence()
	hs.Sentinel, hs.HiveSuperseder, hs.HiveSupersederHardStop = true, true, HiveSupersederHardStopSentinel
	if r := RouteHuman(hs); r.Stage != NeedsDecision || len(r.Gates) != 0 {
		t.Fatalf("hard-stop route = %+v", r)
	}
}

// TestRouteHumanDecision: no reviewer, a requires_human verdict, or a
// non-trust human-only lane rule → 085 naming the decision owed.
func TestRouteHumanDecision(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Evidence)
		want   string
	}{
		{"no reviewer", func(e *Evidence) { e.Verdict = VerdictUnavailable }, "no reviewer agent is configured, so this head will never get a swarm verdict"},
		{"requires_human", func(e *Evidence) { e.Verdict = VerdictRequiresHuman }, "the reviewer swarm returned `requires_human` @abc1234"},
		{"requires_human question", func(e *Evidence) {
			e.Verdict = VerdictRequiresHuman
			e.DecisionQuestion = "@clubanderson should decide whether to land this now."
		}, "reviewer question: @clubanderson should decide whether to land this now."},
		{"requires_human finding", func(e *Evidence) {
			e.Verdict = VerdictRequiresHuman
			e.DecisionQuestion = "close in favour of #15309?"
			e.DecisionFinding = "duplicate: the review found this change already landed or open elsewhere"
		}, "the review found: duplicate: the review found this change already landed or open elsewhere"},
		{"requires_human summary", func(e *Evidence) {
			e.Verdict = VerdictRequiresHuman
			e.HumanSummaries = []string{"security requires human: relay owner should confirm before merge"}
		}, "reviewer summary: security requires human: relay owner should confirm before merge"},
		{"lane rule", func(e *Evidence) { e.Cause, e.CauseReason = CauseDecision, "the lane excludes `workflow-paths` edits" }, "the lane excludes `workflow-paths` edits"},
		{"lane rule unnamed", func(e *Evidence) { e.Cause = CauseDecision }, decisionConsequenceReason},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := readyEvidence()
			tc.mutate(&e)
			r := RouteHuman(e)
			if r.Stage != NeedsDecision || !containsString(r.Reasons, tc.want) {
				t.Fatalf("route = %+v", r)
			}
			got := DecisionComment(r)
			if !strings.Contains(got, tc.want) || !strings.Contains(got, "Head: ") {
				t.Fatalf("DecisionComment = %q", got)
			}
		})
	}
	e := readyEvidence()
	e.Verdict = VerdictUnavailable
	e.Holds = []string{"hold"}
	r := RouteHuman(e)
	if len(r.Reasons) != 2 || !strings.Contains(DecisionComment(r), "\n- the `hold` label is set\n") {
		t.Fatalf("multi-reason decision = %+v / %q", r, DecisionComment(r))
	}
}

// TestRouteHumanApproved: a trusted merger's approval on the head is the
// human decision (hivecommons/hive#14568, rationguard#401). It settles a
// requires_human verdict, and with a manual-merge lane rule — the hive never
// merges CI workflow edits itself — it moves the PR to 090 with the one
// step left named: the merge click. An outstanding hold, a reviewer-less
// verdict, or a fork guard keeps the 085 decision. A sentinel alone remains
// a gate on 090; a rule the person has not approved stays 085 as before.
func TestRouteHumanApproved(t *testing.T) {
	const workflow = "the PR edits CI workflow / action files, which the lane never merges unattended"
	manual := func(e *Evidence) {
		e.Cause, e.CauseReason, e.ManualMergeRule, e.LaneReason = CauseDecision, workflow, true, "contributor-lane:workflow-path"
	}
	cases := []struct {
		name           string
		mutate         func(*Evidence)
		wantStage      Stage
		wantManual     bool
		wantLaneReason string
		wantReason     string
		wantNoReason   string
	}{
		{
			name:         "requires_human approved, trust cause",
			mutate:       func(e *Evidence) { e.Verdict, e.HumanApprover = VerdictRequiresHuman, "octocat" },
			wantStage:    ReadyForHumanMerge,
			wantNoReason: "requires_human",
		},
		{
			name: "requires_human approved, workflow-path rule",
			mutate: func(e *Evidence) {
				e.Verdict, e.HumanApprover = VerdictRequiresHuman, "clubanderson"
				manual(e)
			},
			wantStage: ReadyForHumanMerge, wantManual: true,
			wantLaneReason: "contributor-lane:workflow-path" + HumanApprovedReasonSuffix + "clubanderson",
			wantReason:     workflow + "; @clubanderson approved this head, so the only step left is the merge",
			wantNoReason:   "requires_human",
		},
		{
			name:           "swarm approved, workflow-path rule, human approved",
			mutate:         func(e *Evidence) { e.HumanApprover = "octocat"; manual(e) },
			wantStage:      ReadyForHumanMerge,
			wantManual:     true,
			wantLaneReason: "contributor-lane:workflow-path" + HumanApprovedReasonSuffix + "octocat",
			wantReason:     workflow + "; @octocat approved this head",
		},
		{
			name:       "workflow-path rule, nobody approved yet",
			mutate:     manual,
			wantStage:  NeedsDecision,
			wantReason: workflow,
		},
		{
			name:       "requires_human, nobody approved yet",
			mutate:     func(e *Evidence) { e.Verdict = VerdictRequiresHuman; manual(e) },
			wantStage:  NeedsDecision,
			wantReason: "the reviewer swarm returned `requires_human` @abc1234",
		},
		{
			// The gate rides the approved manual-merge route as a pill
			// (hivecommons/hive#17327); the merge click still waits on it.
			name: "approved but the sentinel label is still on",
			mutate: func(e *Evidence) {
				e.Verdict, e.HumanApprover, e.Sentinel = VerdictRequiresHuman, "octocat", true
				manual(e)
			},
			wantStage: ReadyForHumanMerge, wantManual: true,
			wantLaneReason: "contributor-lane:workflow-path" + HumanApprovedReasonSuffix + "octocat",
			wantReason:     "a sentinel alert is open on this PR",
		},
		{
			name: "approved but a hold label is set",
			mutate: func(e *Evidence) {
				e.HumanApprover, e.Holds = "octocat", Holds([]string{"hold"})
				manual(e)
			},
			wantStage:  NeedsDecision,
			wantReason: "the `hold` label is set",
		},
		{
			name:       "approved but no reviewer configured",
			mutate:     func(e *Evidence) { e.Verdict, e.HumanApprover = VerdictUnavailable, "octocat"; manual(e) },
			wantStage:  NeedsDecision,
			wantReason: "no reviewer agent is configured, so this head will never get a swarm verdict",
		},
		{
			name: "approved, lane rule that is not a manual-merge rule",
			mutate: func(e *Evidence) {
				e.HumanApprover, e.Cause, e.CauseReason = "octocat", CauseDecision, "the reporter-trust hold is in place"
			},
			wantStage:  NeedsDecision,
			wantReason: "the reporter-trust hold is in place",
		},
		{
			name: "approved manual rule still waits for pending checks",
			mutate: func(e *Evidence) {
				e.HumanApprover = "octocat"
				e.Checks = CheckSummary{Total: 55, Green: 54, Pending: 1, Known: true}
				manual(e)
			},
			wantStage:  Reviewed,
			wantReason: "1 check(s) still running",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := readyEvidence()
			tc.mutate(&e)
			r := RouteHuman(e)
			if r.Stage != tc.wantStage || r.ManualMerge != tc.wantManual || r.LaneReason != tc.wantLaneReason {
				t.Fatalf("route = %+v, want stage %s manual %v lane %q", r, tc.wantStage, tc.wantManual, tc.wantLaneReason)
			}
			if r.HumanApprover != e.HumanApprover {
				t.Fatalf("route approver = %q, want %q", r.HumanApprover, e.HumanApprover)
			}
			joined := strings.Join(r.Reasons, "\n")
			if tc.wantReason != "" && !strings.Contains(joined, tc.wantReason) {
				t.Fatalf("reasons = %q, want %q", joined, tc.wantReason)
			}
			if tc.wantNoReason != "" && strings.Contains(joined, tc.wantNoReason) {
				t.Fatalf("reasons = %q must not mention %q once a human approved", joined, tc.wantNoReason)
			}
			if e.HumanApprover != "" && !strings.Contains(r.Summary, "approved by @"+e.HumanApprover) {
				t.Fatalf("summary = %q must name the approver", r.Summary)
			}
			if tc.wantStage == ReadyForHumanMerge && tc.wantManual {
				got := ReadyComment(r, "`role/newcomer` (below require_tiers)")
				if !strings.Contains(got, "click **Merge**") || strings.Contains(got, "Blocked only by") || !strings.Contains(got, "@"+e.HumanApprover+" approved this head") {
					t.Fatalf("ReadyComment = %q", got)
				}
			}
			if tc.wantStage == NeedsDecision && !strings.Contains(DecisionComment(r), tc.wantReason) {
				t.Fatalf("DecisionComment = %q", DecisionComment(r))
			}
		})
	}
}

func TestHumanApprovedReason(t *testing.T) {
	for _, tc := range []struct{ in, base, approver string }{
		{"contributor-lane:workflow-path:human-approved@octocat", "contributor-lane:workflow-path", "octocat"},
		{"reviewer-verdict:requires_human:human-approved@a-b", "reviewer-verdict:requires_human", "a-b"},
		{"contributor-lane:workflow-path", "contributor-lane:workflow-path", ""},
		{"", "", ""},
	} {
		if base, approver := HumanApprovedReason(tc.in); base != tc.base || approver != tc.approver {
			t.Errorf("HumanApprovedReason(%q) = %q, %q; want %q, %q", tc.in, base, approver, tc.base, tc.approver)
		}
	}
}

// TestRouteHumanWaits: pending checks, unreadable checks, or a soak still
// running keep the PR at 060 so it never claims 090 early.
func TestRouteHumanWaits(t *testing.T) {
	e := readyEvidence()
	e.Checks = CheckSummary{Total: 5, Green: 4, Pending: 1, Known: true}
	if r := RouteHuman(e); r.Stage != Reviewed || r.Reasons[0] != "1 check(s) still running" {
		t.Fatalf("pending checks route = %+v", r)
	}
	e = readyEvidence()
	e.Checks = CheckSummary{}
	if r := RouteHuman(e); r.Stage != Reviewed || r.Reasons[0] != "checks could not be read" {
		t.Fatalf("unknown checks route = %+v", r)
	}
	e = readyEvidence()
	e.SoakElapsed = 30 * time.Minute
	r := RouteHuman(e)
	if r.Stage != Reviewed || r.Reasons[0] != "soak 1h30m0s remaining" || !strings.Contains(r.Summary, "soak 30m0s of 2h0m0s") {
		t.Fatalf("soak route = %+v", r)
	}
	// No soak configured and DCO context absent: neither blocks.
	e = readyEvidence()
	e.Soak, e.SoakElapsed, e.DCO = 0, 0, DCOUnknown
	if r := RouteHuman(e); r.Stage != ReadyForHumanMerge || strings.Contains(r.Summary, "DCO") || strings.Contains(r.Summary, "soak") {
		t.Fatalf("no-soak route = %+v", r)
	}
}

func TestHoldsAndShortSHA(t *testing.T) {
	if got := Holds([]string{"kind/bug", " HOLD ", "do-not-merge", "do-not-merge/hold", "needs-decisions", "holdx"}); strings.Join(got, ",") != "do-not-merge,do-not-merge/hold,hold" {
		t.Fatalf("Holds = %v", got)
	}
	if ShortSHA("abc") != "abc" || ShortSHA(" 0123456789 ") != "0123456" {
		t.Fatal("ShortSHA")
	}
}

func containsString(list []string, want string) bool {
	for _, got := range list {
		if got == want {
			return true
		}
	}
	return false
}

// TestRenamedLabelStillReads: a PR carrying the pre-#12528 spelling reads as
// 090, and Plan swaps it for the new name in one write.
func TestRenamedLabelStillReads(t *testing.T) {
	if got := Current([]string{"kind/bug", "stage/090-needs-human"}); got != ReadyForHumanMerge {
		t.Fatalf("Current(old spelling) = %v", got)
	}
	add, remove := Plan([]string{"stage/090-needs-human", "role/newcomer"}, Desired{Stage: ReadyForHumanMerge, Role: RoleNewcomer})
	if strings.Join(add, ",") != "stage/090-ready-for-human-merge" || strings.Join(remove, ",") != "stage/090-needs-human" {
		t.Fatalf("Plan add=%v remove=%v", add, remove)
	}
	add, remove = Plan([]string{"stage/090-needs-human"}, Desired{Stage: ReturnedToContributor})
	if strings.Join(add, ",") != "stage/072-returned-to-contributor" || strings.Join(remove, ",") != "stage/090-needs-human" {
		t.Fatalf("Plan to 072 add=%v remove=%v", add, remove)
	}
}

// TestEntryCommentedResetsOnStageChange: the 085/090 entry comment is posted
// once per visit — the flag survives same-stage observations and clears when
// the stage changes.
func TestEntryCommentedResetsOnStageChange(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	st := NewStore(filepath.Join(t.TempDir(), "s.json"), func() time.Time { return now })
	key := Key("o/r", 12528)
	st.Observe(key, ReadyForHumanMerge, "untrusted-author-role")
	st.MarkEntryCommented(key, "h1")
	st.Observe(key, ReadyForHumanMerge, "untrusted-author-role")
	if rec, _ := st.Get(key); !rec.EntryCommented {
		t.Fatalf("same-stage observation cleared the flag: %+v", rec)
	}
	st.Observe(key, NeedsDecision, "excluded-label:hold")
	if rec, _ := st.Get(key); rec.EntryCommented {
		t.Fatalf("stage flip kept the flag: %+v", rec)
	}
	st.MarkEntryCommented(key, "h1")
	if rec, _ := st.Get(key); rec.EntryCommentedHead != "h1" || rec.EntryCommentedStage != NeedsDecision {
		t.Fatalf("head/stage not recorded: %+v", rec)
	}
	st.Observe(key, ReviewPending, "review-requested")
	st.Observe(key, NeedsDecision, "excluded-label:hold")
	if rec, _ := st.Get(key); rec.EntryCommented || rec.EntryCommentedHead != "h1" || rec.EntryCommentedStage != NeedsDecision {
		t.Fatalf("flap reset the per-head record: %+v", rec)
	}
	st.MarkEntryCommented(key, "h1")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	st2 := NewStore(st.path, func() time.Time { return now })
	if err := st2.Load(); err != nil {
		t.Fatal(err)
	}
	if rec, _ := st2.Get(key); !rec.EntryCommented || rec.Stage != NeedsDecision {
		t.Fatalf("flag not persisted: %+v", rec)
	}
	st.MarkEntryCommented("missing", "h1")
}

// TestDecisionCommentNamesActionsForSelfAuthoredRequiresHuman pins
// hivecommons/hive#13041: the 085 comment on a hive-authored PR parked on
// `requires_human` says what a maintainer can do — approve the head, or
// request changes (review or `/hive decision`) and the hive pushes the fix.
func TestDecisionCommentNamesActionsForSelfAuthoredRequiresHuman(t *testing.T) {
	e := readyEvidence()
	e.SelfAuthored = true
	e.Verdict = VerdictRequiresHuman
	r := RouteHuman(e)
	if r.Stage != NeedsDecision || !r.SelfAuthored || r.Verdict != VerdictRequiresHuman || r.Head != e.Head {
		t.Fatalf("route = %+v", r)
	}
	got := DecisionComment(r)
	for _, want := range []string{
		"**What to do:** approve this head (`abc1234`) to merge as-is",
		"*changes requested* review",
		"`/hive decision <what to change>`",
		"the hive will push the fix",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("DecisionComment missing %q:\n%s", want, got)
		}
	}

	if !strings.Contains(got, "`/hive approve` reply posted after the verdict") {
		t.Fatalf("DecisionComment does not name the `/hive approve` release:\n%s", got)
	}
}

// TestDecisionCommentNamesActionsPerLane pins hivecommons/hive#13087: the
// 085 comment names what clears the park on every lane, not only on a
// hive-authored PR — a trusted merger's approval (review or `/hive approve`
// reply) for `requires_human`, the label a person must clear for a hold or
// sentinel park, and a manual merge where the lane rule allows nothing else.
func TestDecisionCommentNamesActionsPerLane(t *testing.T) {
	human := readyEvidence()
	human.Verdict = VerdictRequiresHuman
	r := RouteHuman(human)
	if r.Stage != NeedsDecision || r.SelfAuthored {
		t.Fatalf("route = %+v", r)
	}
	got := DecisionComment(r)
	for _, want := range []string{
		"**What to do:** a trusted merger approves this head (`abc1234`)",
		"GitHub **Approve** review",
		"`/hive approve` reply posted after the verdict",
		"does not push to a PR it did not open",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("contributor-lane DecisionComment missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "/hive decision") {
		t.Fatalf("contributor-lane comment promises a hive push:\n%s", got)
	}

	// Holds on otherwise ready heads park at 085 until their labels are lifted.
	held := readyEvidence()
	held.SelfAuthored = true
	held.Holds = Holds([]string{"hold", "do-not-merge/wip"})
	r = RouteHuman(held)
	if r.Stage != NeedsDecision || len(r.Gates) != 2 {
		t.Fatalf("hold route = %+v", r)
	}
	if got := DecisionComment(r); !strings.Contains(got, "do-not-merge/wip") || !strings.Contains(got, "`hold`") {
		t.Fatalf("held comment does not name the labels to clear:\n%s", got)
	} else if strings.Contains(got, "approve this head") {
		t.Fatalf("held comment offers an approval as the way out:\n%s", got)
	}
	if got := DecisionComment(r); strings.Contains(got, "approve this head") {
		t.Fatalf("hold gate offers an approval as the way out:\n%s", got)
	}

	sentinel := readyEvidence()
	sentinel.Sentinel = true
	r = RouteHuman(sentinel)
	if r.Stage != ReadyForHumanMerge || len(r.Gates) != 1 {
		t.Fatalf("sentinel route = %+v", r)
	}
	if got := ReadyComment(r, ""); !strings.Contains(got, "Held: a sentinel alert is open on this PR.") || !strings.Contains(got, "resolve the sentinel alert") {
		t.Fatalf("sentinel gate does not name the action:\n%s", got)
	}

	manual := readyEvidence()
	manual.Verdict = VerdictRequiresHuman
	manual.Holds = Holds([]string{"hold"})
	manual.ManualMerge = true
	r = RouteHuman(manual)
	if !r.ManualMerge {
		t.Fatalf("ManualMerge not carried onto the route: %+v", r)
	}
	got = DecisionComment(r)
	if !strings.Contains(got, "**What to do:** a maintainer must review and merge this PR manually") {
		t.Fatalf("manual-merge lane does not say so:\n%s", got)
	}
	if strings.Contains(got, "approves this head") || strings.Contains(got, "remove that label") {
		t.Fatalf("manual-merge lane offers an override:\n%s", got)
	}
	if a := DecisionActions(r); strings.Contains(a, "\n- ") {
		t.Fatalf("manual-merge action must stand alone: %q", a)
	}

	// Several applicable steps render as a list; none → no section.
	multi := readyEvidence()
	multi.Verdict = VerdictRequiresHuman
	multi.Sentinel = true
	if got := DecisionComment(RouteHuman(multi)); !strings.Contains(got, "**What to do:**\n\n- a trusted merger approves") || !strings.Contains(got, "\n- one action answers both the approval above and the sentinel alert") {
		t.Fatalf("multiple steps not listed:\n%s", got)
	}
	if got := DecisionActions(Route{Stage: ReadyForHumanMerge, Verdict: VerdictRequiresHuman}); got != "" {
		t.Fatalf("actions on a non-085 route: %q", got)
	}
	cause := readyEvidence()
	cause.Cause = CauseDecision
	cause.CauseReason = "the approval desk withheld this merge"
	if got := DecisionComment(RouteHuman(cause)); strings.Contains(got, "What to do") {
		t.Fatalf("actions offered when nothing here applies:\n%s", got)
	}
}

// TestDecisionActionsWorkflowFenceApprovalReleases pins
// projectbluefin/testsuite#1037: since hivecommons/hive#14664 a trusted
// merger's Approve review on the head releases the workflow-path fence, so
// the 085 actions ask for that review (and still list the sentinel alert
// and hold labels a person must clear) instead of saying no approval helps.
// An absolute rule keeps the manual-merge text.
func TestDecisionActionsWorkflowFenceApprovalReleases(t *testing.T) {
	e := readyEvidence()
	e.Verdict = VerdictRequiresHuman
	e.Sentinel = true
	e.Holds = Holds([]string{"hold"})
	e.ManualMerge = true
	e.ApprovalReleasesFence = true
	r := RouteHuman(e)
	if r.Stage != NeedsDecision || !r.ManualMerge || !r.ApprovalReleasesFence {
		t.Fatalf("route = %+v", r)
	}
	got := DecisionComment(r)
	for _, want := range []string{
		"Needs a decision, not a merge",
		"**What to do:**\n\n- a trusted merger approves this head (`abc1234`) with a GitHub **Approve** review",
		"releases the workflow-path fence (it holds CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files) and settles the reviewer's `requires_human` verdict",
		"the hive merges the PR once the other gates clear",
		"a `/hive approve` reply does not release the fence",
		"\n- one action answers both the approval above and the sentinel alert: **Approve** on this PR's row in the hive dashboard's Activity monitor",
		"records the approval and clears the alert's label",
		"a typed `/hive decision approve` reply approves but leaves the label for a maintainer to remove",
		"\n- resolve the reason for `hold` and have a maintainer remove that label",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("releasable-fence DecisionComment missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"merge this PR manually", "does not override", "Needs a manual merge decision"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("releasable-fence DecisionComment says %q:\n%s", unwanted, got)
		}
	}

	// Without a requires_human verdict the review only releases the fence.
	plain := readyEvidence()
	plain.ManualMerge = true
	plain.ApprovalReleasesFence = true
	plain.Cause = CauseDecision
	plain.CauseReason = "the PR edits CI workflow / action files: awaiting owner approval"
	if got := DecisionActions(RouteHuman(plain)); !strings.HasPrefix(got, "**What to do:** a trusted merger approves this head") || strings.Contains(got, "requires_human") {
		t.Fatalf("plain releasable fence actions = %q", got)
	}

	// ApprovalReleasesFence means nothing without a manual-merge reason.
	stray := readyEvidence()
	stray.Sentinel = true
	stray.ApprovalReleasesFence = true
	if r := RouteHuman(stray); r.ApprovalReleasesFence || strings.Contains(DecisionActions(r), "workflow-file fence") {
		t.Fatalf("fence release offered without a fence: %+v", r)
	}

	// An absolute rule (release off, App lacks workflows, tests removed,
	// human-merge path) keeps today's text.
	absolute := e
	absolute.ApprovalReleasesFence = false
	r = RouteHuman(absolute)
	if got := DecisionActions(r); got != "**What to do:** a maintainer must review and merge this PR manually; an approving review or `/hive approve` does not override this lane's manual-merge rule." {
		t.Fatalf("absolute rule actions = %q", got)
	}
	if !strings.Contains(DecisionComment(r), "Needs a manual merge decision") {
		t.Fatalf("absolute rule header:\n%s", DecisionComment(r))
	}
}

// TestEntryCommentedCauses: each distinct cause is remembered per
// stage+head, a new head or stage starts the list over, and a record from
// before causes were kept counts every cause as explained.
func TestEntryCommentedCauses(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	st := NewStore(filepath.Join(t.TempDir(), "s.json"), func() time.Time { return now })
	key := Key("o/r", 250)
	sentinel := EntryCause([]string{"a sentinel alert is open on this PR"})
	workflow := EntryCause([]string{"the PR edits CI workflow / action files"})
	if sentinel == workflow || sentinel == "" || EntryCause(nil) != "" {
		t.Fatalf("EntryCause digests: %q %q", sentinel, workflow)
	}
	st.Observe(key, NeedsDecision, "contributor-lane:sentinel-blocked")
	rec, _ := st.Get(key)
	if rec.EntryCommentExplains("h1", sentinel) {
		t.Fatal("nothing posted yet")
	}
	st.MarkEntryCommentedCause(key, "h1", sentinel)
	rec, _ = st.Get(key)
	if !rec.EntryCommentExplains("h1", sentinel) || rec.EntryCommentExplains("h1", workflow) || rec.EntryCommentExplains("h2", sentinel) {
		t.Fatalf("after sentinel: %+v", rec)
	}
	st.MarkEntryCommentedCause(key, "h1", workflow)
	st.MarkEntryCommentedCause(key, "h1", workflow)
	rec, _ = st.Get(key)
	if !rec.EntryCommentExplains("h1", workflow) || len(rec.EntryCommentedCauses) != 2 {
		t.Fatalf("after workflow: %+v", rec)
	}
	// Plain MarkEntryCommented keeps the list; a new head resets it.
	st.MarkEntryCommented(key, "h1")
	if rec, _ = st.Get(key); len(rec.EntryCommentedCauses) != 2 {
		t.Fatalf("cause-less mark dropped causes: %+v", rec)
	}
	st.MarkEntryCommentedCause(key, "h2", workflow)
	rec, _ = st.Get(key)
	if rec.EntryCommentedHead != "h2" || len(rec.EntryCommentedCauses) != 1 || rec.EntryCommentExplains("h2", sentinel) {
		t.Fatalf("new head kept old causes: %+v", rec)
	}
	// Legacy record: commented, no causes → everything counts as explained.
	legacy := Record{Stage: NeedsDecision, EntryCommented: true, EntryCommentedStage: NeedsDecision, EntryCommentedHead: "h1"}
	if !legacy.EntryCommentExplains("h1", workflow) || legacy.EntryCommentExplains("h2", workflow) {
		t.Fatal("legacy record semantics")
	}
}

// TestDecisionQuestionPlaceholderMention: a reviewer question addressed to
// the policy example's `@maintainer` placeholder is flagged in the 085
// comment, a real login is quoted as-is.
func TestDecisionQuestionPlaceholderMention(t *testing.T) {
	for q, want := range map[string]bool{
		"@maintainer: confirm this CI permissions change may land.":  true,
		"@maintainers should decide whether to keep the flag.":       true,
		"@clubanderson should decide whether a release may survive.": false,
		"@maintainer-bot owns this":                                  false,
		"the maintainer should decide":                               false,
	} {
		if got := decisionQuestionPlaceholderMention(q); got != want {
			t.Errorf("%q: got %v want %v", q, got, want)
		}
	}
	base := Evidence{Head: "989908e", Verdict: VerdictRequiresHuman, Checks: CheckSummary{Total: 6, Green: 6, Known: true}, DCO: DCOYes, Cause: CauseDecision, SelfAuthored: true}
	e := base
	e.DecisionQuestion = "@maintainer: confirm this CI permissions change may land."
	r := RouteHuman(e)
	if r.Stage != NeedsDecision || !strings.Contains(strings.Join(r.Reasons, "\n"), "named no specific person") {
		t.Fatalf("placeholder not flagged: %+v", r)
	}
	e = base
	e.DecisionQuestion = "@clubanderson should decide whether a release may survive."
	if r := RouteHuman(e); strings.Contains(strings.Join(r.Reasons, "\n"), "named no specific person") {
		t.Fatalf("real login flagged: %+v", r)
	}
}

// TestRouteHumanForkGuard: a red check that refuses the PR only because it
// is from a fork is a maintainer's, not the author's: 085 naming the check,
// never the fixing stage, even before the reviewer answers. Any other red
// check still sends the PR back to its author (hivecommons/hive#14273). The
// ask says a run on an earlier head does not cover this one: a rebase with
// the same patch still changes the base (projectbluefin/utah-packages#917).
func TestRouteHumanForkGuard(t *testing.T) {
	e := readyEvidence()
	e.Cause = CauseDecision
	e.AuthorKind = authorkind.Clanker
	e.Verdict = VerdictPending
	e.Checks = CheckSummary{Total: 5, Green: 4, Red: []string{"Canary"}, Known: true}
	e.ForkGuard = []string{"Canary"}
	r := RouteHuman(e)
	const want = "check `Canary` refuses pull requests from a fork, so neither the author nor the hive can turn it green: a maintainer must push this branch to the repository (or run or approve it for head `abc1234` as the repository requires). A run that passed on an earlier head does not cover `abc1234`, even when the change itself is the same: a rebase or a merge of the base changes the code the check runs. The check's own failure message on this head says what to run"
	if r.Stage != NeedsDecision || r.LaneReason != LaneReasonForkGuardPrefix+"Canary" || !containsString(r.Reasons, want) {
		t.Fatalf("fork-guard route = %+v", r)
	}
	if containsString(r.Reasons, decisionConsequenceReason) {
		t.Fatalf("fork-guard route names the generic lane rule: %+v", r)
	}
	if got := DecisionComment(r); !strings.Contains(got, want) {
		t.Fatalf("DecisionComment = %q", got)
	}
	two := e
	two.ForkGuard = []string{"Canary", "Publish"}
	two.Checks.Red = []string{"Canary", "Publish"}
	const wantTwo = "checks `Canary`, `Publish` refuse pull requests from a fork, so neither the author nor the hive can turn them green: a maintainer must push this branch to the repository (or run or approve them for head `abc1234` as the repository requires). A run that passed on an earlier head does not cover `abc1234`, even when the change itself is the same: a rebase or a merge of the base changes the code the checks run. Each check's own failure message on this head says what to run"
	if r := RouteHuman(two); r.Stage != NeedsDecision || r.LaneReason != LaneReasonForkGuardPrefix+"Canary,Publish" || !containsString(r.Reasons, wantTwo) {
		t.Fatalf("two fork-guard checks route = %+v", r)
	}
	// The fork guard is the recorded reason whatever lane reason handed the
	// PR over (a gate such as sentinel-blocked, projectbluefin/utah-packages
	// #1258); a requires_human question owed beside it keeps the verdict's.
	gate := e
	gate.Cause, gate.LaneReason, gate.Sentinel = CauseTrust, "contributor-lane:sentinel-blocked", true
	if r := RouteHuman(gate); r.Stage != NeedsDecision || r.LaneReason != LaneReasonForkGuardPrefix+"Canary" || !containsString(r.Reasons, want) || !containsString(r.Gates, "a sentinel alert is open on this PR") {
		t.Fatalf("fork-guard route under a sentinel gate = %+v", r)
	}
	asks := forkGuardFenceEvidence()
	if r := RouteHuman(asks); r.Stage != NeedsDecision || r.LaneReason != "" {
		t.Fatalf("fork guard beside a requires_human question: route = %+v, want 085 with no fork-guard reason", r)
	}
	e.Checks.Red = []string{"Canary", "unit"}
	if r := RouteHuman(e); r.Stage != ReturnedToContributor || r.LaneReason != "check-failing:unit" || !containsString(r.Reasons, "red checks: unit") {
		t.Fatalf("fork-guard + other red route = %+v", r)
	}
	e.Checks.Red = []string{"Canary"}
	e.ForkGuard = nil
	if r := RouteHuman(e); r.Stage != ReturnedToContributor || r.LaneReason != "check-failing:Canary" {
		t.Fatalf("no fork-guard evidence route = %+v", r)
	}
}

// hivecommons/hive#20750: a requires_human verdict on a PR a person pushed
// themselves is the maintainer's decision (085), the same as on a hive or
// clanker PR. It used to route to 071 Needs author (hivecommons/hive#15202),
// leaving the question with an author who cannot settle it. A conflicting
// head is still the author's to rebase (071); a hold or sentinel rides the
// 085 route as a gate; no route emits the retired 071 reason.
func TestRouteHumanPersonRequiresHumanIsDecision(t *testing.T) {
	human := func(e *Evidence) {
		e.AuthorKind = authorkind.Human
		e.Verdict = VerdictRequiresHuman
		e.Cause, e.CauseReason = CauseDecision, ""
		e.DecisionQuestion = "@clubanderson should this land before the freeze?"
	}
	cases := []struct {
		name       string
		mutate     func(*Evidence)
		wantStage  Stage
		wantLane   string
		wantReason string
	}{
		{"human author question → 085", func(e *Evidence) {}, NeedsDecision, "", "reviewer question: @clubanderson should this land before the freeze?"},
		{"human author summary → 085", func(e *Evidence) {
			e.DecisionQuestion = ""
			e.HumanSummaries = []string{"security requires human: confirm the token scope"}
		}, NeedsDecision, "", "reviewer summary: security requires human: confirm the token scope"},
		{"human author conflicting → 071 needs rebase", func(e *Evidence) { e.Conflict = true }, NeedsAuthor, LaneReasonConflicting, "merge conflict with the base branch"},
		{"human author no cause reason → 085", func(e *Evidence) { e.Cause, e.CauseReason = CauseTrust, "" }, NeedsDecision, "", "the reviewer swarm returned `requires_human` @abc1234"},
		{"clanker author → 085", func(e *Evidence) { e.AuthorKind = authorkind.Clanker }, NeedsDecision, "", "the reviewer swarm returned `requires_human` @abc1234"},
		{"hive author → 085", func(e *Evidence) { e.AuthorKind = authorkind.Hive }, NeedsDecision, "", "the reviewer swarm returned `requires_human` @abc1234"},
		{"self-authored → 085", func(e *Evidence) { e.SelfAuthored = true }, NeedsDecision, "", "the reviewer swarm returned `requires_human` @abc1234"},
		{"hold rides the decision as a gate", func(e *Evidence) { e.Holds = Holds([]string{"hold"}) }, NeedsDecision, "", "reviewer question: @clubanderson should this land before the freeze?"},
		{"sentinel rides the decision as a gate", func(e *Evidence) { e.Sentinel = true }, NeedsDecision, "", "reviewer question: @clubanderson should this land before the freeze?"},
		{"lane rule → 085", func(e *Evidence) { e.CauseReason = "the lane excludes `workflow-paths` edits" }, NeedsDecision, "", "the lane excludes `workflow-paths` edits"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := readyEvidence()
			human(&e)
			tc.mutate(&e)
			r := RouteHuman(e)
			if r.Stage != tc.wantStage || !containsString(r.Reasons, tc.wantReason) {
				t.Fatalf("route = %+v", r)
			}
			if tc.wantLane != "" && r.LaneReason != tc.wantLane {
				t.Fatalf("lane reason = %q want %q (%+v)", r.LaneReason, tc.wantLane, r)
			}
			if r.LaneReason == LaneReasonReviewerQuestion {
				t.Fatalf("route emitted the retired 071 reason: %+v", r)
			}
		})
	}
	// A trusted merger's approval on the head still settles the verdict:
	// neither 071 nor 085.
	e := readyEvidence()
	human(&e)
	e.HumanApprover = "clubanderson"
	e.Cause, e.CauseReason = CauseTrust, ""
	if r := RouteHuman(e); r.Stage == NeedsAuthor || r.Stage == NeedsDecision {
		t.Fatalf("approved head routed to %s: %+v", r.Stage, r)
	}
}

// TestRouteHumanChangeRequesterWinsOverParks: a trusted maintainer's
// CHANGES_REQUESTED review on the head is the person's answer to every
// "needs a human" park on it — the sentinel alert, a hold, a manual-merge
// lane rule — so the PR goes back to its author (072 for a clanker's, 071
// for a person's, 070 for the hive's) instead of 085
// (hivecommons/hive#15159: "Sentinel alert · needs human" re-derived over
// the owner's 072 every sweep).
func TestRouteHumanChangeRequesterWinsOverParks(t *testing.T) {
	e := readyEvidence()
	e.Sentinel = true
	e.Cause = CauseDecision
	e.CauseReason = "contributor-lane:sentinel-blocked"
	e.Holds = []string{"hold"}
	e.ManualMergeRule = true
	if r := RouteHuman(e); r.Stage != NeedsDecision {
		t.Fatalf("without a review the parks hold: %+v", r)
	}
	e.HumanChangeRequester = "@clubanderson"
	e.AuthorKind = authorkind.Clanker
	r := RouteHuman(e)
	if r.Stage != ReturnedToContributor || r.LaneReason != LaneReasonHumanChangesRequested {
		t.Fatalf("clanker route = %+v", r)
	}
	if len(r.Reasons) != 1 || r.Reasons[0] != "@clubanderson requested changes @abc1234" {
		t.Fatalf("reasons = %q", r.Reasons)
	}
	if !strings.Contains(r.Summary, "changes requested by @clubanderson") {
		t.Fatalf("summary = %q", r.Summary)
	}
	e.AuthorKind = authorkind.Human
	if r := RouteHuman(e); r.Stage != NeedsAuthor {
		t.Fatalf("human route = %+v", r)
	}
	e.SelfAuthored = true
	if r := RouteHuman(e); r.Stage != Fixing {
		t.Fatalf("self-authored route = %+v", r)
	}
}

// hivecommons/hive#15499: the same reviewer question re-asked on a new head
// is not a new entry comment; a different question is.
func TestEntryCommentRepeatsDecisionAcrossHeads(t *testing.T) {
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	st := NewStore(filepath.Join(t.TempDir(), "s.json"), func() time.Time { return now })
	key := Key("o/r", 15499)
	st.Observe(key, NeedsDecision, "verdict:decision-requested")
	st.MarkEntryCommentedCause(key, "h1", EntryCause([]string{"reviewer question: close as a no-op?"}))
	st.MarkEntryCommentedDecisionKey(key, "redundant-of:15427")
	rec, _ := st.Get(key)
	if !rec.EntryCommentRepeatsDecision("redundant-of:15427") || rec.EntryCommentRepeatsDecision("redundant-of:1") || rec.EntryCommentRepeatsDecision("") {
		t.Fatalf("after first entry: %+v", rec)
	}
	// A new head (merge-from-base) resets the per-head cause list but not
	// the decision identity.
	st.MarkEntryCommented(key, "h2")
	if rec, _ = st.Get(key); !rec.EntryCommentRepeatsDecision("redundant-of:15427") {
		t.Fatalf("new head lost the decision identity: %+v", rec)
	}
	// The 50↔85 flap #15499 showed (re-review on each head, then the same
	// verdict) keeps the identity: it is still the one question.
	st.Observe(key, ReviewPending, "")
	st.Observe(key, NeedsDecision, "verdict:decision-requested")
	if rec, _ = st.Get(key); !rec.EntryCommentRepeatsDecision("redundant-of:15427") {
		t.Fatalf("stage flap lost the decision identity: %+v", rec)
	}
}

func TestAlreadyLandedReasonCaption(t *testing.T) {
	if got := AlreadyLandedReason(15506); got != "self-authored:already-landed:#15506" {
		t.Fatalf("reason=%q", got)
	}
	if c, ok := AlreadyLandedCaption(AlreadyLandedReason(15506)); !ok || c != "already landed via #15506 — closing as superseded" {
		t.Fatalf("caption=%q ok=%v", c, ok)
	}
	if c, ok := AlreadyLandedCaption(AlreadyLandedReason(0)); !ok || c != "already landed on the base — closing as superseded" {
		t.Fatalf("bare caption=%q ok=%v", c, ok)
	}
	if _, ok := AlreadyLandedCaption("superseded-by-merge"); ok {
		t.Fatal("other reasons are not already-landed")
	}
}

func TestAlreadyLandedAuthorReason(t *testing.T) {
	if got := AlreadyLandedAuthorReason(authorkind.Human); got != "already-landed:human" {
		t.Fatalf("human = %q", got)
	}
	if got := AlreadyLandedAuthorReason(authorkind.Unknown); got != "already-landed:unknown" {
		t.Fatalf("unknown = %q", got)
	}
}

// projectbluefin/utah#1078 (2026-11-04 01:41Z): the head line said "approved
// by @Danathar" while the actions still asked a trusted merger to approve
// that head. With the approval recorded, the actions say it is done and
// leave the other reasons (here the fork's update-branch refusal) to act on.
func TestDecisionActionsDoNotReaskARecordedApproval(t *testing.T) {
	e := readyEvidence()
	e.Verdict = VerdictRequiresHuman
	e.ManualMerge = true
	e.ApprovalReleasesFence = true
	e.Sentinel = true
	r := RouteHuman(e)
	r.HumanApprover = "Danathar"
	got := DecisionActions(r)
	if strings.Contains(got, "a trusted merger approves this head") || strings.Contains(got, "approve this head") {
		t.Fatalf("actions re-ask a recorded approval:\n%s", got)
	}
	for _, want := range []string{"nothing more to approve: @Danathar approved this head (`abc1234`)", "the sentinel alert is still open and needs no second approval", "presses **Confirm safe**"} {
		if !strings.Contains(got, want) {
			t.Fatalf("actions missing %q:\n%s", want, got)
		}
	}

	// requires_human alone, approver recorded: no approval ask either.
	rh := readyEvidence()
	rh.Verdict = VerdictRequiresHuman
	rr := RouteHuman(rh)
	rr.Stage, rr.HumanApprover = NeedsDecision, "@Danathar"
	if got := DecisionActions(rr); strings.Contains(got, "approves this head") || !strings.Contains(got, "@Danathar approved this head") {
		t.Fatalf("requires_human actions = %q", got)
	}
}

// TestDecisionCommentReasonList pins projectbluefin/fsdk-containers#553: a
// route that reaches 085 with no reasons names DecisionReasonUnnamed, never
// "Needs a decision, not a merge:" over an empty list; one reason and
// several reasons render as before.
func TestDecisionCommentReasonList(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reasons []string
		want    string
	}{
		{name: "zero reasons name the generic cause", want: "\nNeeds a decision, not a merge: the reviewer asked for a human decision.\n\n"},
		{name: "one reason is inline", reasons: []string{"the review found: the reviewer marked this change high-risk"}, want: "\nNeeds a decision, not a merge: the review found: the reviewer marked this change high-risk.\n\n"},
		{name: "several reasons are a list", reasons: []string{"first", "second"}, want: "\nNeeds a decision, not a merge:\n- first\n- second\n\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := DecisionComment(Route{Stage: NeedsDecision, Reasons: tc.reasons})
			if !strings.HasPrefix(got, DecisionCommentMarker+tc.want) {
				t.Fatalf("DecisionComment =\n%q\nwant prefix\n%q", got, DecisionCommentMarker+tc.want)
			}
			if strings.Contains(got, "not a merge:\n\n") {
				t.Fatalf("DecisionComment has an empty reason list:\n%s", got)
			}
		})
	}
}

// RequiresHumanReasons is the one wording of a requires_human verdict, shared
// by RouteHuman and the same-head 085 re-park.
func TestRequiresHumanReasons(t *testing.T) {
	got := RequiresHumanReasons("0afe7c60b570d5b0", "the reviewer marked this change high-risk", "", []string{" ", "privacy impact unclear"})
	want := []string{
		"the reviewer swarm returned `requires_human` @0afe7c6",
		"the review found: the reviewer marked this change high-risk",
		"reviewer summary: privacy impact unclear",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("RequiresHumanReasons = %q, want %q", got, want)
	}
	e := readyEvidence()
	e.AuthorKind = authorkind.Clanker
	e.Verdict = VerdictRequiresHuman
	e.DecisionFinding = "the reviewer marked this change high-risk"
	e.DecisionQuestion = "ship it?"
	r := RouteHuman(e)
	if want := RequiresHumanReasons(e.Head, e.DecisionFinding, e.DecisionQuestion, nil); r.Stage != NeedsDecision || strings.Join(r.Reasons, "\n") != strings.Join(want, "\n") {
		t.Fatalf("RouteHuman reasons = %q, want %q", r.Reasons, want)
	}
}

// On a repository listed in auto_merge.human_merge_owner_approval the 085
// actions for a human-merge path ask for the approval that releases the
// hive's hold (`/hive approve` included) instead of a manual merge; without
// a manual-merge reason the flag offers nothing.
func TestDecisionActionsHumanMergePathOwnerApproval(t *testing.T) {
	e := readyEvidence()
	e.ManualMerge = true
	e.ApprovalReleasesPathHold = true
	e.Cause = CauseDecision
	e.CauseReason = "the PR touches a human-merge path (auto_merge.human_merge_paths): awaiting a trusted merger's approval of the current head"
	r := RouteHuman(e)
	if r.Stage != NeedsDecision || !r.ManualMerge || !r.ApprovalReleasesPathHold {
		t.Fatalf("route = %+v", r)
	}
	got := DecisionComment(r)
	for _, want := range []string{
		"Needs a decision, not a merge",
		"a trusted merger approves this head (`abc1234`) with a GitHub **Approve** review, a `/hive decision approve` reply",
		"or a `/hive approve` reply; that releases the hive's `needs-owner-merge` label for this repository's human-merge paths",
		"the hive merges the PR once the other gates clear",
		"A new push needs a new approval",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("owner-approval DecisionComment missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"merge this PR manually", "does not override", "Needs a manual merge decision"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("owner-approval DecisionComment says %q:\n%s", unwanted, got)
		}
	}

	stray := readyEvidence()
	stray.Sentinel = true
	stray.ApprovalReleasesPathHold = true
	if r := RouteHuman(stray); r.ApprovalReleasesPathHold || strings.Contains(DecisionActions(r), "human-merge paths") {
		t.Fatalf("path-hold release offered without a manual-merge reason: %+v", r)
	}
}

// A lane sends a merge only after its own CI gate passed, and GitHub then
// refused it for something a person has to do (an approving review, a merge
// method, open review conversations). A check still red on the head is one
// the lane merges past, so it does not send the PR to a repair stage: the
// route is the 085 that asks for the person's step, with the red check in
// the head digest. A dependency bot's pull requests refused for missing
// approvals read 070 fixing under an optional check instead, and the
// approval was never asked for.
func TestRouteHumanMergeRefusedKeepsDecisionOverRedCheck(t *testing.T) {
	const cause = "GitHub refused the merge: branch protection requires an approving review"
	refused := func() Evidence {
		e := readyEvidence()
		e.Cause, e.CauseReason, e.LaneReason = CauseDecision, cause, "merge-refused:review-required"
		e.Checks = CheckSummary{Total: 3, Green: 2, Red: []string{"e2e"}, Known: true}
		e.MergeRefused = true
		return e
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Evidence)
	}{
		{"self-authored", func(e *Evidence) { e.SelfAuthored = true }},
		{"clanker", func(e *Evidence) { e.AuthorKind = authorkind.Clanker }},
		{"human", func(e *Evidence) { e.AuthorKind = authorkind.Human }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := refused()
			tc.mutate(&e)
			r := RouteHuman(e)
			if r.Stage != NeedsDecision || r.LaneReason != "" || !containsString(r.Reasons, cause) {
				t.Fatalf("route = %+v, want 085 naming GitHub's refusal with the lane's reason kept", r)
			}
			for _, reason := range r.Reasons {
				if strings.HasPrefix(reason, "red checks:") {
					t.Fatalf("route asks the author to fix a check the lane merges past: %+v", r)
				}
			}
			if !strings.Contains(r.Summary, "2/3 checks green, red: e2e") {
				t.Fatalf("summary = %q, want the red check named", r.Summary)
			}
			if got := DecisionComment(r); !strings.Contains(got, cause) || !strings.Contains(got, "2/3 checks green, red: e2e") {
				t.Fatalf("DecisionComment = %q, want the refusal and the red check in the head digest", got)
			}
		})
	}

	// Without a refused merge the same head is red CI, as before.
	e := refused()
	e.SelfAuthored, e.MergeRefused = true, false
	if r := RouteHuman(e); r.Stage != Fixing || r.LaneReason != "check-failing:e2e" {
		t.Fatalf("red check without a refused merge: route = %+v, want 070 check-failing:e2e", r)
	}

	// What stops the merge itself still goes back to the author: GitHub
	// lands no conflicting head, a missing sign-off is the author's to add,
	// and a change request is theirs to answer.
	e = refused()
	e.SelfAuthored, e.Conflict = true, true
	if r := RouteHuman(e); r.Stage != Fixing || r.LaneReason != LaneReasonConflicting || len(r.Reasons) != 1 {
		t.Fatalf("conflict beside a refused merge: route = %+v, want 070 for the conflict alone", r)
	}
	e = refused()
	e.SelfAuthored, e.DCO = true, DCONo
	if r := RouteHuman(e); r.Stage != Fixing || r.LaneReason != LaneReasonDCOMissing || len(r.Reasons) != 1 {
		t.Fatalf("missing DCO beside a refused merge: route = %+v, want 070 for the sign-off alone", r)
	}
	e = refused()
	e.SelfAuthored, e.Verdict = true, VerdictChangesRequested
	if r := RouteHuman(e); r.Stage != Fixing || r.LaneReason != LaneReasonChangesRequested || len(r.Reasons) != 1 {
		t.Fatalf("changes requested beside a refused merge: route = %+v, want 070 for the verdict alone", r)
	}
	e = refused()
	e.SelfAuthored, e.HumanChangeRequester = true, "alice"
	if r := RouteHuman(e); r.Stage != Fixing || r.LaneReason != LaneReasonHumanChangesRequested || len(r.Reasons) != 1 {
		t.Fatalf("a person's change request beside a refused merge: route = %+v, want 070 for that request alone", r)
	}

	// A fork guard red beside the refusal keeps its own 085 ask: the
	// maintainer who approves the merge is the person who can run it, and
	// the digest still names it.
	e = refused()
	e.AuthorKind = authorkind.Clanker
	e.Checks = CheckSummary{Total: 3, Green: 2, Red: []string{"Canary"}, Known: true}
	e.ForkGuard = []string{"Canary"}
	if r := RouteHuman(e); r.Stage != NeedsDecision || r.LaneReason != LaneReasonForkGuardPrefix+"Canary" || !strings.Contains(r.Summary, "2/3 checks green, red: Canary") {
		t.Fatalf("fork guard beside a refused merge: route = %+v, want 085 under %sCanary with the guard in the digest", r, LaneReasonForkGuardPrefix)
	}
}
