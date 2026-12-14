package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// TestFlowBalanceInputUsesActionableDepthAndMatchedUnits pins the quantity the
// governor thresholds are compared to and the units of the decision count:
// the depth is actionable issues + PRs, and your-turn items are counted over
// the same issues + PRs open-item set, never over issues alone.
func TestFlowBalanceInputUsesActionableDepthAndMatchedUnits(t *testing.T) {
	s := &Server{deps: &Dependencies{Config: &config.Config{}}}
	st := &StatusPayload{
		Governor: FrontendGovernor{Issues: 12, PRs: 9},
		OpenItems: FrontendOpenItems{
			Issues: 30,
			PRs:    11,
			Total:  999, // broader than issues + PRs: must not be the depth
			Buckets: FrontendOpenItemBuckets{
				Actionable: FrontendOpenItemKinds{PRs: 9},
				Blocked:    FrontendOpenItemKinds{PRs: 3},
			},
		},
		YourTurn: &FrontendYourTurn{Issues: 4, PRs: 2},
	}

	in := s.flowBalanceInput(st)
	if in.Depth != 21 {
		t.Errorf("Depth = %d, want the actionable issues + PRs (21), not OpenItems.Total", in.Depth)
	}
	if in.OpenItems != 41 {
		t.Errorf("OpenItems = %d, want open issues + PRs (41)", in.OpenItems)
	}
	if in.NeedsHuman != 6 {
		t.Errorf("NeedsHuman = %d, want your-turn issues + PRs (6)", in.NeedsHuman)
	}
	if in.ActionablePRs != 9 || in.BlockedPRs != 3 {
		t.Errorf("PR backlog = %d actionable / %d blocked, want 9 / 3", in.ActionablePRs, in.BlockedPRs)
	}
}

// TestFlowBalanceInputFallbacks covers a snapshot that only carries bucket
// counts: depth falls back to actionable buckets, the open-item denominator to
// the total, and actionable PRs to the bucket count.
func TestFlowBalanceInputFallbacks(t *testing.T) {
	s := &Server{deps: &Dependencies{Config: &config.Config{}}}
	st := &StatusPayload{
		OpenItems: FrontendOpenItems{
			Total: 50,
			Buckets: FrontendOpenItemBuckets{
				Actionable: FrontendOpenItemKinds{Issues: 5, PRs: 7},
			},
		},
	}

	in := s.flowBalanceInput(st)
	if in.Depth != 12 {
		t.Errorf("Depth = %d, want the actionable bucket total (12)", in.Depth)
	}
	if in.OpenItems != 50 {
		t.Errorf("OpenItems = %d, want the Total fallback (50)", in.OpenItems)
	}
	if in.ActionablePRs != 7 {
		t.Errorf("ActionablePRs = %d, want the actionable bucket count (7)", in.ActionablePRs)
	}
}

// flowBalanceTestServer is a server whose governor thresholds are explicit
// (quiet 10, busy 100, surge 200), so every test state below is in the busy
// band and only the bottleneck rules decide what flow balance says.
func flowBalanceTestServer() *Server {
	cfg := &config.Config{}
	cfg.Governor.Modes = map[string]config.ModeConfig{
		"surge": {Threshold: 200},
		"busy":  {Threshold: 100},
		"quiet": {Threshold: 10},
	}
	return &Server{deps: &Dependencies{Config: cfg}}
}

func flowBalanceAlert(s *Server) (SystemAlert, bool) {
	s.systemAlertsMu.Lock()
	defer s.systemAlertsMu.Unlock()
	for _, a := range s.systemAlerts {
		if a.ID == flowBalanceAlertID {
			return a, true
		}
	}
	return SystemAlert{}, false
}

// TestFlowBalanceComputesYourTurnWhenPayloadLacksIt pins hivecommons/hive#23478:
// the assembled status payload carries no YourTurn, so flow balance must work
// the your-turn count out from the repo rows. With most open items waiting on
// a person, the alert names the decision, not the drain lanes.
func TestFlowBalanceComputesYourTurnWhenPayloadLacksIt(t *testing.T) {
	s := flowBalanceTestServer()
	var prs []github.PullRequest
	for n := 1; n <= 5; n++ {
		prs = append(prs, cpPR13646(n))
	}
	issues := []github.Issue{cpIssue13646(31), cpIssue13646(32), cpIssue13646(33)}
	repo := cpRepo13646(prs, issues, nil)
	st := &StatusPayload{
		Repos: []FrontendRepo{repo},
		// Governor PRs are over half the depth, so without the your-turn
		// count the drain rule would fire.
		Governor:  FrontendGovernor{Issues: 2, PRs: 15},
		OpenItems: FrontendOpenItems{Issues: 3, PRs: 15},
	}

	in := s.flowBalanceInput(st)
	if in.NeedsHuman == 0 {
		t.Fatal("NeedsHuman = 0: the your-turn rows were not counted")
	}
	if st.Repos[0].CriticalPath != nil || st.Repos[0].YourTurn != nil {
		t.Error("flowBalanceInput wrote critical-path fields onto the payload's rows")
	}

	s.reconcileFlowBalance(st)
	a, ok := flowBalanceAlert(s)
	if !ok {
		t.Fatal("no flow-balance alert")
	}
	if !strings.Contains(a.Message, "open items need your decision") {
		t.Errorf("alert = %q, want the your-turn decision message", a.Message)
	}
	if strings.Contains(a.Message, "bottleneck") {
		t.Errorf("alert = %q, named the drain lanes while items wait on a person", a.Message)
	}
}

// TestFlowBalanceActionablePRsUseBucketUnits pins the knuckle numbers from
// hivecommons/hive#23478: the governor counts 82 PRs, but only 8 are in the
// actionable bucket (4 blocked). Drain work must be counted in the same bucket
// family as the blocked count, so this is no drain bottleneck.
func TestFlowBalanceActionablePRsUseBucketUnits(t *testing.T) {
	s := flowBalanceTestServer()
	st := &StatusPayload{
		Governor: FrontendGovernor{Issues: 7, PRs: 82},
		OpenItems: FrontendOpenItems{
			Issues: 120,
			PRs:    104,
			Buckets: FrontendOpenItemBuckets{
				Actionable: FrontendOpenItemKinds{Issues: 5, PRs: 8},
				Blocked:    FrontendOpenItemKinds{PRs: 4},
			},
		},
		YourTurn: &FrontendYourTurn{},
	}

	in := s.flowBalanceInput(st)
	if in.Depth != 89 {
		t.Fatalf("Depth = %d, want 89", in.Depth)
	}
	if in.ActionablePRs != 8 || in.BlockedPRs != 4 {
		t.Errorf("PR backlog = %d actionable / %d blocked, want the bucket counts 8 / 4", in.ActionablePRs, in.BlockedPRs)
	}
	if got := autobalance.Evaluate(in); got != nil && strings.Contains(got.Summary, "bottleneck") {
		t.Errorf("summary = %q, want no drain-bottleneck summary", got.Summary)
	}
}

// TestFlowBalanceClearsStaleAlert pins hivecommons/hive#23478: once the state
// stops warranting a suggestion and the interval has passed, the posted alert
// clears instead of stating old counts forever. Inside the interval the
// existing silence still keeps it.
func TestFlowBalanceClearsStaleAlert(t *testing.T) {
	s := flowBalanceTestServer()
	drain := &StatusPayload{
		Governor:  FrontendGovernor{Issues: 2, PRs: 30},
		OpenItems: FrontendOpenItems{Issues: 40, PRs: 30},
		YourTurn:  &FrontendYourTurn{},
	}
	s.reconcileFlowBalance(drain)
	a, ok := flowBalanceAlert(s)
	if !ok || !strings.Contains(a.Message, "Drain lanes are the bottleneck") {
		t.Fatalf("alert = %+v (present %v), want the drain-lanes advisory", a, ok)
	}

	calm := &StatusPayload{
		Governor:  FrontendGovernor{Issues: 15, PRs: 2},
		OpenItems: FrontendOpenItems{Issues: 40, PRs: 2},
		YourTurn:  &FrontendYourTurn{},
	}
	s.reconcileFlowBalance(calm)
	if _, ok := flowBalanceAlert(s); !ok {
		t.Fatal("alert cleared inside the interval; the interval silence must be unchanged")
	}

	interval := s.deps.Config.Governor.FlowBalanceInterval()
	s.flowBalance.mu.Lock()
	s.flowBalance.lastAt = s.flowBalance.lastAt.Add(-interval - time.Minute)
	s.flowBalance.mu.Unlock()

	s.reconcileFlowBalance(calm)
	if a, ok := flowBalanceAlert(s); ok {
		t.Errorf("stale flow-balance alert still shown after the interval: %q", a.Message)
	}
	if cur := s.flowBalance.currentSuggestion(); cur != nil {
		t.Errorf("current suggestion = %+v, want none", cur)
	}
}
