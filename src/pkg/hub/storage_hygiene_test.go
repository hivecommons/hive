package hub

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

const gib = int64(1) << 30

func staleSlot(id string, created time.Time) *SaaSHive {
	return &SaaSHive{
		ID:        id,
		Owner:     hubAdminUsername,
		Org:       placeholderOrgPrefix + "c1",
		Status:    statusAvailable,
		ClusterID: "c1",
		CreatedAt: created.UTC().Format(time.RFC3339),
	}
}

func TestDataVolumeAlerts(t *testing.T) {
	if got := dataVolumeAlerts(false, nil); got != nil {
		t.Fatalf("nil report raised %v", got)
	}
	full := &spoke.DataVolumeReport{Bytes: 45 * gib, CapacityBytes: 50 * gib, Percent: 90, GuardPercent: 80, GuardTripped: true}
	got := dataVolumeAlerts(false, full)
	if len(got) != 1 || got[0].Type != AlertTypeDataVolumeFull || got[0].Severity != AlertSeverityWarning {
		t.Fatalf("guard tripped: got %+v", got)
	}
	if !strings.Contains(got[0].Reason, "90%") {
		t.Fatalf("reason lacks the fill level: %q", got[0].Reason)
	}

	byFiles := &spoke.DataVolumeReport{Files: 200000, GuardFiles: 150000, GuardPercent: 80, GuardTripped: true, GuardReason: "files"}
	got = dataVolumeAlerts(false, byFiles)
	if len(got) != 1 || !strings.Contains(got[0].Reason, "200000 files") || !strings.Contains(got[0].Reason, "150000-file guard") {
		t.Fatalf("file guard reason: got %+v", got)
	}
	// An older spoke sends no relabel_applies and keeps the relabel wording.
	if !strings.Contains(got[0].Reason, "pod starts relabel every file") {
		t.Fatalf("older spoke wording: got %q", got[0].Reason)
	}
	for _, tc := range []struct {
		applies      bool
		want, reject string
	}{
		{true, "pod starts relabel every file", "backups and scans"},
		{false, "a large tree slows backups and scans", "relabel"},
	} {
		report := *byFiles
		report.RelabelApplies = &tc.applies
		alerts := dataVolumeAlerts(false, &report)
		if len(alerts) != 1 || !strings.Contains(alerts[0].Reason, tc.want) || strings.Contains(alerts[0].Reason, tc.reject) {
			t.Fatalf("relabel_applies=%v: got %+v", tc.applies, alerts)
		}
	}
	byFiles.GuardStuck = true
	byFiles.GuardTopDirs = []spoke.DataVolumeTopDir{
		{Path: "/data/cache", Files: 120000, Rule: "caches", Partial: true},
		{Path: "/data/repos", Files: 40000, Rule: "repos"},
	}
	got = dataVolumeAlerts(false, byFiles)
	if len(got) != 1 || !strings.Contains(got[0].Reason, "stuck") ||
		!strings.Contains(got[0].Reason, "/data/cache: 120000 files (rule: caches, partial count)") ||
		!strings.Contains(got[0].Reason, "/data/repos: 40000 files (rule: repos)") {
		t.Fatalf("stuck guard reason: got %+v", got)
	}
	byFiles.GuardStuck = false
	got = dataVolumeAlerts(false, byFiles)
	if len(got) != 1 || strings.Contains(got[0].Reason, "stuck") || strings.Contains(got[0].Reason, "/data/cache") {
		t.Fatalf("unstuck guard reason: got %+v", got)
	}

	big := &spoke.DataVolumeReport{Bytes: 10 * gib}
	if got := dataVolumeAlerts(false, big); len(got) != 0 {
		t.Fatalf("a claimed hive is never reported as a stale slot: %+v", got)
	}
	got = dataVolumeAlerts(true, big)
	if len(got) != 1 || got[0].Type != AlertTypeSlotDataStale {
		t.Fatalf("stale slot: got %+v", got)
	}
	small := &spoke.DataVolumeReport{Bytes: gib / 2}
	if got := dataVolumeAlerts(true, small); len(got) != 0 {
		t.Fatalf("a slot under the threshold is clean: %+v", got)
	}
}

func TestSlotDataStaleBytesEnv(t *testing.T) {
	t.Setenv(slotDataStaleBytesEnv, "1024")
	if got := slotDataStaleBytes(); got != 1024 {
		t.Fatalf("threshold = %d, want 1024", got)
	}
	t.Setenv(slotDataStaleBytesEnv, "junk")
	if got := slotDataStaleBytes(); got != defaultSlotDataStaleBytes {
		t.Fatalf("invalid env must fall back to the default, got %d", got)
	}
}

func TestClassifySlotStorage(t *testing.T) {
	t.Setenv(hubAdminsEnv, "") // the default admin owns the slots
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-48 * time.Hour)
	threshold := 2 * gib
	minIdle := 24 * time.Hour
	maxAge := 6 * time.Hour
	fresh := now.Add(-time.Minute).Format(time.RFC3339)
	big := &spoke.DataVolumeReport{Bytes: 5 * gib, MeasuredAt: fresh}

	if v := classifySlotStorage(staleSlot("s1", old), big, now, threshold, minIdle, maxAge); v != slotReset {
		t.Fatalf("idle stale slot: verdict %d, want reset", v)
	}
	if v := classifySlotStorage(staleSlot("s2", now.Add(-time.Hour)), big, now, threshold, minIdle, maxAge); v != slotStale {
		t.Fatalf("recently created slot: verdict %d, want stale (report only)", v)
	}
	if v := classifySlotStorage(staleSlot("s3", old), &spoke.DataVolumeReport{Bytes: gib, MeasuredAt: fresh}, now, threshold, minIdle, maxAge); v != slotKeep {
		t.Fatalf("slot under threshold: verdict %d, want keep", v)
	}
	if v := classifySlotStorage(staleSlot("s4", old), nil, now, threshold, minIdle, maxAge); v != slotKeep {
		t.Fatalf("unknown size: verdict %d, want keep", v)
	}

	// Customer hives are never reset, whatever their size.
	customer := staleSlot("c1", old)
	customer.Status = statusAssigned
	customer.Owner = "github:someone"
	customer.Org = "acme"
	if v := classifySlotStorage(customer, big, now, threshold, minIdle, maxAge); v != slotKeep {
		t.Fatalf("customer hive: verdict %d, want keep", v)
	}
	legacy := staleSlot("c2", old)
	legacy.Status = ""
	if v := classifySlotStorage(legacy, big, now, threshold, minIdle, maxAge); v != slotKeep {
		t.Fatalf("legacy (empty status) hive: verdict %d, want keep", v)
	}
	notAdmin := staleSlot("c3", old)
	notAdmin.Owner = "github:someone"
	if v := classifySlotStorage(notAdmin, big, now, threshold, minIdle, maxAge); v != slotKeep {
		t.Fatalf("available but not admin-owned: verdict %d, want keep", v)
	}
	vanity := staleSlot("c4", old)
	vanity.VanityURL = "https://acme.example"
	if v := classifySlotStorage(vanity, big, now, threshold, minIdle, maxAge); v != slotKeep {
		t.Fatalf("slot with a vanity URL: verdict %d, want keep", v)
	}

	// A recent assignment (a slot recycled back to the pool) restarts the
	// idle clock.
	reset := staleSlot("s5", old)
	reset.AssignedAt = now.Add(-time.Hour).Format(time.RFC3339)
	if v := classifySlotStorage(reset, big, now, threshold, minIdle, maxAge); v != slotStale {
		t.Fatalf("recently recycled slot: verdict %d, want stale", v)
	}
	// A stale or missing measurement is never acted on.
	oldMeasure := &spoke.DataVolumeReport{Bytes: 5 * gib, MeasuredAt: now.Add(-7 * time.Hour).Format(time.RFC3339)}
	if v := classifySlotStorage(staleSlot("s7", old), oldMeasure, now, threshold, minIdle, maxAge); v != slotKeep {
		t.Fatalf("stale measurement: verdict %d, want keep", v)
	}
	if v := classifySlotStorage(staleSlot("s8", old), &spoke.DataVolumeReport{Bytes: 5 * gib}, now, threshold, minIdle, maxAge); v != slotKeep {
		t.Fatalf("unstamped measurement: verdict %d, want keep", v)
	}
	// A slot left "resetting" by an interrupted pass is resumed.
	resuming := staleSlot("s9", old)
	resuming.Status = slotStatusResetting
	if v := classifySlotStorage(resuming, nil, now, threshold, minIdle, maxAge); v != slotReset {
		t.Fatalf("interrupted reset: verdict %d, want reset", v)
	}

	// No parseable timestamps: never reset on missing data.
	noTime := staleSlot("s6", old)
	noTime.CreatedAt = ""
	if v := classifySlotStorage(noTime, big, now, threshold, minIdle, maxAge); v != slotStale {
		t.Fatalf("slot without timestamps: verdict %d, want stale", v)
	}
}

// fakeKubectlLog installs a kubectl that logs every call and answers the PVC
// volumeName read with pvName.
// fakeKubectlLog installs a kubectl that logs every call, answers the PVC
// volumeName read with pvName and the PV claimRef read with claimRef.
func fakeKubectlLog(t *testing.T, pvName, claimRef string) string {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "calls.log")
	writeFakeKubectl(t, "#!/bin/sh\necho \"$*\" >> "+logPath+"\ncase \"$*\" in\n"+
		"  *\"get pvc\"*) printf '"+pvName+"';;\n"+
		"  *\"get pv \"*) printf '"+claimRef+"';;\n"+
		"esac\nexit 0\n")
	return logPath
}

func readCalls(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestReleaseDynamicPVCFlipsReclaimPolicyBeforeDelete(t *testing.T) {
	logPath := fakeKubectlLog(t, "pvc-0123", "hive-hosted-x/hive-data")
	cluster := &ClusterConfig{ID: "c1", InCluster: true, StorageType: storageTypeDynamic}
	releaseDynamicPVC(cluster, "hive-hosted-x", slog.Default())

	calls := readCalls(t, logPath)
	idx := func(sub string) int {
		for i, c := range calls {
			if strings.Contains(c, sub) {
				return i
			}
		}
		return -1
	}
	patch := idx("patch pv pvc-0123")
	del := idx("delete pvc hive-data -n hive-hosted-x")
	if patch < 0 || del < 0 || patch > del {
		t.Fatalf("want PV patch before PVC delete, calls: %v", calls)
	}
	if !strings.Contains(calls[patch], `"persistentVolumeReclaimPolicy":"Delete"`) {
		t.Fatalf("patch does not set reclaim policy Delete: %q", calls[patch])
	}
}

func TestReleaseDynamicPVCWithoutBoundPVOnlyDeletesClaim(t *testing.T) {
	logPath := fakeKubectlLog(t, "", "")
	releaseDynamicPVC(&ClusterConfig{ID: "c1", InCluster: true}, "hive-hosted-y", slog.Default())
	for _, c := range readCalls(t, logPath) {
		if strings.Contains(c, "patch pv") {
			t.Fatalf("patched a PV when none was bound: %q", c)
		}
	}
}

func TestReleaseDynamicPVCLeavesForeignPVPolicy(t *testing.T) {
	logPath := fakeKubectlLog(t, "pvc-shared", "other-ns/other-claim")
	releaseDynamicPVC(&ClusterConfig{ID: "c1", InCluster: true}, "hive-hosted-z", slog.Default())
	calls := readCalls(t, logPath)
	for _, c := range calls {
		if strings.Contains(c, "patch pv") {
			t.Fatalf("patched a PV bound to another claim: %q", c)
		}
	}
	if !strings.Contains(strings.Join(calls, "\n"), "delete pvc hive-data -n hive-hosted-z") {
		t.Fatalf("claim not deleted: %v", calls)
	}
}

// fastSlotReset removes the settle wait so the background teardown runs at
// once; callers wait on provisionWG before asserting.
func fastSlotReset(t *testing.T) {
	t.Helper()
	old := slotResetSettle
	slotResetSettle = 0
	t.Cleanup(func() { slotResetSettle = old })
}

func TestReconcileSlotStorageResetsOnlyIdleStaleSlots(t *testing.T) {
	t.Setenv(hubAdminsEnv, "") // the default admin owns the slots
	srv, _ := helperDeleteHiveEnv(t)
	logPath := fakeKubectlLog(t, "pvc-slot", "")
	if srv.clusters == nil {
		srv.clusters = map[string]ClusterConfig{}
	}
	srv.clusters["c1"] = ClusterConfig{ID: "c1", InCluster: true, StorageType: storageTypeDynamic}
	t.Setenv(slotResetsPerRunEnv, "5")

	now := time.Now().UTC()
	old := now.Add(-72 * time.Hour)
	slot := staleSlot("hosted-available-c1-old", old)
	fresh := staleSlot("hosted-available-c1-new", now.Add(-time.Hour))
	clean := staleSlot("hosted-available-c1-clean", old)
	customer := staleSlot("hosted-acme-api", old)
	customer.Status = statusAssigned
	customer.Owner = "github:someone"
	customer.Org = "acme"
	customer.ClaimDelivered = true
	for _, h := range []*SaaSHive{slot, fresh, clean, customer} {
		if err := saveSaaSHive(h); err != nil {
			t.Fatal(err)
		}
	}
	stamp := now.Format(time.RFC3339)
	big := &spoke.DataVolumeReport{Bytes: 10 * gib, MeasuredAt: stamp}
	srv.mu.Lock()
	srv.registry.Hives = []RegistryEntry{
		{ID: slot.ID, DataVolume: big},
		{ID: fresh.ID, DataVolume: big},
		{ID: clean.ID, DataVolume: &spoke.DataVolumeReport{Bytes: gib / 4, MeasuredAt: stamp}},
		{ID: customer.ID, DataVolume: big},
	}
	srv.mu.Unlock()

	fastSlotReset(t)
	srv.reconcileSlotStorage(now)
	provisionWG.Wait()

	if loadSaaSHive(slot.ID) != nil {
		t.Fatal("idle stale slot was not reset")
	}
	for _, id := range []string{fresh.ID, clean.ID, customer.ID} {
		if loadSaaSHive(id) == nil {
			t.Fatalf("%s was reset but must be kept", id)
		}
	}
	calls := strings.Join(readCalls(t, logPath), "\n")
	if !strings.Contains(calls, "delete namespace hive-hosted-"+slot.ID) {
		t.Fatalf("slot namespace not deleted; calls:\n%s", calls)
	}
	if strings.Contains(calls, customer.ID) || strings.Contains(calls, fresh.ID) {
		t.Fatalf("kubectl touched a hive it must keep; calls:\n%s", calls)
	}
}

func TestReconcileSlotStorageResetDisabledReportsOnly(t *testing.T) {
	t.Setenv(hubAdminsEnv, "") // the default admin owns the slots
	srv, _ := helperDeleteHiveEnv(t)
	logPath := fakeKubectlLog(t, "pvc-slot", "")
	if srv.clusters == nil {
		srv.clusters = map[string]ClusterConfig{}
	}
	srv.clusters["c1"] = ClusterConfig{ID: "c1", InCluster: true, StorageType: storageTypeDynamic}
	t.Setenv(slotStorageResetEnabledEnv, "false")

	slot := staleSlot("hosted-available-c1-off", time.Now().Add(-72*time.Hour))
	if err := saveSaaSHive(slot); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.registry.Hives = []RegistryEntry{{ID: slot.ID, DataVolume: &spoke.DataVolumeReport{Bytes: 10 * gib, MeasuredAt: time.Now().UTC().Format(time.RFC3339)}}}
	srv.mu.Unlock()

	srv.reconcileSlotStorage(time.Now())
	provisionWG.Wait()

	if loadSaaSHive(slot.ID) == nil {
		t.Fatal("slot reset although the reset is disabled")
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatalf("kubectl was called with the reset disabled: %v", readCalls(t, logPath))
	}
}

func TestResetStaleSlotBacksOffWhenClaimedDuringSettle(t *testing.T) {
	t.Setenv(hubAdminsEnv, "")
	srv, _ := helperDeleteHiveEnv(t)
	logPath := fakeKubectlLog(t, "pvc-slot", "")
	cluster := &ClusterConfig{ID: "c1", InCluster: true, StorageType: storageTypeDynamic}
	slot := staleSlot("hosted-available-c1-race", time.Now().Add(-72*time.Hour))
	if err := saveSaaSHive(slot); err != nil {
		t.Fatal(err)
	}
	old := slotResetSettle
	slotResetSettle = 200 * time.Millisecond
	t.Cleanup(func() { slotResetSettle = old })

	if !srv.resetStaleSlot(slot.ID, cluster) {
		t.Fatal("reset not started")
	}
	if got := loadSaaSHive(slot.ID); got == nil || got.Status != slotStatusResetting {
		t.Fatalf("slot not marked resetting: %+v", got)
	}
	// A claim that loaded the slot before the mark saves over it.
	claimed := staleSlot(slot.ID, time.Now())
	claimed.Status = statusAssigned
	claimed.Owner = "github:someone"
	claimed.Org = "acme"
	if err := saveSaaSHive(claimed); err != nil {
		t.Fatal(err)
	}
	provisionWG.Wait()

	if got := loadSaaSHive(slot.ID); got == nil || got.Status != statusAssigned {
		t.Fatalf("claimed hive was torn down: %+v", got)
	}
	// A rollout watcher leaked by an earlier self-upgrade test probes the hub
	// deployment through whatever kubectl is on PATH; that is not a slot call.
	if _, err := os.Stat(logPath); err == nil {
		for _, c := range readCalls(t, logPath) {
			if !strings.Contains(c, "deployment/"+hubDeploymentName) {
				t.Fatalf("kubectl touched a claimed hive: %v", c)
			}
		}
	}
}
