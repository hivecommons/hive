package hub

import (
	"fmt"
	"log/slog"
	"testing"
	"time"
)

// TestAutoUpgradeStaggerOffsetDeterministic pins #20919's core property: a
// hive's offset is a pure function of its id, so its start time is the same on
// every poll and across hub restarts, and it always lands inside the spread.
func TestAutoUpgradeStaggerOffsetDeterministic(t *testing.T) {
	spread := 120 * time.Minute
	distinct := make(map[time.Duration]bool)
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("hive-%d", i)
		first := autoUpgradeStaggerOffset(id, spread)
		for j := 0; j < 5; j++ {
			if got := autoUpgradeStaggerOffset(id, spread); got != first {
				t.Fatalf("offset for %q changed between calls: %v then %v", id, first, got)
			}
		}
		if first < 0 || first >= spread {
			t.Fatalf("offset for %q = %v, want within [0, %v)", id, first, spread)
		}
		distinct[first] = true
	}
	if len(distinct) < 25 {
		t.Fatalf("50 hives landed on only %d distinct offsets; the spread is not spreading", len(distinct))
	}
	if got := autoUpgradeStaggerOffset("hive-1", 0); got != 0 {
		t.Fatalf("zero spread offset = %v, want 0", got)
	}
}

// staggeredHiveID returns an id whose offset is at least a minute, so the
// "before its slot" assertions are meaningful.
func staggeredHiveID(t *testing.T, spread time.Duration) (string, time.Duration) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		id := fmt.Sprintf("stagger-%d", i)
		if off := autoUpgradeStaggerOffset(id, spread); off >= time.Minute {
			return id, off
		}
	}
	t.Fatal("no hive id with a non-trivial offset")
	return "", 0
}

func TestAutoUpgradeStaggerRemaining(t *testing.T) {
	spread := 120 * time.Minute
	id, off := staggeredHiveID(t, spread)
	// 2026-07-14 is a Tuesday (the weekly window's opening day).
	open := mustET(t, 2026, time.July, 14, autoUpgradeDailyHour, 0)

	t.Run("daily waits for its slot at window open", func(t *testing.T) {
		if got := autoUpgradeStaggerRemaining(id, AutoUpgradeModeDaily, open, spread); got != off {
			t.Fatalf("remaining at window open = %v, want the hive's offset %v", got, off)
		}
	})
	t.Run("daily fires at its slot", func(t *testing.T) {
		if got := autoUpgradeStaggerRemaining(id, AutoUpgradeModeDaily, open.Add(off), spread); got != 0 {
			t.Fatalf("remaining at slot = %v, want 0", got)
		}
	})
	t.Run("missed daily window still fires later the same day", func(t *testing.T) {
		late := mustET(t, 2026, time.July, 14, 21, 30)
		if got := autoUpgradeStaggerRemaining(id, AutoUpgradeModeDaily, late, spread); got != 0 {
			t.Fatalf("remaining at 21:30 = %v, want 0", got)
		}
		d := shouldAutoUpgradeNow(AutoUpgradeModeDaily, "2026-07-13", late)
		if !d.Allowed || d.FireDate != "2026-07-14" {
			t.Fatalf("missed-window decision = %+v, want allowed for 2026-07-14", d)
		}
	})
	t.Run("weekly waits for its slot on the opening day", func(t *testing.T) {
		if got := autoUpgradeStaggerRemaining(id, AutoUpgradeModeWeekly, open, spread); got != off {
			t.Fatalf("weekly remaining at window open = %v, want %v", got, off)
		}
	})
	t.Run("missed weekly window fires any time later in the week", func(t *testing.T) {
		wed := mustET(t, 2026, time.July, 15, 8, 0)
		if got := autoUpgradeStaggerRemaining(id, AutoUpgradeModeWeekly, wed, spread); got != 0 {
			t.Fatalf("weekly remaining on Wednesday morning = %v, want 0", got)
		}
		if d := shouldAutoUpgradeNow(AutoUpgradeModeWeekly, "", wed); !d.Allowed {
			t.Fatalf("missed weekly window decision = %+v, want allowed", d)
		}
	})
	t.Run("instant is never staggered", func(t *testing.T) {
		if got := autoUpgradeStaggerRemaining(id, AutoUpgradeModeInstant, open, spread); got != 0 {
			t.Fatalf("instant remaining = %v, want 0", got)
		}
	})
}

func TestUpgradeSpreadKnob(t *testing.T) {
	t.Setenv("HIVE_UPGRADE_SPREAD_MINUTES", "")
	if got := upgradeSpread(); got != defaultUpgradeSpreadMinutes*time.Minute {
		t.Fatalf("default spread = %v, want %v", got, defaultUpgradeSpreadMinutes*time.Minute)
	}
	t.Setenv("HIVE_UPGRADE_SPREAD_MINUTES", "30")
	if got := upgradeSpread(); got != 30*time.Minute {
		t.Fatalf("env spread = %v, want 30m", got)
	}
	// An over-wide spread is clamped so the slot never leaves the window's
	// calendar day, which would break the once-per-day fire-date key.
	t.Setenv("HIVE_UPGRADE_SPREAD_MINUTES", "10000")
	if got := upgradeSpread(); got != maxUpgradeSpread {
		t.Fatalf("clamped spread = %v, want %v", got, maxUpgradeSpread)
	}
	open := mustET(t, 2026, time.July, 14, autoUpgradeDailyHour, 0)
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("clamp-%d", i)
		slot := open.Add(autoUpgradeStaggerOffset(id, maxUpgradeSpread))
		if slot.Day() != open.Day() {
			t.Fatalf("slot for %q is %v, off the window's day", id, slot)
		}
	}
}

func TestDefaultUpgradeWaveSizeIsSmall(t *testing.T) {
	if defaultUpgradeWaveSize < 1 || defaultUpgradeWaveSize > 5 {
		t.Fatalf("defaultUpgradeWaveSize = %d, want a small cap (1..5)", defaultUpgradeWaveSize)
	}
}

func staggerTestServer(t *testing.T, clusterID string) *HubServer {
	t.Helper()
	disableUpgradeDebounceForTest(t)
	cleanup := helperSetupTempDirs(t)
	t.Cleanup(cleanup)
	resetCommitOrderState(t)
	stubCommitCompare(func(base, head string, logger *slog.Logger) (string, error) {
		return "behind", nil
	})
	setLatestSHAForBranchForTest(t, "v4", "newsha123")
	return &HubServer{
		logger:           slog.Default(),
		hubSecret:        testHubSecret,
		heartbeatUpgrade: make(map[string]string),
		clusters:         map[string]ClusterConfig{clusterID: {ID: clusterID, InCluster: true}},
	}
}

// TestTriggerAutoUpgradesPlaceholdersLast: with a wave that cannot fit every
// behind hive, claimed hives board first and available placeholders wait,
// even when the placeholders come first in the store's order.
func TestTriggerAutoUpgradesPlaceholdersLast(t *testing.T) {
	t.Setenv("HIVE_UPGRADE_WAVE_SIZE", "2")
	s := staggerTestServer(t, "ph-c1")
	beat := time.Now().UTC().Format(time.RFC3339)
	hives := []SaaSHive{
		{ID: "a-placeholder-1", Status: statusAvailable},
		{ID: "a-placeholder-2", Status: statusAvailable},
		{ID: "z-claimed-1", Status: "running"},
		{ID: "z-claimed-2", Status: "running"},
	}
	for i := range hives {
		h := hives[i]
		h.Owner = "alice"
		h.AutoUpgrade = true
		h.AutoUpgradeMode = AutoUpgradeModeInstant
		h.ClusterID = "ph-c1"
		saveSaaSHive(&h)
		s.registry.Hives = append(s.registry.Hives, RegistryEntry{
			ID: h.ID, GitBranch: "v4", GitHash: "oldsha", LastHeartbeat: beat,
		})
	}

	s.triggerAutoUpgrades()

	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.heartbeatUpgrade) != 2 {
		t.Fatalf("armed %d upgrades, want wave size 2", len(s.heartbeatUpgrade))
	}
	for _, id := range []string{"z-claimed-1", "z-claimed-2"} {
		if s.heartbeatUpgrade[id] == "" {
			t.Errorf("claimed hive %s was not armed; placeholders must board last", id)
		}
	}
	for _, id := range []string{"a-placeholder-1", "a-placeholder-2"} {
		if s.heartbeatUpgrade[id] != "" {
			t.Errorf("placeholder %s took a wave slot ahead of a claimed hive", id)
		}
	}
}

// TestTriggerAutoUpgradesCapCountsSpokeReportedRollouts: a spoke that reports
// it is mid-rollout is still pulling the image, so it holds a cap slot even
// once the hub latch has cleared.
func TestTriggerAutoUpgradesCapCountsSpokeReportedRollouts(t *testing.T) {
	t.Setenv("HIVE_UPGRADE_WAVE_SIZE", "2")
	s := staggerTestServer(t, "cap-c1")
	beat := time.Now().UTC().Format(time.RFC3339)
	// Already at latest, so it is not itself armed, but its rollout is live.
	saveSaaSHive(&SaaSHive{ID: "cap-rolling", Owner: "alice", AutoUpgrade: true, AutoUpgradeMode: AutoUpgradeModeInstant, Status: "running", ClusterID: "cap-c1"})
	s.registry.Hives = append(s.registry.Hives, RegistryEntry{
		ID: "cap-rolling", GitBranch: "v4", GitHash: "newsha123", LastHeartbeat: beat, SpokeReportedUpgrading: true,
	})
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("cap-h%d", i)
		saveSaaSHive(&SaaSHive{ID: id, Owner: "alice", AutoUpgrade: true, AutoUpgradeMode: AutoUpgradeModeInstant, Status: "running", ClusterID: "cap-c1"})
		s.registry.Hives = append(s.registry.Hives, RegistryEntry{
			ID: id, GitBranch: "v4", GitHash: "oldsha", LastHeartbeat: beat,
		})
	}

	s.triggerAutoUpgrades()

	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.heartbeatUpgrade) != 1 {
		t.Fatalf("armed %d upgrades with one rollout already live and a cap of 2, want 1", len(s.heartbeatUpgrade))
	}
}
