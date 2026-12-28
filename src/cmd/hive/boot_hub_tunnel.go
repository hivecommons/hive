package main

import (
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/hubtunnel"
)

// startHubTunnel opens the opt-in outbound tunnel to the hub (hub.tunnel).
// Relays are always enabled with the tunnel; the dashboard only when the
// owner also set hub.tunnel_dashboard.
func (b *boot) startHubTunnel() {
	if !b.cfg.HubView().Tunnel || b.dashSrv == nil || b.hubURL == "" {
		return
	}
	prefixes := []string{"/api/contribute"}
	if b.cfg.HubView().TunnelDashboard {
		prefixes = append(prefixes, "/")
	}
	go hubtunnel.RunSpoke(b.ctx, hubtunnel.SpokeOptions{
		HubURL:          b.hubURL,
		HiveID:          b.cfg.HiveID,
		Key:             spoke.SpokeHeartbeatKey(),
		Handler:         b.dashSrv.Handler(),
		AskHandler:      b.dashSrv.TunnelAskHandler(),
		AllowedPrefixes: prefixes,
		Logger:          b.logger,
		OnForward: func(method, path string) {
			b.logger.Info("audit: hub tunnel request", "method", method, "path", path)
		},
	})
}

// hubTunnelHeartbeat builds the heartbeat's hub_tunnel field
// (hivecommons/hive#24407): nil when this spoke runs no tunnel (hub.tunnel
// off), otherwise whether the outbound connection is currently up and
// whether the owner also tunnels the dashboard (hub.tunnel_dashboard,
// hivecommons/hive#25544). Cheap by
// design (a config read and an atomic load) so every beat, including the
// identity-only minimal one, can carry it: the hub rebuilds the registry
// entry from each payload verbatim, so omitting it on any beat would blank
// the state the previous beat reported.
func (b *boot) hubTunnelHeartbeat() *spoke.HubTunnelReport {
	if !b.cfg.HubView().Tunnel {
		return nil
	}
	return &spoke.HubTunnelReport{Up: hubtunnel.Connected(), Dashboard: b.cfg.HubView().TunnelDashboard}
}
