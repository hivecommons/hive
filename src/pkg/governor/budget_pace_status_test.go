package governor

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// paceStatusGovernor is a governor 2 days into a 7-day window with 600 of
// 1000 tokens spent: ratio 0.6 ÷ (2/7) = 2.1, well over the 1.2 default.
func paceStatusGovernor(t *testing.T, mode string) *Governor {
	t.Helper()
	cfg, agents := standardConfig("reviewer", "scanner", config.ClankerRoleSupervisor)
	cfg.Budget.PaceOffload = mode
	g := New(cfg, agents, testLogger())
	now := paceT0.Add(48 * time.Hour)
	g.now = func() time.Time { return now }
	g.mu.Lock()
	g.budget.WeeklyLimit = 1000
	g.budget.CurrentSpend = 600
	g.budget.ResetAt = paceT0
	g.budget.ByAgent = map[string]int64{"reviewer": 500, "scanner": 100, config.ClankerRoleSupervisor: 900}
	g.mu.Unlock()
	g.SetPaceOffloadRoster([]PaceContributor{
		{ID: "alice", Online: true, Tier: "trusted", ModelAccepted: true},
		{ID: "bob", Online: true, Tier: "new", ModelAccepted: true},
	})
	return g
}

func TestPaceOffloadStatusRecommendsWithoutActing(t *testing.T) {
	g := paceStatusGovernor(t, config.PaceOffloadRecommend)
	st := g.PaceOffloadStatus()
	if !st.PaceOK || st.Pace == nil || !near(st.Pace.Ratio, 2.1) {
		t.Fatalf("pace ok=%v pace=%+v, want ratio 2.1", st.PaceOK, st.Pace)
	}
	r := st.Recommendation
	if r.Action != PaceActionOffload || r.Role != "reviewer" || r.Contributor != "alice" {
		t.Fatalf("recommendation %+v, want offload reviewer to alice", r)
	}
	if r.Apply || st.Acting || st.Note != "" {
		t.Fatalf("recommend mode must only show: apply=%v acting=%v note=%q", r.Apply, st.Acting, st.Note)
	}
	if _, ok := st.RoleSpend[config.ClankerRoleSupervisor]; ok {
		t.Fatalf("role_spend %v must not offer the supervisor", st.RoleSpend)
	}
	if st.Contributors != 2 || st.EligibleContributors != 1 {
		t.Fatalf("contributors=%d eligible=%d, want 2 and 1", st.Contributors, st.EligibleContributors)
	}
	if st.Offloaded == nil {
		t.Fatal("offloaded must marshal as [] not null")
	}
}

// on must not silently act while the assignment is unwired: it still shows
// only, and says so.
func TestPaceOffloadStatusOnModeSaysItIsNotActing(t *testing.T) {
	st := paceStatusGovernor(t, config.PaceOffloadOn).PaceOffloadStatus()
	if st.Recommendation.Action != PaceActionOffload || st.Recommendation.Apply || st.Acting {
		t.Fatalf("on: recommendation %+v acting=%v, want an unapplied offload", st.Recommendation, st.Acting)
	}
	if st.Note != PaceOffloadNotActingNote {
		t.Fatalf("note %q, want the not-acting note", st.Note)
	}
	if strings.Contains(st.Note, "yet") || !strings.Contains(st.Note, "contributor_first") {
		t.Fatalf("note %q must not promise automatic hand-off and must name contributor_first", st.Note)
	}
}

func TestPaceOffloadStatusNoBudgetHasReason(t *testing.T) {
	g := paceStatusGovernor(t, config.PaceOffloadRecommend)
	g.mu.Lock()
	g.budget.WeeklyLimit = 0
	g.mu.Unlock()
	st := g.PaceOffloadStatus()
	if st.PaceOK || st.Pace != nil || !strings.Contains(st.NoPaceReason, "no token budget") {
		t.Fatalf("ok=%v pace=%v reason=%q, want no pace with a reason", st.PaceOK, st.Pace, st.NoPaceReason)
	}
	if st.Recommendation.Action != PaceActionNone {
		t.Fatalf("recommendation %+v, want none without a pace", st.Recommendation)
	}
}

func TestObservePaceOffloadReportsEachChangeOnce(t *testing.T) {
	g := paceStatusGovernor(t, config.PaceOffloadRecommend)
	if _, changed := g.ObservePaceOffload(); !changed {
		t.Fatal("first observation must report a change")
	}
	if _, changed := g.ObservePaceOffload(); changed {
		t.Fatal("an unchanged recommendation must not be reported again")
	}
	g.SetPaceOffloadRoster(nil)
	st, changed := g.ObservePaceOffload()
	if !changed || st.Recommendation.Action != PaceActionNone {
		t.Fatalf("roster emptied: changed=%v recommendation %+v, want a change to none", changed, st.Recommendation)
	}
}

func TestPaceOffloadStatusPacesTheSubscriptionWindow(t *testing.T) {
	g := paceStatusGovernor(t, config.PaceOffloadRecommend)
	g.mu.Lock()
	g.budget.WeeklyLimit = 0
	g.mu.Unlock()
	g.SetPaceUsageGauge(func(time.Time) (PaceGaugeReading, bool) {
		return PaceGaugeReading{PctUsed: 60, WindowStart: paceT0, WindowEnd: paceT0.Add(7 * 24 * time.Hour)}, true
	})
	st := g.PaceOffloadStatus()
	if !st.PaceOK || st.Pace == nil || st.Pace.Source != PaceSourceUsageGauge || !near(st.Pace.Ratio, 2.1) {
		t.Fatalf("ok=%v pace=%+v reason=%q, want a usage_gauge pace of 2.1", st.PaceOK, st.Pace, st.NoPaceReason)
	}
	if st.Recommendation.Apply || st.Acting {
		t.Fatalf("the pace must stay advice only: %+v", st.Recommendation)
	}
}
