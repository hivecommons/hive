package hub

// Hub-side storage hygiene for hosted hives (hivecommons/hive#20927).
//
// Three pieces, all on the existing deprovision and pool paths:
//
//   - releaseDynamicPVC frees a hive's CephFS volume on deprovision. The
//     namespace delete cascades the PVC, but a PV with reclaimPolicy Retain
//     then keeps the subvolume (and its bytes) on the Ceph pool forever.
//     Flipping the PV to Delete first makes the CSI driver remove it.
//   - dataVolumeAlerts turns the spoke's DataVolume report into fleet alerts:
//     a hive over its size guard, and an unclaimed slot holding stale data.
//   - reconcileSlotStorageIfDue resets unclaimed slots that hold stale data:
//     it deprovisions the slot (deleting its PVC with it) and lets the pool
//     replenisher seed a fresh one. Claimed (customer) hives are never
//     touched.

import (
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// Storage-hygiene knobs. Each has an env override on the hub.
const (
	// slotDataStaleBytesEnv / defaultSlotDataStaleBytes: an unclaimed slot
	// whose /data holds more than this is reported and reset. A fresh slot
	// holds well under it.
	slotDataStaleBytesEnv           = "HIVE_HUB_SLOT_DATA_STALE_BYTES"
	defaultSlotDataStaleBytes int64 = 2 << 30 // 2 GiB

	// slotDataMaxAgeEnv / defaultSlotDataMaxAge: a slot is only judged on a
	// size measured this recently. The hub carries the last report forward
	// across beats that omit it, so an old number must not drive a reset.
	slotDataMaxAgeEnv     = "HIVE_HUB_SLOT_DATA_MAX_AGE"
	defaultSlotDataMaxAge = 6 * time.Hour

	// slotStatusResetting marks a slot the storage lane is resetting. The
	// claim paths only pick statusAvailable, so a slot in this state cannot
	// be claimed, and a pass that finds one left by a hub restart resumes it.
	slotStatusResetting = "resetting"

	// slotStorageResetEnabledEnv turns the automatic slot reset off ("false").
	// The report (alert) stays on either way.
	slotStorageResetEnabledEnv = "HIVE_HUB_SLOT_STORAGE_RESET_ENABLED"

	// slotResetMinIdleEnv / defaultSlotResetMinIdle: a slot is reset only
	// after it has sat unclaimed this long since it was created or last
	// assigned.
	slotResetMinIdleEnv     = "HIVE_HUB_SLOT_RESET_MIN_IDLE"
	defaultSlotResetMinIdle = 24 * time.Hour

	// slotStorageIntervalEnv / defaultSlotStorageInterval: how often the
	// lane runs.
	slotStorageIntervalEnv     = "HIVE_HUB_SLOT_STORAGE_INTERVAL"
	defaultSlotStorageInterval = time.Hour
	minSlotStorageInterval     = time.Minute

	// slotResetsPerRunEnv / defaultSlotResetsPerRun caps resets per cluster
	// per pass, so the replenisher refills gradually instead of a burst of
	// provisions landing on one cluster.
	slotResetsPerRunEnv     = "HIVE_HUB_SLOT_RESETS_PER_RUN"
	defaultSlotResetsPerRun = 1
	maxSlotResetsPerRun     = 10

	// hostedDataPVCName is the PVC every hosted hive mounts at /data (see
	// k8sManifestTemplate).
	hostedDataPVCName = "hive-data"
)

// slotDataStaleBytes is the configured stale-slot threshold.
func slotDataStaleBytes() int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(os.Getenv(slotDataStaleBytesEnv)), 10, 64)
	if err != nil || n < 1 {
		return defaultSlotDataStaleBytes
	}
	return n
}

// slotStorageResetEnabled reports whether stale slots are reset automatically.
func slotStorageResetEnabled() bool {
	v, ok := parseEnvBool(slotStorageResetEnabledEnv)
	return !ok || v
}

func parseEnvBool(name string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

// dataVolumeAlert is one alert dataVolumeAlerts wants raised.
type dataVolumeAlert struct {
	Type, Severity, Reason string
}

// dataVolumeAlerts maps a spoke's DataVolume report to fleet alerts. A nil
// report (older spoke, or not measured yet) raises nothing.
func dataVolumeAlerts(isPlaceholder bool, dv *spoke.DataVolumeReport) []dataVolumeAlert {
	if dv == nil {
		return nil
	}
	var out []dataVolumeAlert
	if dv.GuardTripped {
		reason := fmt.Sprintf("/data is %.0f%% full (%s of %s, %d files), over its %d%% size guard; the janitor's last run freed %s",
			dv.Percent, humanBytes(dv.Bytes), humanBytes(dv.CapacityBytes), dv.Files, dv.GuardPercent, humanBytes(dv.LastRunFreedBytes))
		if dv.GuardReason == "files" {
			// An older spoke does not say, so it keeps the relabel wording.
			impact := "pod starts relabel every file"
			if dv.RelabelApplies != nil && !*dv.RelabelApplies {
				impact = "a large tree slows backups and scans"
			}
			reason = fmt.Sprintf("/data holds %d files, over its %d-file guard (%s); the janitor's last run freed %d files",
				dv.Files, dv.GuardFiles, impact, dv.LastRunFreedFiles)
		}
		if dv.GuardStuck {
			reason += "; the file guard is stuck"
			for _, dir := range dv.GuardTopDirs {
				partial := ""
				if dir.Partial {
					partial = ", partial count"
				}
				reason += fmt.Sprintf("; %s: %d files (rule: %s%s)", dir.Path, dir.Files, dir.Rule, partial)
			}
		}
		out = append(out, dataVolumeAlert{
			Type:     AlertTypeDataVolumeFull,
			Severity: AlertSeverityWarning,
			Reason:   reason,
		})
	}
	if isPlaceholder && dv.Bytes > slotDataStaleBytes() {
		out = append(out, dataVolumeAlert{
			Type:     AlertTypeSlotDataStale,
			Severity: AlertSeverityInfo,
			Reason: fmt.Sprintf("unclaimed slot holds %s in %d files on /data (threshold %s); the storage lane resets it once idle",
				humanBytes(dv.Bytes), dv.Files, humanBytes(slotDataStaleBytes())),
		})
	}
	return out
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// releaseDynamicPVC prepares a dynamic-storage hive's PVC for deletion: it
// sets the bound PV's reclaim policy to Delete (so the CSI driver removes the
// CephFS subvolume once the claim is gone) and deletes the PVC without
// waiting. The namespace delete that follows would cascade the PVC anyway;
// the policy flip is what actually frees the bytes on a Retain class. Every
// step is best-effort, like the rest of deprovisionHive.
func releaseDynamicPVC(cluster *ClusterConfig, ns string, logger *slog.Logger) {
	out, err := kubectlForCluster(cluster, "get", "pvc", hostedDataPVCName, "-n", ns,
		"-o", "jsonpath={.spec.volumeName}", "--ignore-not-found").Output()
	if err != nil {
		logger.Warn("deprovision: reading data PVC failed", "namespace", ns, "error", err)
		return
	}
	pv := strings.TrimSpace(string(out))
	// Only flip a PV that is bound to exactly this claim; a static or
	// migrated volume shared some other way keeps its own policy.
	if pv != "" {
		ref, err := kubectlForCluster(cluster, "get", "pv", pv,
			"-o", "jsonpath={.spec.claimRef.namespace}/{.spec.claimRef.name}").Output()
		if err != nil || strings.TrimSpace(string(ref)) != ns+"/"+hostedDataPVCName {
			logger.Warn("deprovision: PV is not bound to this hive's data claim; leaving its reclaim policy", "pv", pv, "claim_ref", strings.TrimSpace(string(ref)))
			pv = ""
		}
	}
	if pv != "" {
		patch := `{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}`
		if out, err := kubectlForCluster(cluster, "patch", "pv", pv, "--type=merge", "-p", patch).CombinedOutput(); err != nil {
			logger.Warn("deprovision: setting PV reclaim policy failed; the volume may be retained", "pv", pv, "output", string(out), "error", err)
		}
	}
	if out, err := kubectlForCluster(cluster, "delete", "pvc", hostedDataPVCName, "-n", ns, "--ignore-not-found", "--wait=false").CombinedOutput(); err != nil {
		logger.Warn("deprovision: data PVC delete failed", "namespace", ns, "output", string(out), "error", err)
		return
	}
	logger.Info("deprovision: data PVC released", "namespace", ns, "pv", pv)
}

// slotStorageVerdict decides what the lane does with one hive.
type slotStorageVerdict int

const (
	slotKeep  slotStorageVerdict = iota // not a stale unclaimed slot
	slotStale                           // stale, but not idle long enough (report only)
	slotReset                           // stale and idle: reset it
)

// slotIdleSince is the later of the slot's creation and its last assignment
// (a recycled slot keeps AssignedAt). Unparseable timestamps are ignored; a slot with none is treated
// as just created, so it is never reset on missing data.
func slotIdleSince(h *SaaSHive, now time.Time) time.Time {
	latest := time.Time{}
	for _, ts := range []string{h.CreatedAt, h.AssignedAt} {
		if t, err := time.Parse(time.RFC3339, ts); err == nil && t.After(latest) {
			latest = t
		}
	}
	if latest.IsZero() {
		return now
	}
	return latest
}

// isUnclaimedSlot is the strict predicate for "this is a pool slot nobody
// owns". Every condition must hold, so a customer hive can never qualify.
func isUnclaimedSlot(h *SaaSHive) bool {
	return h.Status == statusAvailable && isHubAdmin(h.Owner) &&
		strings.HasPrefix(h.Org, placeholderOrgPrefix) && h.VanityURL == "" &&
		!hiveClaimed(h) && !assignmentInFlight(h)
}

// isResettingSlot is a slot this lane marked for reset (a pass interrupted
// by a hub restart leaves one behind; the next pass finishes it).
func isResettingSlot(h *SaaSHive) bool {
	return h.Status == slotStatusResetting && isHubAdmin(h.Owner) &&
		strings.HasPrefix(h.Org, placeholderOrgPrefix) && h.VanityURL == ""
}

// classifySlotStorage decides keep / stale / reset for one hive. A size
// older than maxAge (or with no timestamp) is ignored.
func classifySlotStorage(h *SaaSHive, dv *spoke.DataVolumeReport, now time.Time, threshold int64, minIdle, maxAge time.Duration) slotStorageVerdict {
	if h != nil && isResettingSlot(h) {
		return slotReset
	}
	if h == nil || dv == nil || !isUnclaimedSlot(h) || dv.Bytes <= threshold {
		return slotKeep
	}
	measured, err := time.Parse(time.RFC3339, dv.MeasuredAt)
	if err != nil || now.Sub(measured) > maxAge {
		return slotKeep
	}
	if now.Sub(slotIdleSince(h, now)) < minIdle {
		return slotStale
	}
	return slotReset
}

var (
	slotStorageMu      sync.Mutex
	slotStorageLastRun time.Time
)

// reconcileSlotStorageIfDue runs reconcileSlotStorage at most once per
// interval. It is called from the SHA poller tick with the other lanes.
func (s *HubServer) reconcileSlotStorageIfDue() {
	interval := envDuration(slotStorageIntervalEnv, defaultSlotStorageInterval, minSlotStorageInterval, 0)
	slotStorageMu.Lock()
	if time.Since(slotStorageLastRun) < interval {
		slotStorageMu.Unlock()
		return
	}
	slotStorageLastRun = time.Now()
	slotStorageMu.Unlock()
	s.reconcileSlotStorage(time.Now())
}

// reconcileSlotStorage logs every stale unclaimed slot and, when enabled,
// resets those idle long enough (capped per cluster per pass).
func (s *HubServer) reconcileSlotStorage(now time.Time) {
	threshold := slotDataStaleBytes()
	minIdle := envDuration(slotResetMinIdleEnv, defaultSlotResetMinIdle, 0, 0)
	maxAge := envDuration(slotDataMaxAgeEnv, defaultSlotDataMaxAge, time.Minute, 0)
	perPass := envIntBounded(slotResetsPerRunEnv, defaultSlotResetsPerRun, 0, maxSlotResetsPerRun)
	resetOn := slotStorageResetEnabled()
	resets := map[string]int{}
	for _, h := range listSaaSHives() {
		var dv *spoke.DataVolumeReport
		if entry := s.registryEntryCopy(h.ID); entry != nil {
			dv = entry.DataVolume
		}
		verdict := classifySlotStorage(&h, dv, now, threshold, minIdle, maxAge)
		if verdict == slotKeep {
			continue
		}
		if dv != nil {
			s.logger.Info("storage: unclaimed slot holds stale data", "hive_id", h.ID,
				"bytes", dv.Bytes, "files", dv.Files, "threshold", threshold,
				"reset_due", verdict == slotReset)
		}
		if verdict != slotReset || !resetOn {
			continue
		}
		cluster := s.clusterForHive(&h)
		if cluster == nil || !cluster.KubectlReachable() {
			continue
		}
		if resets[cluster.ID] >= perPass {
			continue
		}
		if s.resetStaleSlot(h.ID, cluster) {
			resets[cluster.ID]++
		}
	}
}

// slotResetSettle is how long a reset waits between marking a slot
// "resetting" and tearing it down. A claim that loaded the slot just before
// the mark saves "assigned" within this window; the reset then sees that and
// backs off. A var so tests can shorten it.
var slotResetSettle = 10 * time.Second

// resetStaleSlot resets one slot in two phases. First it re-reads the slot,
// re-checks it is unclaimed (or already resetting) and saves it as
// "resetting", which the claim paths never pick. Then, in the background
// after slotResetSettle, it re-reads again and only if the slot is still
// "resetting" removes the record and deprovisions it (namespace and PVC).
// The pool replenisher seeds a clean slot on its next pass. The teardown
// runs off the poller tick so a slow namespace delete does not stall the
// other lanes.
func (s *HubServer) resetStaleSlot(id string, cluster *ClusterConfig) bool {
	h := loadSaaSHive(id)
	if h == nil || !(isUnclaimedSlot(h) || isResettingSlot(h)) {
		return false
	}
	if h.Status != slotStatusResetting {
		h.Status = slotStatusResetting
		if err := saveSaaSHive(h); err != nil {
			s.logger.Warn("storage: marking slot for reset failed", "hive_id", id, "error", err)
			return false
		}
		s.syncRegistryProvStatus(id, slotStatusResetting)
	}
	s.logger.Info("storage: resetting stale unclaimed slot", "hive_id", id, "cluster", cluster.ID)
	provisionWG.Add(1)
	go func() {
		defer provisionWG.Done()
		time.Sleep(slotResetSettle)
		cur := loadSaaSHive(id)
		if cur == nil || !isResettingSlot(cur) {
			s.logger.Warn("storage: slot changed while being reset; leaving it", "hive_id", id)
			return
		}
		removeHiveRecord(id, s.logger)
		s.removeRegistryEntry(id, "storage-hygiene")
		deprovisionHive(cur, cluster, s.logger)
	}()
	return true
}
