package dashboard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
)

// gateStateCase is one row of testdata/gate_states.json: a tracker item as
// the payload carries it and what its human gate must show.
type gateStateCase struct {
	Name string           `json:"name"`
	Item StageTrackerItem `json:"item"`
	Want struct {
		Reasons     []string `json:"reasons"`
		Actions     []string `json:"actions"`
		Answered    bool     `json:"answered"`
		AnsweredBy  string   `json:"answered_by"`
		AnsweredVia string   `json:"answered_via"`
		Wait        string   `json:"wait"`
		Inert       bool     `json:"inert"`
	} `json:"want"`
}

func loadGateStateCases(t *testing.T) []gateStateCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "gate_states.json"))
	if err != nil {
		t.Fatalf("reading the gate table: %v", err)
	}
	var table struct {
		Cases []gateStateCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatalf("parsing the gate table: %v", err)
	}
	if len(table.Cases) == 0 {
		t.Fatal("the gate table is empty")
	}
	return table.Cases
}

// TestStageTrackerHumanGateTable runs the shared gate table through the
// server rule (hivecommons/hive#18769): the reasons on the pill, the verbs
// offered and the blocker named when no decision is pending. The invariant
// the bug broke is asserted on every row: a verb is offered if and only if
// the action precondition accepts it, so no state offers a button that
// answers "nothing to act on".
func TestStageTrackerHumanGateTable(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range loadGateStateCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			g := stageTrackerHumanGateFor(tc.Item, now)
			if tc.Want.Inert {
				if g != nil {
					t.Fatalf("an inert row carries a gate: %+v", g)
				}
				return
			}
			if g == nil {
				t.Fatal("no gate computed")
			}
			if !slices.Equal(g.Reasons, tc.Want.Reasons) {
				t.Errorf("reasons = %v, want %v", g.Reasons, tc.Want.Reasons)
			}
			if !slices.Equal(g.Actions, tc.Want.Actions) {
				t.Errorf("actions = %v, want %v", g.Actions, tc.Want.Actions)
			}
			if g.Answered != tc.Want.Answered || g.AnsweredBy != tc.Want.AnsweredBy || g.AnsweredVia != tc.Want.AnsweredVia {
				t.Errorf("answered = %v by %q via %q, want %v by %q via %q", g.Answered, g.AnsweredBy, g.AnsweredVia, tc.Want.Answered, tc.Want.AnsweredBy, tc.Want.AnsweredVia)
			}
			wait := ""
			if g.WaitingOn != nil {
				wait = g.WaitingOn.Kind
				if strings.TrimSpace(g.WaitingOn.Text) == "" {
					t.Errorf("waiting_on %q has no text", wait)
				}
			}
			if wait != tc.Want.Wait {
				t.Errorf("waiting on %q, want %q (%+v)", wait, tc.Want.Wait, g.WaitingOn)
			}
			// Offered ⇔ accepted, over every verb any reason could offer.
			for _, key := range stageTrackerHumanGateOrder {
				for _, verb := range stageTrackerHumanGateVerbs[key] {
					if verb == decisionActionQueueMerge {
						// One slot: the person's own merge where the server
						// refuses to queue the head.
						verb = stageTrackerHumanGateMergeVerb(tc.Item)
					}
					offered := slices.Contains(g.Actions, verb)
					if offered && !stageTrackerHumanGateAccepts(tc.Item, verb) {
						t.Errorf("%s is offered but the action refuses it", verb)
					}
					if offered && !slices.Contains(g.Reasons, key) {
						continue
					}
					if !offered && slices.Contains(g.Reasons, key) && stageTrackerHumanGateAccepts(tc.Item, verb) &&
						(tc.Item.Kind == "pr" || !slices.Contains(stageTrackerHumanGatePROnly, verb)) {
						t.Errorf("%s would act on a %s gate but is not offered", verb, key)
					}
				}
			}
			if len(g.Reasons) > 0 && len(g.Actions) == 0 {
				t.Errorf("a gate with reasons %v offers no verb", g.Reasons)
			}
			if len(g.Reasons) > 0 && g.WaitingOn != nil {
				t.Errorf("a row with a pending decision also names a blocker: %+v", g.WaitingOn)
			}
		})
	}
}

// TestStageTrackerHumanGate18667 is the reported row end to end: a person
// approved the head the reviewer asked about, so the PR left 085 and waits
// on required checks, two of which have sat in progress for hours. The CI
// track must name them as stuck rather than running, and the gate must
// offer no decision verb and name them as the blocker.
func TestStageTrackerHumanGate18667(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	started := now.Add(-3 * time.Hour)
	recent := now.Add(-4 * time.Minute)
	const head = "ac459c3c3"
	pr := github.PullRequest{HeadSHA: head, CIActivity: &github.PRCIActivity{
		Head: head, Source: "github-check-runs", ObservedAt: &now, RequiredKnown: true, StatusesKnown: true, RequiredSource: "protection",
		Required:       []string{"build", "PR Type", "PR Issue"},
		RequiredChecks: []github.PRRequiredCheck{{Name: "build", AppKnown: true}, {Name: "PR Type", AppKnown: true}, {Name: "PR Issue", AppKnown: true}},
		Checks: []github.PRActivityCheck{
			{Name: "build", State: "completed", Conclusion: "success", Since: &recent},
			{Name: "PR Type", State: "in_progress", Since: &started},
			{Name: "PR Issue", State: "in_progress", Since: &started},
		},
	}}
	ci := stageTrackerCIActivity(pr, now)
	if !slices.Equal(ci.ChecksStuck, []string{"PR Type", "PR Issue"}) || ci.StuckSince == nil || !ci.StuckSince.Equal(started) {
		t.Fatalf("stuck checks = %v since %v, want PR Type and PR Issue since %v", ci.ChecksStuck, ci.StuckSince, started)
	}
	if ci.Active || !strings.HasPrefix(ci.Caption, "CI stuck · ") || !strings.Contains(ci.Caption, "'PR Type'") || !strings.Contains(ci.Caption, "'PR Issue'") {
		t.Errorf("a head whose only pending checks are stuck must not read as running: active=%v caption=%q", ci.Active, ci.Caption)
	}
	if !strings.Contains(ci.Detail, "far longer than a check normally runs") {
		t.Errorf("detail does not explain the stuck checks: %q", ci.Detail)
	}

	it := StageTrackerItem{Repo: "hivecommons/hive", Number: 18667, Kind: "pr", Stage: trackerNumberReviewed, Head: head, BaseRef: "v6",
		HumanApprover: "clubanderson", Reason: "verdict-requires-human:human-approved@clubanderson", CIActivity: ci,
		ReviewActivity: &StageTrackerActivity{Head: head, State: "human_decision", Caption: "Review findings · needs owner sign-off"}}
	g := stageTrackerHumanGateFor(it, now)
	if g == nil || len(g.Reasons) != 0 || len(g.Actions) != 0 {
		t.Fatalf("an answered sign-off still shows a gate: %+v", g)
	}
	if !g.Answered || g.AnsweredBy != "clubanderson" {
		t.Errorf("answered = %v by %q, want the approver named", g.Answered, g.AnsweredBy)
	}
	if g.WaitingOn == nil || g.WaitingOn.Kind != gateWaitChecksStuck || !slices.Equal(g.WaitingOn.Checks, []string{"PR Type", "PR Issue"}) {
		t.Fatalf("blocker = %+v, want the two stuck required checks", g.WaitingOn)
	}
	if want := "required checks stuck: PR Type, PR Issue (in progress 3h, far longer than a normal run)"; g.WaitingOn.Text != want {
		t.Errorf("blocker text = %q, want %q", g.WaitingOn.Text, want)
	}
	for _, verb := range []string{decisionActionApprove, decisionActionDelegate} {
		if stageTrackerHumanGateAccepts(it, verb) {
			t.Errorf("%s is accepted on a PR no decision is pending on", verb)
		}
	}

	// The same head before the approval: parked at 085, the ask is live.
	parked := it
	parked.Stage, parked.HumanApprover, parked.Reason = trackerNumberNeedsDecision, "", ""
	g = stageTrackerHumanGateFor(parked, now)
	if g == nil || !slices.Equal(g.Reasons, []string{gateReasonReview}) || !slices.Equal(g.Actions, []string{decisionActionApprove, gateActionRequestChanges, decisionActionDelegate}) || g.Answered || g.WaitingOn != nil {
		t.Errorf("the parked head must carry the review gate and its verbs: %+v", g)
	}
}

// TestStageTrackerStuckChecksThreshold: a check within the threshold is
// running; past it, stuck; a head with a stuck check beside real motion
// stays active and counts the stuck one; the threshold is configurable.
func TestStageTrackerStuckChecksThreshold(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	activity := func(since map[string]time.Duration) *StageTrackerActivity {
		out := &StageTrackerActivity{State: "running", Caption: "CI running · 2 checks pending", Active: true}
		pending := map[string]time.Time{}
		for name, ago := range since {
			out.ChecksPending = append(out.ChecksPending, name)
			pending[name] = now.Add(-ago)
		}
		slices.Sort(out.ChecksPending)
		stageTrackerMarkStuckChecks(out, pending, now)
		return out
	}
	if a := activity(map[string]time.Duration{"build": trackerCheckStuckAfterDefault - time.Minute}); len(a.ChecksStuck) != 0 || !a.Active {
		t.Errorf("a check inside the threshold was called stuck: %+v", a)
	}
	a := activity(map[string]time.Duration{"build": time.Minute, "PR Type": trackerCheckStuckAfterDefault + time.Minute})
	if !slices.Equal(a.ChecksStuck, []string{"PR Type"}) || !a.Active || !strings.HasSuffix(a.Caption, " · 1 stuck") {
		t.Errorf("one stuck check beside a running one: %+v", a)
	}
	t.Setenv(trackerCheckStuckAfterEnv, "10m")
	if a := activity(map[string]time.Duration{"build": 11 * time.Minute}); !slices.Equal(a.ChecksStuck, []string{"build"}) || a.Active {
		t.Errorf("%s=10m did not lower the threshold: %+v", trackerCheckStuckAfterEnv, a)
	}
	t.Setenv(trackerCheckStuckAfterEnv, "nonsense")
	if got := trackerCheckStuckAfter(); got != trackerCheckStuckAfterDefault {
		t.Errorf("an unparsable threshold must fall back to the default, got %v", got)
	}
}

// TestStageTrackerResolveHumanGates: every row gets its gate and a nested
// PR link mirrors the listed PR's, so the issue row that draws the PR
// shows the same state.
func TestStageTrackerResolveHumanGates(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	items := []StageTrackerItem{
		{Repo: "acme/api", Number: 2, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "abc"},
		{Repo: "acme/api", Number: 1, Kind: "issue", Stage: trackerNumberCoveredByPR, Mirrored: true,
			LinkedPRs: []StageTrackerLinkedPR{{Number: 2, Head: "abc", Stage: trackerNumberNeedsDecision}, {Number: 3, Head: "old", State: "closed"}}},
	}
	stageTrackerResolveHumanGates(items, now)
	if items[0].HumanGate == nil || !slices.Equal(items[0].HumanGate.Reasons, []string{gateReasonDecision}) {
		t.Fatalf("PR gate = %+v", items[0].HumanGate)
	}
	if items[1].LinkedPRs[0].HumanGate != items[0].HumanGate {
		t.Errorf("the link does not mirror its PR's gate: %+v", items[1].LinkedPRs[0].HumanGate)
	}
	if items[1].LinkedPRs[1].HumanGate != nil {
		t.Errorf("a closed link carries a gate: %+v", items[1].LinkedPRs[1].HumanGate)
	}
	// The issue row decides its one parked PR: delegate is accepted there.
	if !stageTrackerHumanGateAccepts(items[1], decisionActionDelegate) {
		t.Error("an issue with one parked nested PR must accept Let hive decide")
	}
}

// TestStageTrackerHumanGateAnsweredVia pins who answered a sign-off ask and
// how. Only a GitHub Approve review (the `:human-approved@login` suffix) is
// a sign-off; a dashboard approval credits the person who clicked it; the
// owner-delegate policy credits nobody; and with nothing recorded the gate
// still reads answered, without a name, so the row never claims a sign-off
// that did not happen.
func TestStageTrackerHumanGateAnsweredVia(t *testing.T) {
	const head = "abc1234"
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	answeredRow := func(approver string, action *StageTrackerOperatorAction) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: 7, Kind: "pr", Stage: trackerNumberReviewed, Head: head, HumanApprover: approver,
			ReviewActivity: &StageTrackerActivity{Head: head, State: "human_decision"}, LastOperatorAction: action}
	}
	applied := func(action, actor, sha, verdict string) *StageTrackerOperatorAction {
		return &StageTrackerOperatorAction{Action: action, Actor: actor, HeadSHA: sha, Verdict: verdict, Outcome: operatorActionOutcomeApplied, At: now}
	}
	cases := []struct {
		name    string
		item    StageTrackerItem
		by, via string
	}{
		{"github approve review", answeredRow("@octo", nil), "octo", gateAnsweredViaReview},
		{"review wins over a dashboard action", answeredRow("octo", applied(operatorActionApprove, "someone", head, "")), "octo", gateAnsweredViaReview},
		{"dashboard approve", answeredRow("", applied(operatorActionApprove, "maintainer", head, "")), "maintainer", gateAnsweredViaDashboard},
		{"dashboard queue-merge", answeredRow("", applied(operatorActionQueueMerge, "maintainer", "", "")), "maintainer", gateAnsweredViaDashboard},
		{"owner-delegate policy", answeredRow("", applied(operatorActionLetHiveDecide, "hive-1", head, string(delegatedecision.VerdictApprove))), "", gateAnsweredViaPolicy},
		{"policy that did not approve", answeredRow("", applied(operatorActionLetHiveDecide, "hive-1", head, string(delegatedecision.VerdictDirection))), "", ""},
		{"approval on an older head", answeredRow("", applied(operatorActionApprove, "maintainer", "0ld0ld0", "")), "", ""},
		{"approval that failed", answeredRow("", &StageTrackerOperatorAction{Action: operatorActionApprove, Actor: "maintainer", Outcome: operatorActionOutcomeFailed}), "", ""},
		{"nothing recorded", answeredRow("", nil), "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := stageTrackerHumanGateFor(tc.item, now)
			if g == nil || !g.Answered {
				t.Fatalf("gate = %+v, want an answered sign-off ask", g)
			}
			if g.AnsweredBy != tc.by || g.AnsweredVia != tc.via {
				t.Errorf("answered by %q via %q, want by %q via %q", g.AnsweredBy, g.AnsweredVia, tc.by, tc.via)
			}
		})
	}
}

// TestStageTrackerMergeQueueWaitNamesTideBlocker is hivecommons/hive#25635:
// a PR at the merge gate whose only non-passing status is Tide's pending
// "Not mergeable. Needs approved, lgtm labels." must say which label is
// missing, not only "waiting on the merge queue". When the labels are all
// present the row keeps Tide's own words.
func TestStageTrackerMergeQueueWaitNamesTideBlocker(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	const head = "47598f58eb89a09f9bc94895773c88849cdf2cf2"
	tide := func() *github.PRCIActivity {
		return &github.PRCIActivity{Head: head, Required: []string{"build-and-test"}, RequiredKnown: true, RequiredChecks: []github.PRRequiredCheck{{Name: "build-and-test"}},
			Checks: []github.PRActivityCheck{
				{Name: "build-and-test", State: "completed", Conclusion: "success", Head: head},
				{Name: stageTrackerTideContext, State: "pending", Kind: "commit_status", Head: head,
					Description: "Not mergeable. Needs approved, lgtm labels."},
			}}
	}
	row := func(labels ...string) StageTrackerItem {
		return StageTrackerItem{Repo: "hivecommons/hive", Number: 25635, Kind: "pr", Stage: 80, Head: head,
			Labels: labels, CIActivity: stageTrackerCIActivity(github.PullRequest{HeadSHA: head, CIActivity: tide()}, now)}
	}

	missingApproved := stageTrackerHumanGateFor(row("lgtm", "size/M"), now)
	if missingApproved == nil || missingApproved.WaitingOn == nil || missingApproved.WaitingOn.Kind != gateWaitMergeQueue {
		t.Fatalf("gate = %+v, want a merge-queue wait", missingApproved)
	}
	text := missingApproved.WaitingOn.Text
	if !strings.Contains(text, "missing approved label") || !strings.Contains(text, "Not mergeable. Needs approved, lgtm labels.") {
		t.Fatalf("wait text = %q, want the missing label and Tide's words", text)
	}
	if strings.TrimSpace(text) == "the merge queue" {
		t.Fatal("the row still says only 'the merge queue'")
	}

	both := stageTrackerHumanGateFor(row("lgtm", stageTrackerProwApprovedLabel), now)
	if both == nil || both.WaitingOn == nil || strings.Contains(both.WaitingOn.Text, "missing ") || !strings.Contains(both.WaitingOn.Text, "Not mergeable") {
		t.Fatalf("wait text = %+v, want Tide's words only", both)
	}
}

// TestStageTrackerActivityKeepsTide: the CI tally stays green (Tide is a
// merge bot, not a test), while the row can still read Tide's pending
// status. Without this, the gate had no way to tell a green head waiting on
// labels from one waiting on a check (hivecommons/hive#25635).
func TestStageTrackerActivityKeepsTide(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	const head = "47598f58eb89a09f9bc94895773c88849cdf2cf2"
	a := stageTrackerCIActivity(github.PullRequest{HeadSHA: head, CIActivity: &github.PRCIActivity{
		Head: head, Required: []string{"build"}, RequiredKnown: true, RequiredSource: "protection", RequiredChecks: []github.PRRequiredCheck{{Name: "build", AppKnown: true}},
		Checks: []github.PRActivityCheck{
			{Name: "build", State: "completed", Conclusion: "success", Head: head},
			{Name: stageTrackerTideContext, State: "pending", Kind: "commit_status", Head: head, Description: "Not mergeable. Needs approved, lgtm labels."},
		},
	}}, now)
	if a.State != "passing" {
		t.Fatalf("CI state = %q, want passing: tide must not count as a test", a.State)
	}
	if a.Tide == nil || !a.Tide.Pending() || !strings.Contains(a.Tide.Description, "Needs approved, lgtm labels") {
		t.Fatalf("tide = %+v, want the pending status with its description", a.Tide)
	}
}
