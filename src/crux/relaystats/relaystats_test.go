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
