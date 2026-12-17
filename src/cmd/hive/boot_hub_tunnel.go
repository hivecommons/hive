package main

import (
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/hubtunnel"
)

// startHubTunnel opens the opt-in outbound tunnel to the hub (hub.tunnel).
// Relays are always enabled with the tunnel; the dashboard only when the
// owner also set hub.tunnel_dashboard.
func (b *boot) startHubTunnel() {
	if !b.cfg.Hub.Tunnel || b.dashSrv == nil || b.hubURL == "" {
		return
	}
	prefixes := []string{"/api/contribute"}
	if b.cfg.Hub.TunnelDashboard {
		prefixes = append(prefixes, "/")
	}
	go hubtunnel.RunSpoke(b.ctx, hubtunnel.SpokeOptions{
		HubURL:          b.hubURL,
		HiveID:          b.cfg.HiveID,
		Key:             spoke.SpokeHeartbeatKey(),
		Handler:         b.dashSrv.Handler(),
		AllowedPrefixes: prefixes,
		Logger:          b.logger,
		OnForward: func(method, path string) {
			b.logger.Info("audit: hub tunnel request", "method", method, "path", path)
		},
	})
}
