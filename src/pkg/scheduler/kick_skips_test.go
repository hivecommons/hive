package scheduler

import (
	"os"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func TestKickSkipsExplainIdleLaneAndRecheckForNewWork(t *testing.T) {
	s := reviewerTestScheduler(t, 5, reviewerNoneEscalatedFixture)
	target := config.CadenceTargetKey("adjudicator", "test-org/console")
	for i := 0; i < 2; i++ {
		messages, skipped := s.BuildKickMessagesWithSkips(&github.ActionableResult{}, []string{target, "scanner"}, nil)
		if len(messages) != 1 || messages[0].Agent != "scanner" {
			t.Fatalf("idle lane should leave scanner's kick intact: %+v", messages)
		}
		if len(skipped) != 1 || skipped[0] != target+" (nothing to adjudicate)" {
			t.Fatalf("skips = %v, want scoped adjudicator idle reason", skipped)
		}
	}
	if err := os.WriteFile(ciFailingPath, []byte(reviewerOneEscalatedFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	messages, skipped := s.BuildKickMessagesWithSkips(&github.ActionableResult{}, []string{target}, nil)
	if len(skipped) != 0 || len(messages) != 1 || messages[0].Agent != "adjudicator" {
		t.Fatalf("new adjudication work must be eligible immediately: messages=%+v skips=%v", messages, skipped)
	}
}

func TestSupervisorKickSkipsUnchangedFaultsUntilFallback(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name      string
		current   map[string]struct{}
		delivered time.Time
		wantSkip  bool
	}{
		{name: "not delivered", current: map[string]struct{}{"scanner:Ready": {}}},
		{name: "unchanged", current: map[string]struct{}{"scanner:Ready": {}}, delivered: now.Add(-5*time.Hour - 59*time.Minute), wantSkip: true},
		{name: "changed", current: map[string]struct{}{"scanner:Producing": {}}, delivered: now.Add(-time.Hour)},
		{name: "cleared", current: map[string]struct{}{}, delivered: now.Add(-time.Hour)},
		{name: "fallback", current: map[string]struct{}{"scanner:Ready": {}}, delivered: now.Add(-6 * time.Hour)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newScheduler()
			actionable := &github.ActionableResult{}
			prior, skips := s.BuildKickMessagesWithSkips(actionable, []string{"supervisor"}, func() map[string]struct{} {
				return map[string]struct{}{"scanner:Ready": {}}
			})
			if len(prior) != 1 || len(skips) != 0 {
				t.Fatalf("first kick = %v, skips = %v; want supervisor kickoff", prior, skips)
			}
			if !tt.delivered.IsZero() {
				s.RecordSupervisorKick(prior[0], tt.delivered)
			}

			messages, skips := s.BuildKickMessagesWithSkips(actionable, []string{"scanner", "supervisor"}, func() map[string]struct{} {
				return tt.current
			})
			if tt.wantSkip {
				if len(messages) != 1 || messages[0].Agent != "scanner" ||
					len(skips) != 1 || skips[0] != "supervisor (supervisor fault set unchanged)" {
					t.Fatalf("want scanner kick and supervisor skip, got kicks = %v, skips = %v", messages, skips)
				}
			} else if len(messages) != 2 || messages[0].Agent != "scanner" || messages[1].Agent != "supervisor" || len(skips) != 0 {
				t.Fatalf("want scanner and supervisor kicks, got kicks = %v, skips = %v", messages, skips)
			}
		})
	}
}

func TestKickProductionPeriodIncludesSupervisorFallback(t *testing.T) {
	s := newScheduler()
	for _, tt := range []struct {
		agent  string
		period time.Duration
		want   time.Duration
	}{
		{"supervisor", 5 * time.Minute, 6 * time.Hour},
		{"supervisor", 24 * time.Hour, 24 * time.Hour},
		{"scanner", 5 * time.Minute, 5 * time.Minute},
	} {
		if got := s.KickProductionPeriod(tt.agent, tt.period); got != tt.want {
			t.Errorf("%s with %v cadence: got %v, want %v", tt.agent, tt.period, got, tt.want)
		}
	}
}
