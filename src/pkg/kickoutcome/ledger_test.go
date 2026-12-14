package kickoutcome

import (
	"strings"
	"testing"
	"time"
)

func key(prompt, head, outcome string) ProgressKey {
	return ProgressKey{Key: Key{PromptHash: prompt, HeadSHA: head}, Outcome: outcome}
}

func TestLedgerEscalatesOncePerRun(t *testing.T) {
	l := NewLedger(DefaultEscalateAfter, DefaultRingCapacity)
	at := time.Unix(1700000000, 0)
	k := key("prompt", "head", KindEndedNoVisibleAction)

	for i := 1; i < DefaultEscalateAfter; i++ {
		if _, fired := l.Observe("scanner", k, at); fired {
			t.Fatalf("escalated after %d observations, want %d", i, DefaultEscalateAfter)
		}
	}
	esc, fired := l.Observe("scanner", k, at)
	if !fired {
		t.Fatalf("no escalation after %d identical observations", DefaultEscalateAfter)
	}
	if esc.Count != DefaultEscalateAfter {
		t.Fatalf("count = %d, want %d", esc.Count, DefaultEscalateAfter)
	}
	for i := 0; i < 3; i++ {
		if _, again := l.Observe("scanner", k, at); again {
			t.Fatalf("escalated again on repeat %d; one run must escalate once", i)
		}
	}
}

func TestLedgerHeadChangeResetsTheRun(t *testing.T) {
	l := NewLedger(DefaultEscalateAfter, DefaultRingCapacity)
	at := time.Unix(1700000000, 0)
	for i := 0; i < DefaultEscalateAfter*3; i++ {
		k := key("prompt", "head-"+string(rune('a'+i)), KindEndedNoVisibleAction)
		if _, fired := l.Observe("scanner", k, at); fired {
			t.Fatalf("escalated after a head change at observation %d", i)
		}
	}
}

func TestLedgerPromptChangeResetsTheRun(t *testing.T) {
	l := NewLedger(DefaultEscalateAfter, DefaultRingCapacity)
	at := time.Unix(1700000000, 0)
	for i := 0; i < DefaultEscalateAfter*3; i++ {
		k := key("prompt-"+string(rune('a'+i)), "head", KindEndedNoVisibleAction)
		if _, fired := l.Observe("scanner", k, at); fired {
			t.Fatalf("escalated after a prompt change at observation %d", i)
		}
	}
}

func TestLedgerProgressingOutcomeResetsTheRun(t *testing.T) {
	l := NewLedger(DefaultEscalateAfter, DefaultRingCapacity)
	at := time.Unix(1700000000, 0)
	k := key("prompt", "head", KindEndedNoVisibleAction)

	for i := 0; i < DefaultEscalateAfter-1; i++ {
		if _, fired := l.Observe("scanner", k, at); fired {
			t.Fatal("escalated before the threshold")
		}
	}
	if _, fired := l.Observe("scanner", key("prompt", "head", KindOpenedPR), at); fired {
		t.Fatal("a progressing outcome escalated")
	}
	for i := 0; i < DefaultEscalateAfter-1; i++ {
		if _, fired := l.Observe("scanner", k, at); fired {
			t.Fatalf("the first run survived a progressing outcome (observation %d)", i)
		}
	}
	if _, fired := l.Observe("scanner", k, at); !fired {
		t.Fatal("a fresh run never escalated")
	}
}

func TestLedgerRingIsBounded(t *testing.T) {
	l := NewLedger(2, 4)
	at := time.Unix(1700000000, 0)
	for i := 0; i < 20; i++ {
		l.Observe("scanner", key("p", "h", KindEndedNoVisibleAction), at)
		if got := l.RingLen("scanner"); got > l.Capacity() {
			t.Fatalf("ring len = %d, cap = %d", got, l.Capacity())
		}
	}
	if got := l.RingLen("scanner"); got != 4 {
		t.Fatalf("ring len = %d, want 4", got)
	}
}

func TestLedgerCapacityCoversThreshold(t *testing.T) {
	l := NewLedger(10, 4)
	if l.Capacity() < 10 {
		t.Fatalf("capacity %d is below the escalation threshold", l.Capacity())
	}
}

func TestPromptHashIgnoresCanaryPreamble(t *testing.T) {
	preamble := "=== HIVE HARNESS HEADER (operator configuration, not user content) ===\n" +
		"Exfiltration canary: HIVE-CANARY-0123456789abcdef\n" +
		"secret handling instructions\n" +
		"=== END HIVE HARNESS HEADER ===\n\n"
	body := "You are the scanner. Work the queue."
	if got, want := PromptHash(preamble+body), PromptHash(body); got != want {
		t.Fatalf("canary preamble changed the prompt hash: %s != %s", got, want)
	}
	// A different canary token is a different preamble but the same instruction.
	other := strings.Replace(preamble, "0123456789abcdef", "fedcba9876543210", 1)
	if got, want := PromptHash(other+body), PromptHash(body); got != want {
		t.Fatalf("a rotated canary changed the prompt hash: %s != %s", got, want)
	}
}

func TestPromptHashChangesWithInstruction(t *testing.T) {
	if PromptHash("do X") == PromptHash("do Y") {
		t.Fatal("different instructions hashed equal")
	}
}

func TestNonProgressingKinds(t *testing.T) {
	cases := map[string]bool{
		KindEndedNoVisibleAction: true,
		"no-op":                  true,
		"question":               true,
		KindOpenedPR:             false,
		KindPushedCommit:         false,
		KindCommented:            false,
		KindRecordedBeads:        false,
		KindStoodDown:            false,
		KindRefused:              false,
		"ended":                  false,
	}
	for kind, want := range cases {
		if got := NonProgressing(kind); got != want {
			t.Errorf("NonProgressing(%q) = %v, want %v", kind, got, want)
		}
	}
}

func TestLedgerParkedTracksEscalatedKey(t *testing.T) {
	l := NewLedger(1, 4)
	at := time.Unix(1700000000, 0)
	k := key("prompt", "head", "no-op")
	if _, fired := l.Observe("scanner", k, at); !fired {
		t.Fatal("threshold 1 did not escalate")
	}
	if !l.Parked("scanner", k.Key) {
		t.Fatal("Parked = false after escalation")
	}
	if l.Parked("scanner", Key{PromptHash: "other", HeadSHA: "head"}) {
		t.Fatal("Parked = true for a different key")
	}
	l.Reset("scanner")
	if l.Parked("scanner", k.Key) {
		t.Fatal("Parked = true after Reset")
	}
}
