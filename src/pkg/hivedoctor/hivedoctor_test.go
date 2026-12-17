package hivedoctor

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func healthySnapshot() Snapshot {
	return Snapshot{
		HiveID:          "hive-1",
		Version:         "v6.100.0",
		Commit:          "abc1234",
		HealthOK:        true,
		RelaysOnline:    2,
		LaneQueueDepths: map[string]int{"scanner": 3},
	}
}

func TestDeriveSignalsHealthyHiveHasNone(t *testing.T) {
	if got := DeriveSignals(healthySnapshot()); len(got) != 0 {
		t.Fatalf("healthy hive derived %d signals, want 0: %+v", len(got), got)
	}
}

func TestDeriveSignalsEachFailureClass(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*Snapshot)
		wantKey string
	}{
		{"health", func(s *Snapshot) { s.HealthOK = false; s.HealthFailing = []string{"github_auth", "agents"} }, ClassHealth},
		{"provider quota", func(s *Snapshot) { s.ProviderQuotaExhausted = true; s.ProviderQuota = "claude: spending limit" }, ClassProviderQuota},
		{"relay holds", func(s *Snapshot) { s.RelayHolds = []string{"alice: quota"} }, ClassRelayState},
		{"queue backlog", func(s *Snapshot) { s.LaneQueueDepths = map[string]int{"scanner": QueueBacklogLaneThreshold + 1} }, ClassQueueDepth},
		{"queue at threshold is not backlogged", func(s *Snapshot) { s.LaneQueueDepths = map[string]int{"scanner": QueueBacklogLaneThreshold} }, ""},
		{"ci failures", func(s *Snapshot) { s.CIFailures = 3; s.LastCIFailure = "org/repo#12 check build" }, ClassCIState},
		{"github unreachable", func(s *Snapshot) { s.GitHubUnreachable = true; s.GitHubReachability = "egress blocked" }, ClassGitHubReachability},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := healthySnapshot()
			tc.mutate(&snap)
			got := DeriveSignals(snap)
			if tc.wantKey == "" {
				if len(got) != 0 {
					t.Fatalf("derived %d signals, want 0", len(got))
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("derived %d signals, want 1: %+v", len(got), got)
			}
			if got[0].Key != tc.wantKey {
				t.Fatalf("signal key = %q, want %q", got[0].Key, tc.wantKey)
			}
			if strings.TrimSpace(got[0].Summary) == "" || strings.TrimSpace(got[0].Checked) == "" || strings.TrimSpace(got[0].LogHint) == "" {
				t.Fatalf("signal must carry a summary, what was checked and a log hint: %+v", got[0])
			}
		})
	}
}

func TestDeriveSignalsDeterministicOrder(t *testing.T) {
	snap := healthySnapshot()
	snap.HealthOK = false
	snap.CIFailures = 2
	snap.RelayHolds = []string{"alice: quota"}
	first := DeriveSignals(snap)
	second := DeriveSignals(snap)
	if len(first) != 3 {
		t.Fatalf("derived %d signals, want 3", len(first))
	}
	for i := range first {
		if first[i].Key != second[i].Key {
			t.Fatalf("order not deterministic: [%d] %q vs %q", i, first[i].Key, second[i].Key)
		}
	}
	want := []string{ClassCIState, ClassHealth, ClassRelayState}
	for i, k := range want {
		if first[i].Key != k {
			t.Fatalf("signal[%d].Key = %q, want %q", i, first[i].Key, k)
		}
	}
}

func TestSnapshotTableCarriesSelfReportFields(t *testing.T) {
	rows := healthySnapshot().Table()
	want := []string{"Hive", "Health", "Version", "Commit", "Provider quota", "Relay state", "Queue depth", "CI state"}
	if len(rows) != len(want) {
		t.Fatalf("table has %d rows, want %d", len(rows), len(want))
	}
	byField := map[string]string{}
	for _, r := range rows {
		byField[r.Field] = r.Value
	}
	for _, field := range want {
		if _, ok := byField[field]; !ok {
			t.Fatalf("table is missing the %q row", field)
		}
	}
	if byField["Version"] != "v6.100.0" || byField["Commit"] != "abc1234" {
		t.Fatalf("identity rows wrong: %+v", byField)
	}
}

func TestSignalMarker(t *testing.T) {
	sig := Signal{Key: ClassCIState}
	if got, want := sig.Marker(), "<!-- hive-doctor-signal:ci-state -->"; got != want {
		t.Fatalf("marker = %q, want %q", got, want)
	}
}

func TestBuildPromptCarriesContextFilingRulesAndSafety(t *testing.T) {
	snap := healthySnapshot()
	snap.HealthOK = false
	sig := DeriveSignals(snap)[0]
	prompt := BuildPrompt(sig, snap, "acme/hive-health")
	mustContain := []string{
		// Hive identity, version and commit.
		"hive-1", "v6.100.0", "abc1234",
		// The failing signal and what was checked.
		"hive deep health is not OK",
		// Dedupe per signal: comment on the existing open issue.
		"hive-doctor-signal:health",
		"DEDUPE FIRST",
		"acme/hive-health",
		// Bounded volume, stated as the named constant.
		"at most " + strconv.Itoa(MaxTasksPerDay) + " new issues per day",
		// The four refusals.
		"NEVER merge",
		"NEVER push to any branch",
		"NEVER change the running hive's configuration",
		"NEVER restart, stop or upgrade",
		// The snapshot table the doctor reads.
		"HEALTH SNAPSHOT",
	}
	for _, want := range mustContain {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt is missing %q\nprompt:\n%s", want, prompt)
		}
	}
}

func TestAllowDispatchBounds(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	sig := Signal{Key: ClassHealth}

	t.Run("fresh state allows", func(t *testing.T) {
		if ok, reason := AllowDispatch(DispatchState{}, sig, 0, now); !ok {
			t.Fatalf("refused: %s", reason)
		}
	})

	t.Run("per-run cap", func(t *testing.T) {
		if ok, reason := AllowDispatch(DispatchState{}, sig, MaxTasksPerRun, now); ok {
			t.Fatal("allowed past the per-run cap")
		} else if !strings.Contains(reason, "per-run") {
			t.Fatalf("reason = %q, want the per-run cap", reason)
		}
	})

	t.Run("per-signal gap", func(t *testing.T) {
		st := DispatchState{SignalAt: map[string]time.Time{ClassHealth: now.Add(-time.Hour)}}
		if ok, reason := AllowDispatch(st, sig, 0, now); ok {
			t.Fatal("allowed inside the signal gap")
		} else if !strings.Contains(reason, "gap") {
			t.Fatalf("reason = %q, want the signal gap", reason)
		}
		// Past the gap it is dispatchable again.
		st.SignalAt[ClassHealth] = now.Add(-SignalRedispatchGap - time.Minute)
		if ok, reason := AllowDispatch(st, sig, 0, now); !ok {
			t.Fatalf("refused past the gap: %s", reason)
		}
	})

	t.Run("daily cap", func(t *testing.T) {
		st := DispatchState{Dispatches: make([]time.Time, MaxTasksPerDay)}
		for i := range st.Dispatches {
			st.Dispatches[i] = now.Add(-time.Duration(i) * time.Minute)
		}
		if ok, reason := AllowDispatch(st, Signal{Key: "ci-state"}, 0, now); ok {
			t.Fatal("allowed past the daily cap")
		} else if !strings.Contains(reason, "daily cap") {
			t.Fatalf("reason = %q, want the daily cap", reason)
		}
		// A dispatch that aged out of the window frees a slot.
		st.Dispatches[0] = now.Add(-25 * time.Hour)
		if ok, reason := AllowDispatch(st, Signal{Key: "ci-state"}, 0, now); !ok {
			t.Fatalf("refused with a freed slot: %s", reason)
		}
	})
}

func TestRecordDispatchPrunesAndCounts(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	var st DispatchState
	sig := Signal{Key: ClassHealth}
	RecordDispatch(&st, sig, now.Add(-25*time.Hour))
	RecordDispatch(&st, sig, now.Add(-time.Hour))
	if got := DispatchesInWindow(st.Dispatches, now); got != 1 {
		t.Fatalf("in-window dispatches = %d, want 1 (the 25h-old one is pruned on record)", got)
	}
	if len(st.Dispatches) != 1 {
		t.Fatalf("state kept %d dispatches, want the pruned 1", len(st.Dispatches))
	}
	if st.SignalAt[ClassHealth] != now.Add(-time.Hour) {
		t.Fatalf("SignalAt = %v, want the latest dispatch", st.SignalAt[ClassHealth])
	}
}
