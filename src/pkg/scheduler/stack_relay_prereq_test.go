package scheduler

import (
	"strconv"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Trusted relay prerequisites (hivecommons/hive#22907, part of #22903): a
// same-repo, non-fork PR the relay's ownership record says the relay opened
// is a stack prerequisite like an App-authored one. A person's PR without a
// record, and a fork, are still held; mode off is unchanged.

// relayRecordedPR is the dependent fixture's prerequisite as the relay opens
// it: on a contributor's credentials (not App-authored), hive-attributed.
func relayRecordedPR() github.PullRequest {
	pr := stackPrereqPR()
	pr.AppAuthored = false
	return pr
}

// relayRecordOf returns a relay ownership lookup that names exactly the
// given "owner/repo#number" keys.
func relayRecordOf(keys ...string) func(repo string, number int) bool {
	set := map[string]bool{}
	for _, k := range keys {
		set[strings.ToLower(k)] = true
	}
	return func(repo string, number int) bool {
		return set[strings.ToLower(repo)+"#"+strconv.Itoa(number)]
	}
}

func TestPlanLayerOn_TrustsRelayRecordedPrereq(t *testing.T) {
	pol := config.StackedPRsConfig{}.PolicyFor("test-org/console")
	pol.Mode = config.StackModeDependent
	issue := stackDependentIssues()[0]
	record := relayRecordOf("test-org/console#500")

	plan, reason := planDependentLayer(issue, pol, []github.PullRequest{relayRecordedPR()}, true, record)
	if reason != "" || plan.Prereq != 500 || plan.BaseRef != "hive/fix-41" || plan.Layer != 2 || plan.Blocker != "test-org/console#41" {
		t.Fatalf("relay-recorded prerequisite: plan %+v, %q; want layer 2 on #500 with base hive/fix-41", plan, reason)
	}

	fork := relayRecordedPR()
	fork.FromFork = true
	offPol := pol
	offPol.Mode = config.StackModeOff
	cases := []struct {
		name   string
		pol    config.StackedPRsPolicy
		pr     github.PullRequest
		record func(string, int) bool
		want   string
	}{
		{"no record installed", pol, relayRecordedPR(), nil, stackHoldPersonHead},
		{"a person's PR the record does not name", pol, relayRecordedPR(), relayRecordOf("test-org/console#501"), stackHoldPersonHead},
		{"a record for another repository", pol, relayRecordedPR(), relayRecordOf("other-org/console#500"), stackHoldPersonHead},
		{"a fork, even with a record", pol, fork, record, stackHoldFork},
		{"mode off, even with a record", offPol, relayRecordedPR(), record, stackHoldModeOff},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if plan, reason := planDependentLayer(issue, tc.pol, []github.PullRequest{tc.pr}, true, tc.record); reason != tc.want {
				t.Fatalf("reason = %q (plan %+v), want %q", reason, plan, tc.want)
			}
		})
	}
}

func TestStackDependent_KickStacksOnRelayRecordedPrereq(t *testing.T) {
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	before, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, relayRecordedPR()))
	if !strings.Contains(before, "console#42 blocked by test-org/console#41") || strings.Contains(before, "stacked dispatch") {
		t.Fatalf("without a relay record the issue is held as today:\n%s", before)
	}
	s.SetRelayOpenedPRLookup(relayRecordOf("test-org/console#500"))
	out, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, relayRecordedPR()))
	for _, want := range []string{"test-org/console#42", "open PR #500", "base `hive/fix-41`", "layer 2 of #500", "Stacked on #500"} {
		if !strings.Contains(out, want) {
			t.Errorf("kick missing %q:\n%s", want, out)
		}
	}
}

func TestStackDependent_RelayRecordModeOffIsUnchanged(t *testing.T) {
	baseline := newSchedulerWithIoscan(false)
	want, _ := baseline.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, relayRecordedPR()))
	for _, mode := range []string{"", config.StackModeOff} {
		s := newStackingScheduler(mode, 0, true)
		s.SetRelayOpenedPRLookup(relayRecordOf("test-org/console#500"))
		got, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, relayRecordedPR()))
		if got != want {
			t.Fatalf("mode %q with a relay record changed the kick:\ngot:\n%s\nwant:\n%s", mode, got, want)
		}
	}
}

func TestStackRedMain_StacksOnRelayRecordedFix(t *testing.T) {
	fix := redMainFixPR()
	fix.AppAuthored = false
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	held, _ := s.formatIssueListLeased("fixer", redMainReadyIssues(), false, redMainLease(redMainConsoleFacts(600), fix))
	if strings.Contains(held, "stacked dispatch") {
		t.Fatalf("a fix-main PR without a relay record must not be stacked on:\n%s", held)
	}
	s.SetRelayOpenedPRLookup(relayRecordOf("test-org/console#600"))
	out, _ := s.formatIssueListLeased("fixer", redMainReadyIssues(), false, redMainLease(redMainConsoleFacts(600), fix))
	for _, want := range []string{"stacked dispatch: main is red and open PR #600 fixes it", "base `hive/fix-main-unit`", "layer 2 of #600"} {
		if !strings.Contains(out, want) {
			t.Errorf("kick missing %q:\n%s", want, out)
		}
	}
}
