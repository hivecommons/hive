package relaystats

import (
	"strings"
	"testing"
	"time"
)

func TestRecordThrottlesLogsButCountsEverything(t *testing.T) {
	Reset()
	clock := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	now = func() time.Time { return clock }
	t.Cleanup(func() { now = time.Now; Reset() })

	if logNow, _ := Record(407, "proxy authentication required"); !logNow {
		t.Fatal("first refusal must log")
	}
	if logNow, _ := Record(407, "proxy authentication required"); logNow {
		t.Fatal("second refusal inside the gap must not log")
	}
	clock = clock.Add(logGap)
	logNow, suppressed := Record(407, "proxy authentication required")
	if !logNow || suppressed != 1 {
		t.Fatalf("after the gap: logNow=%v suppressed=%d, want true and 1", logNow, suppressed)
	}
	Record(403, "writes go through hive's relays")
	Record(503, "credential unavailable")

	n407, n403, n503 := Counts()
	if n407 != 3 || n403 != 1 || n503 != 1 {
		t.Fatalf("counts = %d/%d/%d, want 3/1/1", n407, n403, n503)
	}
	s := Summary()
	for _, want := range []string{"407=3", "403=1", "503=1", "credential unavailable"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary %q lacks %q", s, want)
		}
	}
}

func TestSummaryEmptyWithoutRefusals(t *testing.T) {
	Reset()
	if s := Summary(); s != "" {
		t.Fatalf("summary = %q, want empty", s)
	}
}

func TestMintFailureRecordedBoundedAndCleared(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	reason := "creating scoped token for tier shared-uid-read: POST https://api.github.com/app/installations/1/access_tokens: 404 Not Found"
	RecordMintFailure(reason)
	if got := LastMintFailure(); got != reason {
		t.Fatalf("last mint failure = %q, want the recorded reason", got)
	}

	RecordMintFailure(strings.Repeat("x", maxMintFailureLen+10))
	if got := LastMintFailure(); len(got) != maxMintFailureLen {
		t.Fatalf("bounded mint failure length = %d, want %d", len(got), maxMintFailureLen)
	}

	ClearMintFailure()
	if got := LastMintFailure(); got != "" {
		t.Fatalf("mint failure after clear = %q, want empty", got)
	}
}

// A recorded mint failure rides along in the summary only when the relay has
// refused something, and Reset drops it with the counters.
func TestSummaryCarriesMintFailureOnlyWithRefusals(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	RecordMintFailure("no GitHub App auth to mint a read token")
	if s := Summary(); s != "" {
		t.Fatalf("summary without refusals = %q, want empty", s)
	}
	Record(503, "the GitHub read credential is unavailable; retry shortly")
	s := Summary()
	for _, want := range []string{"503=1", "credential mint: no GitHub App auth to mint a read token"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary %q lacks %q", s, want)
		}
	}
	Reset()
	if got := LastMintFailure(); got != "" {
		t.Fatalf("mint failure after Reset = %q, want empty", got)
	}
}
