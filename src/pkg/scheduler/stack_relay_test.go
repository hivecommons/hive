package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Active stacking for contributor-relay work (hivecommons/hive#22903): a PR
// the hub recorded as a verified contributor-relay PR counts as the hive's
// own prerequisite; a plain person's PR, a fork and mode off keep the hold.

// relayPrereqPR is #500 opened by a contributor on a same-repo branch,
// hive-attributed but not App-authored.
func relayPrereqPR() github.PullRequest {
	pr := stackPrereqPR()
	pr.AppAuthored = false
	pr.Author = "alice"
	pr.HeadRef = "alice/fix-41"
	return pr
}

// relayRecordOwns mimics github.RelayStackRecord.OwnsPR for #500 by alice.
func relayRecordOwns(pr github.PullRequest) bool {
	return !pr.FromFork && pr.Number == 500 && pr.Author == "alice" && pr.HeadRef == "alice/fix-41"
}

func relayView(mode string, prs []github.PullRequest, owned func(github.PullRequest) bool, probes *int) RelayStackView {
	pol := config.StackedPRsConfig{}.PolicyFor("test-org/console")
	pol.Mode = mode
	return RelayStackView{
		Policy: func(string) config.StackedPRsPolicy { return pol },
		PRs:    func(string) []github.PullRequest { return prs },
		Native: func() bool {
			if probes != nil {
				*probes++
			}
			return true
		},
		Owned: owned,
	}
}

func TestPlanRelayStacks_RecordedRelayPrereqStacks(t *testing.T) {
	issue := stackDependentIssues()[0]
	res := PlanRelayStacks([]RelayStackCandidate{{Issue: issue, Blocked: true}},
		relayView(config.StackModeDependent, []github.PullRequest{relayPrereqPR()}, relayRecordOwns, nil))
	plan, ok := res.Plans[IssueKey(issue)]
	if !ok {
		t.Fatalf("a relay-opened prerequisite with a record must stack: %+v", res)
	}
	if plan.Prereq != 500 || plan.BaseBranch() != "alice/fix-41" || plan.Layer != 2 {
		t.Fatalf("plan = %+v, want layer 2 on #500 base alice/fix-41", plan)
	}
	line := plan.RelayInstruction()
	for _, want := range []string{"Stacked dispatch", "open PR #500", "base `alice/fix-41`", "Stacked on #500", "Do not push to #500's branch"} {
		if !strings.Contains(line, want) {
			t.Errorf("relay instruction missing %q: %s", want, line)
		}
	}
}

func TestPlanRelayStacks_NoRecordHolds(t *testing.T) {
	issue := stackDependentIssues()[0]
	for name, owned := range map[string]func(github.PullRequest) bool{
		"no record":       nil,
		"person's PR":     func(github.PullRequest) bool { return false },
		"other PR record": func(pr github.PullRequest) bool { return pr.Number == 999 },
	} {
		res := PlanRelayStacks([]RelayStackCandidate{{Issue: issue, Blocked: true}},
			relayView(config.StackModeDependent, []github.PullRequest{relayPrereqPR()}, owned, nil))
		if _, ok := res.Plans[IssueKey(issue)]; ok {
			t.Fatalf("%s: a person's PR without a record must never be a prerequisite: %+v", name, res)
		}
		if got := res.Held[IssueKey(issue)]; got != stackHoldPersonHead {
			t.Fatalf("%s: held reason = %q, want %q", name, got, stackHoldPersonHead)
		}
	}
}

func TestPlanRelayStacks_ForkHolds(t *testing.T) {
	issue := stackDependentIssues()[0]
	fork := relayPrereqPR()
	fork.FromFork = true
	res := PlanRelayStacks([]RelayStackCandidate{{Issue: issue, Blocked: true}},
		relayView(config.StackModeDependent, []github.PullRequest{fork}, func(github.PullRequest) bool { return true }, nil))
	if _, ok := res.Plans[IssueKey(issue)]; ok {
		t.Fatalf("a fork prerequisite must be held: %+v", res)
	}
	if got := res.Held[IssueKey(issue)]; got != stackHoldFork {
		t.Fatalf("held reason = %q, want %q", got, stackHoldFork)
	}
}

func TestPlanRelayStacks_ModeOffIsEmptyAndNeverProbes(t *testing.T) {
	issue := stackDependentIssues()[0]
	probes := 0
	for _, mode := range []string{"", config.StackModeOff} {
		res := PlanRelayStacks([]RelayStackCandidate{{Issue: issue, Blocked: true}, {Issue: github.Issue{Repo: "test-org/console", Number: 7}}},
			relayView(mode, []github.PullRequest{relayPrereqPR()}, relayRecordOwns, &probes))
		if res.Plans != nil || res.Held != nil {
			t.Fatalf("mode %q must plan nothing: %+v", mode, res)
		}
	}
	if probes != 0 {
		t.Fatalf("mode off asked the native-stack probe %d times", probes)
	}
}

func TestPlanRelayStacks_RedMainStacksOnRelayFix(t *testing.T) {
	issue := github.Issue{Repo: "test-org/console", Number: 88, Title: "new work"}
	fix := relayPrereqPR()
	fact := redMainConsoleFacts(500)["test-org/console"]
	v := relayView(config.StackModeDependent, []github.PullRequest{fix}, relayRecordOwns, nil)
	v.RedMain = func(string) *github.RedMainFact { return fact }
	res := PlanRelayStacks([]RelayStackCandidate{{Issue: issue}}, v)
	plan, ok := res.Plans[IssueKey(issue)]
	if !ok || !plan.FixesMain || plan.BaseBranch() != "alice/fix-41" {
		t.Fatalf("new work must stack on the recorded relay fix-main PR: %+v", res)
	}
}

func TestPlanRelayStacks_FamilyInFlightSiblingHolds(t *testing.T) {
	root := 100
	sib := func(n int) github.Issue {
		return github.Issue{Repo: "test-org/console", Number: n, Title: "child", Body: github.ParentMarker(100)}
	}
	cands := []RelayStackCandidate{{Issue: sib(101)}, {Issue: sib(102)}}
	v := relayView(config.StackModeFamily, nil, relayRecordOwns, nil)

	res := PlanRelayStacks(cands, v)
	plan, ok := res.Plans[IssueKey(sib(101))]
	if !ok || !plan.Bottom || plan.Family != root {
		t.Fatalf("first sibling opens the family's bottom layer: %+v", res)
	}
	if res.Held[IssueKey(sib(102))] != StackHoldFamilyWaits {
		t.Fatalf("second sibling waits: %+v", res)
	}

	v.InFlight = func(string, int) []int { return []int{103} }
	res = PlanRelayStacks(cands, v)
	if len(res.Plans) != 0 || res.Held[IssueKey(sib(101))] != StackHoldFamilyInFlight {
		t.Fatalf("a sibling in flight without a layer PR holds the family: %+v", res)
	}

	// Once the in-flight sibling's relay-built PR is open, the next sibling
	// stacks on it.
	layer := relayPrereqPR()
	layer.LinkedIssues = []github.PRLinkedIssue{{Number: 103}, {Number: root}}
	v.PRs = func(string) []github.PullRequest { return []github.PullRequest{layer} }
	res = PlanRelayStacks(cands, v)
	plan, ok = res.Plans[IssueKey(sib(101))]
	if !ok || plan.Bottom || plan.Prereq != 500 || plan.BaseBranch() != "alice/fix-41" {
		t.Fatalf("next sibling stacks on the recorded relay layer: %+v", res)
	}
}

func TestStackDependent_SchedulerTrustsRecordedRelayPrereq(t *testing.T) {
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	out, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, relayPrereqPR()))
	if strings.Contains(out, "stacked dispatch") {
		t.Fatalf("without a record a person's PR is never a prerequisite:\n%s", out)
	}
	s.SetStackPrereqOwned(relayRecordOwns)
	out, _ = s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, relayPrereqPR()))
	for _, want := range []string{"stacked dispatch", "open PR #500", "base `alice/fix-41`"} {
		if !strings.Contains(out, want) {
			t.Errorf("kick missing %q:\n%s", want, out)
		}
	}
}

func TestPlanRelayStacks_FamilyBottomStartsOnRelayFix(t *testing.T) {
	sib := github.Issue{Repo: "test-org/console", Number: 101, Title: "child", Body: github.ParentMarker(100)}
	v := relayView(config.StackModeFamily, []github.PullRequest{relayPrereqPR()}, relayRecordOwns, nil)
	v.RedMain = func(string) *github.RedMainFact { return redMainConsoleFacts(500)["test-org/console"] }
	res := PlanRelayStacks([]RelayStackCandidate{{Issue: sib}}, v)
	plan, ok := res.Plans[IssueKey(sib)]
	if !ok || !plan.Bottom || !plan.FixesMain || plan.Family != 100 || plan.BaseBranch() != "alice/fix-41" {
		t.Fatalf("while main is red the family's bottom opens on the recorded relay fix: %+v", res)
	}
	if line := plan.RelayInstruction(); !strings.Contains(line, "Part of #100") || !strings.Contains(line, "Stacked on #500") {
		t.Fatalf("relay instruction = %s", line)
	}
}
