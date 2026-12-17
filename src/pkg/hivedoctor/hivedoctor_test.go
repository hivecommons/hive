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

func TestRecordDispatchNilStateIsANoOp(t *testing.T) {
	RecordDispatch(nil, Signal{Key: ClassHealth}, time.Now())
}

func TestDispatchesInWindowSkipsZeroAndCountsFuture(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	dispatches := []time.Time{
		time.Time{},               // zero: never counted
		now.Add(-time.Hour),       // in window
		now.Add(-25 * time.Hour),  // aged out
		now.Add(10 * time.Minute), // future: counts, failing closed on skew
	}
	if got := DispatchesInWindow(dispatches, now); got != 2 {
		t.Fatalf("in-window dispatches = %d, want 2 (skip zero, count future, drop aged)", got)
	}
}

func TestSnapshotSummariesCoverEveryShape(t *testing.T) {
	t.Run("health degraded without failing checks", func(t *testing.T) {
		snap := healthySnapshot()
		snap.HealthOK = false
		snap.HealthFailing = nil
		if got := snap.healthSummary(); got != "degraded" {
			t.Fatalf("healthSummary = %q, want %q", got, "degraded")
		}
	})
	t.Run("provider quota detail while not exhausted", func(t *testing.T) {
		snap := healthySnapshot()
		snap.ProviderQuota = "claude: 80% of daily spend"
		if got := snap.providerSummary(); got != "claude: 80% of daily spend" {
			t.Fatalf("providerSummary = %q, want the detail passed through", got)
		}
	})
	t.Run("provider quota exhausted without detail", func(t *testing.T) {
		snap := healthySnapshot()
		snap.ProviderQuotaExhausted = true
		if got := snap.providerSummary(); got != "exhausted" {
			t.Fatalf("providerSummary = %q, want %q", got, "exhausted")
		}
	})
	t.Run("queue depth empty", func(t *testing.T) {
		snap := healthySnapshot()
		snap.LaneQueueDepths = nil
		if got := snap.queueSummary(); got != "empty" {
			t.Fatalf("queueSummary = %q, want %q", got, "empty")
		}
	})
	t.Run("ci state settled but last failure retained", func(t *testing.T) {
		snap := healthySnapshot()
		snap.LastCIFailure = "org/repo#9 check lint"
		if got := snap.ciSummary(); got != "org/repo#9 check lint" {
			t.Fatalf("ciSummary = %q, want the last failure passed through", got)
		}
	})
	t.Run("ci failures without a last failure", func(t *testing.T) {
		snap := healthySnapshot()
		snap.CIFailures = 2
		if got := snap.ciSummary(); got != "2 recent failure signal(s)" {
			t.Fatalf("ciSummary = %q, want the count without a last", got)
		}
	})
}

func TestSnapshotTableSkipsEmptyValues(t *testing.T) {
	snap := Snapshot{HiveID: "hive-1", HealthOK: true}
	rows := snap.Table()
	byField := map[string]string{}
	for _, r := range rows {
		byField[r.Field] = r.Value
	}
	if _, ok := byField["Version"]; ok {
		t.Fatal("table kept the empty Version row, want it skipped")
	}
	if _, ok := byField["Commit"]; ok {
		t.Fatal("table kept the empty Commit row, want it skipped")
	}
	if byField["Health"] != "ok" || byField["Relay state"] != "0 online" {
		t.Fatalf("table dropped a non-empty row: %+v", byField)
	}
}

func TestDeriveSignalsDefaultsWhenDetailIsMissing(t *testing.T) {
	t.Run("health without failing checks names the checks run", func(t *testing.T) {
		snap := healthySnapshot()
		snap.HealthOK = false
		got := DeriveSignals(snap)
		if len(got) != 1 || got[0].Checked != "deep health checks" {
			t.Fatalf("signals = %+v, want one health signal checked against the deep checks", got)
		}
	})
	t.Run("provider quota exhausted without detail", func(t *testing.T) {
		snap := healthySnapshot()
		snap.ProviderQuotaExhausted = true
		got := DeriveSignals(snap)
		if len(got) != 1 || got[0].Checked != "providers report quota exhaustion" {
			t.Fatalf("signals = %+v, want the provider default detail", got)
		}
	})
	t.Run("github unreachable without detail", func(t *testing.T) {
		snap := healthySnapshot()
		snap.GitHubUnreachable = true
		got := DeriveSignals(snap)
		if len(got) != 1 || got[0].Checked != "consecutive governor ticks could not reach GitHub" {
			t.Fatalf("signals = %+v, want the reachability default detail", got)
		}
	})
	t.Run("ci failures without a last failure", func(t *testing.T) {
		snap := healthySnapshot()
		snap.CIFailures = 4
		got := DeriveSignals(snap)
		if len(got) != 1 || got[0].Checked != "4 CI failure signal(s) retained" {
			t.Fatalf("signals = %+v, want the CI count without a last", got)
		}
	})
}

func TestAllowDispatchGapReasonIsHumanReadableAtEveryScale(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	sig := Signal{Key: ClassHealth}
	cases := []struct {
		name string
		ago  time.Duration
		want string
	}{
		{"seconds", 45 * time.Second, " 45s ago"},
		{"minutes", 30 * time.Minute, " 30m ago"},
		{"hours", 90 * time.Minute, " 1h30m ago"},
		{"just inside the gap", SignalRedispatchGap - time.Minute, " 11h59m ago"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := DispatchState{SignalAt: map[string]time.Time{ClassHealth: now.Add(-tc.ago)}}
			ok, reason := AllowDispatch(st, sig, 0, now)
			if ok {
				t.Fatal("allowed inside the signal gap")
			}
			if !strings.Contains(reason, tc.want) {
				t.Fatalf("reason = %q, want it to carry %q", reason, tc.want)
			}
		})
	}
}
