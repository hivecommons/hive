package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// On an L6 hive, an agent pull request in a repository held at a lower level
// is not merged by the merge relay and gets the review hold; one in a
// repository at the hive's level is merged and gets no hold
// (hivecommons/hive#28676). The sweeping lanes are covered by
// TestMergeLanesLeaveARepoHeldBelowL6Alone in pkg/github/automerge.
func TestRepoHeldBelowL6GetsReviewHoldAndNoRelayMerge(t *testing.T) {
	l5, l4 := 5, 4
	for _, tc := range []struct {
		repo string
		held bool
	}{{"acme/plain", false}, {"acme/demoted", true}, {"acme/lowered", true}} {
		t.Run(tc.repo, func(t *testing.T) {
			hiveLevel := config.MaxACMMLevel
			cfg := pushTestConfig()
			cfg.ACMMLevel = &hiveLevel
			cfg.Agents = map[string]config.AgentConfig{"scanner": {Enabled: true, Backend: "claude", Mode: "ISSUES_PRS_MERGE"}}
			cfg.Project.Repos = []string{"plain", "demoted", "lowered"}
			cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "demoted", ACMMLevel: &l5}, {Repo: "lowered", ACMMLevel: &l4}}

			rt := cruxtest.NewRuntime(cfg.Agents, discardLogger(), crux.ProjectContext{ACMMLevel: hiveLevel})
			rt.SetRepoAutoMergeEnabledResolver(cfg.RepoAutoMergeEnabled)
			if err := rt.AuthorizeMerge("scanner", 0, tc.repo); (err != nil) != tc.held {
				t.Errorf("merge relay refused = %v (%v), want %v", err != nil, err, tc.held)
			}

			b := &boot{cfg: cfg, agentMgr: rt}
			if got := b.selfAuthorizationHoldEnabled(tc.repo); got != tc.held {
				t.Errorf("self-authorization hold = %v, want %v", got, tc.held)
			}

			// The hold as the hive states it to the agent it sends back.
			store, _ := newTestEscalationStore(t)
			kicker := &fakeKicker{}
			o := escalation.Observation{Repo: tc.repo, Number: 7, Agent: "scanner", HeadSHA: "abc"}
			if !deliverReEngagement(cfg, store, o, "abc", kicker, alwaysAvailable, discardLogger()) || len(kicker.kicks) != 1 {
				t.Fatalf("kicks = %+v, want one", kicker.kicks)
			}
			if got := strings.Contains(kicker.kicks[0].message, github.ReadyForReviewLabelName()); got != tc.held {
				t.Errorf("kick names the review hold = %v, want %v", got, tc.held)
			}
		})
	}
}

// The queued lane's approve-and-unhold opt-in reads the level in force for
// the repository, not the hive's raw level (hivecommons/hive#28676): on an
// L6 hive a repository held at exactly L5 qualifies, one held below L5 does
// not, and a repository without an override keeps the answer it always had.
func TestQueueOnApproveAndUnholdFollowsTheRepoLevelInForce(t *testing.T) {
	l5, l4 := 5, 4
	optedIn := []string{"plain", "demoted", "lowered"}
	cases := []struct {
		hiveLevel int
		repo      string
		want      bool
	}{
		{config.MaxACMMLevel, "acme/plain", false},  // effective L6: self-merge already applies
		{config.MaxACMMLevel, "acme/demoted", true}, // held at exactly L5 on an L6 hive
		{config.MaxACMMLevel, "acme/lowered", false},
		{5, "acme/plain", true}, // an L5 hive, no override: the pre-#28676 answer
		{5, "acme/lowered", false},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("hive-L%d-%s", tc.hiveLevel, tc.repo), func(t *testing.T) {
			cfg := pushTestConfig()
			cfg.ACMMLevel = &tc.hiveLevel
			cfg.AutoMerge.QueueOnApproveAndUnhold = optedIn
			cfg.Project.Repos = []string{"plain", "demoted", "lowered"}
			cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "demoted", ACMMLevel: &l5}, {Repo: "lowered", ACMMLevel: &l4}}
			redirectReviewPaths(t)
			opts := governorAutoMergeOptions(cfg, nil, nil, discardLogger())
			if opts.QueueOnApproveAndUnhold == nil {
				t.Fatal("governorAutoMergeOptions set no QueueOnApproveAndUnhold gate")
			}
			if got := opts.QueueOnApproveAndUnhold(tc.repo); got != tc.want {
				t.Errorf("QueueOnApproveAndUnhold(%q) = %v, want %v", tc.repo, got, tc.want)
			}
		})
	}
	// A hive with no level set fails closed: repoLevelPtr hands the gate nil.
	cfg := pushTestConfig()
	cfg.ACMMLevel = nil
	cfg.AutoMerge.QueueOnApproveAndUnhold = optedIn
	redirectReviewPaths(t)
	opts := governorAutoMergeOptions(cfg, nil, nil, discardLogger())
	if opts.QueueOnApproveAndUnhold == nil || opts.QueueOnApproveAndUnhold("acme/plain") {
		t.Error("a hive with no ACMM level must fail the approve-and-unhold gate closed")
	}
	if got := repoLevelPtr(nil, "acme/plain"); got != nil {
		t.Error("repoLevelPtr(nil, …) must be nil so the gate fails closed")
	}
}
