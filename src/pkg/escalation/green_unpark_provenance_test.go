package escalation

import (
	"path/filepath"
	"testing"
)

// hivecommons/hive#23096: an agent put needs-human (with
// stage/085-needs-decision) on a PR while its CI was still running, asking
// the owner to decide. When CI turned green, Auto-un-park #1 lifted that
// needs-human as if it were a CI escalation, and the PR merged without the
// owner. A needs-human this ledger did not raise is not lifted by a green
// head.
func TestSweep_GreenHeadKeepsNeedsHumanTheLedgerDidNotRaise(t *testing.T) {
	s := Load(filepath.Join(t.TempDir(), "ledger.json"))
	key := Key("org/repo", 773)

	// CI pending, label already on: the sweep adopts it as escalated.
	pending := Observation{Repo: "org/repo", Number: 773, HeadSHA: "h1", Pending: true, Labeled: true}
	if r := s.Sweep([]Observation{pending}, DefaultThreshold)[key]; !r.Escalated || r.Unparked {
		t.Fatalf("pending pass: %+v", r)
	}

	// CI turns green: the label stays.
	green := Observation{Repo: "org/repo", Number: 773, HeadSHA: "h1", Labeled: true}
	for pass := range 2 {
		r := s.Sweep([]Observation{green}, DefaultThreshold)[key]
		if r.Unparked || !r.Escalated {
			t.Fatalf("pass %d: a needs-human the ledger did not raise must survive a green head: %+v", pass, r)
		}
	}
}

// The decision park outranks provenance: even a needs-human the hive raised
// stays while the PR waits on a person's decision (AwaitingDecision).
func TestSweep_GreenHeadKeepsNeedsHumanOnADecisionPark(t *testing.T) {
	s := Load(filepath.Join(t.TempDir(), "ledger.json"))
	escalate(t, s, "org/repo", 7)
	s.MarkLabelApplied("org/repo", 7)

	green := Observation{Repo: "org/repo", Number: 7, HeadSHA: "g", Labeled: true, AwaitingDecision: true}
	if r := s.Sweep([]Observation{green}, DefaultThreshold)[Key("org/repo", 7)]; r.Unparked || !r.Escalated {
		t.Fatalf("a decision-parked PR must keep needs-human on a green head: %+v", r)
	}
	rg := requiredGreenObs(7, "g2", true)
	rg.AwaitingDecision = true
	if r := s.Sweep([]Observation{rg}, DefaultThreshold)[Key("org/repo", 7)]; r.Unparked || !r.Escalated {
		t.Fatalf("a decision-parked PR must keep needs-human on a required-green head: %+v", r)
	}

	// Once the park is answered (the 085 label is gone), the hive's own
	// escalation is lifted as before.
	green.AwaitingDecision = false
	if r := s.Sweep([]Observation{green}, DefaultThreshold)[Key("org/repo", 7)]; !r.Unparked {
		t.Fatalf("the hive's own escalation must lift once no decision is owed: %+v", r)
	}
}
