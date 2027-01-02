package main

import (
	"log/slog"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/configdrift"
)

// configDriftSweepInterval is the minimum spacing between config-drift
// reconcile passes. The 2027-01-02 incident ran a full day unnoticed
// (hivecommons/hive#29523, section 3); at this interval a divergence that
// survives one pass is named within fifteen minutes of the next.
const configDriftSweepInterval = 15 * time.Minute

// runConfigDriftReconcileSweep diffs the live configuration against the
// persisted files a restart would boot from and records the verdict for the
// dashboard health surface and the Governor board tile
// (pkg/configdrift). It never repairs anything: each finding is logged
// naming the field, both values and the persisted layer that carries the
// winner, and the operator decides — the same report-only posture as the
// required-check drift sweep.
//
// cfg is the published sweep snapshot of the live config (republished after
// every save and reload, so it tracks the running settings closely enough
// for a diff whose other side is a file read).
func runConfigDriftReconcileSweep(cfg *config.Config, logger *slog.Logger) {
	if cfg == nil || logger == nil {
		return
	}
	now := time.Now().UTC()
	intended, err := config.LoadIntendedForReconcile(cfg.SourcePath)
	if err != nil {
		// Unknown, never clean: a hive whose persisted config cannot be read
		// must not report "no drift" on the board.
		configdrift.Replace(configdrift.Snapshot{
			At:      now,
			Unknown: true,
			Detail:  err.Error(),
		})
		logger.Warn("config drift reconcile: could not read the persisted config", "error", err)
		return
	}
	if intended.OverlayRejectReason != "" {
		logger.Warn("config drift reconcile: dashboard overlay ignored", "overlay", config.DashboardOverlayFile, "reason", intended.OverlayRejectReason)
	}
	layers := []configdrift.LayerSource{
		{Name: "persisted-config", Path: intended.PrimaryPath, Config: intended.Primary, Presence: intended.PrimaryPresence},
		{Name: "dashboard-overlay", Path: intended.OverlayPath, Config: intended.Overlay, Presence: intended.OverlayPresence},
	}
	drifts := configdrift.Evaluate(cfg, layers)
	configdrift.Replace(configdrift.Snapshot{At: now, Drifts: drifts})
	for _, d := range drifts {
		logger.Warn("config drift: a live setting diverges from the persisted config",
			"field", d.Field,
			"live", d.Live,
			"persisted", d.Persisted,
			"layer", d.Layer,
			"path", d.Path,
			"also_set_by", d.AlsoSetBy)
	}
	if len(drifts) == 0 {
		logger.Debug("config drift reconcile: live config matches the persisted layers",
			"primary", intended.PrimaryPath)
	}
}
