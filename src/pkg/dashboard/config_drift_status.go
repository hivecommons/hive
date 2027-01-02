package dashboard

import (
	"fmt"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/configdrift"
)

// Config drift surfacing (hivecommons/hive#29523, section 3): live settings
// that diverge from the persisted layers a restart would boot from. Kept out
// of server.go, which is over the go-file-size ratchet — this file carries the
// /api/status config block, the public /api/health/deep aggregate and the
// health-summary rows for that reconcile.

// configDriftDeepCheck is the PUBLIC /api/health/deep aggregate: counts only,
// no field names or values, for the same unauthenticated-caller reason as the
// required-check drift aggregate beside it. Nil when the last pass was clean
// and could read the persisted config, so the endpoint omits the key.
func (s *Server) configDriftDeepCheck() map[string]any {
	if drifted, unknown := configdrift.Counts(); drifted > 0 || unknown {
		detail := fmt.Sprintf("live settings diverging from the persisted config: %d", drifted)
		status := "warn"
		if drifted == 0 {
			status = "unknown"
			detail = "the persisted config could not be read"
		}
		return map[string]any{"status": status, "detail": detail}
	}
	return nil
}

// ConfigHealthStatus is the `config` block of /api/status: what the boot
// found wrong with the loaded config itself, as opposed to what it says.
type ConfigHealthStatus struct {
	// GateRegressions lists the safety gates a previous runtime overlay
	// carried that the running config lacks or weakens (#16438). Always a
	// list, empty on a healthy boot, so the dashboard banner needs no
	// presence check.
	GateRegressions []config.GateRegression `json:"gate_regressions"`
	// Drift lists live settings the config-drift reconcile found diverging
	// from the persisted layers a restart would boot from
	// (hivecommons/hive#29523, section 3), each naming the persisted layer
	// that carries the winning value. Absent when the last pass found none.
	Drift []configdrift.Drift `json:"drift,omitempty"`
	// DriftUnknown explains why the reconcile could not read the persisted
	// config at its last pass; absent when it could (whether or not anything
	// drifted). "We do not know", never clean.
	DriftUnknown string `json:"drift_unknown,omitempty"`
}

func (s *Server) configHealthStatus() *ConfigHealthStatus {
	out := &ConfigHealthStatus{GateRegressions: []config.GateRegression{}}
	if s.deps != nil && s.deps.Config != nil && len(s.deps.Config.GateRegressions) > 0 {
		out.GateRegressions = append(out.GateRegressions, s.deps.Config.GateRegressions...)
	}
	// The reconcile's process-wide snapshot (the config_drift sweep records
	// it), read at serve time so a fresh pass shows without waiting for the
	// next status rebuild.
	snap := configdrift.Findings()
	if snap.Unknown {
		out.DriftUnknown = snap.Detail
		if out.DriftUnknown == "" {
			out.DriftUnknown = "the persisted config could not be read"
		}
	} else if len(snap.Drifts) > 0 {
		out.Drift = snap.Drifts
	}
	return out
}

// appendConfigDriftHealth adds the config-drift rows to the health summary
// (the authenticated status payload, so it may carry per-field detail the
// public deep endpoint omits): one warn row per drifted field, named with the
// layer that carries the winning value — the reconcile that would have caught
// the reviewer autoscale running at max=1 all day while every layer said max=5
// — plus an "unknown" row when the persisted config could not be read (never
// clean, exactly like an unreadable branch protection).
func appendConfigDriftHealth(checks []check, warns int) ([]check, int) {
	if snap := configdrift.Findings(); snap.Unknown {
		checks = append(checks, check{Name: "config_drift", Status: "unknown", Detail: snap.Line()})
	} else {
		for _, d := range snap.Drifts {
			checks = append(checks, check{Name: "config_drift:" + d.Field, Status: "warn", Detail: d.Summary()})
			warns++
		}
	}
	return checks, warns
}
