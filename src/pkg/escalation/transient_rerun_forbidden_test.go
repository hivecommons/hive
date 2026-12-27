package escalation

import (
	"path/filepath"
	"testing"
)

// projectbluefin/ps-printer-app#403: an agent triaged the red head as
// infrastructure and GitHub refused the hive's re-run. No fixer can repair
// that head, so the next settled pass hands it to a person, once.
func TestSweepTransientRerunForbiddenEscalatesOnce(t *testing.T) {
	s := Load(filepath.Join(t.TempDir(), "l.json"))
	key := Key("o/r", 1)
	head := transientObs("a", true)
	s.ObserveRed([]Observation{head})
	s.RecordTransientRerunOutcome("o/r", 1, "a", "rerun-forbidden")

	running := head
	running.CIRunning = true
	if got := s.Sweep([]Observation{running}, DefaultThreshold)[key]; got.NewlyEscala {
		t.Fatalf("running CI escalated: %+v", got)
	}
	got := s.Sweep([]Observation{head}, DefaultThreshold)[key]
	if !got.NewlyEscala {
		t.Fatalf("re-run forbidden on a transient-triaged head: NewlyEscala = %v, want true", got.NewlyEscala)
	}
	if got.ReEngagements != 0 {
		t.Fatalf("ReEngagements = %d, want 0", got.ReEngagements)
	}
	s.MarkEscalated("o/r", 1)
	if again := s.Sweep([]Observation{head}, DefaultThreshold)[key]; again.NewlyEscala || !again.Escalated {
		t.Fatalf("escalation must fire once: %+v", again)
	}
}

// Only a refusal on the still-triaged head escalates. A re-run that happened,
// one with nothing to re-run, a stale triage and a new head all stay with the
// ordinary fix loop.
func TestSweepTransientRerunOtherOutcomesStayInTheFixLoop(t *testing.T) {
	for _, tc := range []struct {
		name, skipped, head string
		triaged             bool
	}{
		{"re-run done", "", "a", true},
		{"no failed runs", "no-failed-runs", "a", true},
		{"write-back gate refusal", "repo-mode-off", "a", true},
		{"triage went stale", "rerun-forbidden", "a", false},
		{"new head", "rerun-forbidden", "b", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Load(filepath.Join(t.TempDir(), "l.json"))
			s.ObserveRed([]Observation{transientObs("a", true)})
			s.RecordTransientRerunOutcome("o/r", 1, "a", tc.skipped)
			next := transientObs(tc.head, tc.triaged)
			s.ObserveRed([]Observation{next})
			if got := s.Sweep([]Observation{next}, DefaultThreshold)[Key("o/r", 1)]; got.NewlyEscala {
				t.Fatalf("escalated: %+v", got)
			}
		})
	}
}
