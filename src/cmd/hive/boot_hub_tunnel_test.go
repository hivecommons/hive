package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// The heartbeat reports hub.tunnel_dashboard next to the tunnel state so the
// hub can tell whether a dashboard link may be offered (hivecommons/hive#25544).
func TestHubTunnelHeartbeatReportsDashboard(t *testing.T) {
	cases := []struct {
		name          string
		tunnel, dash  bool
		wantNil, want bool
	}{
		{"no tunnel", false, false, true, false},
		{"dashboard without tunnel", false, true, true, false},
		{"tunnel, relays only", true, false, false, false},
		{"tunnel and dashboard", true, true, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &boot{cfg: &config.Config{Hub: config.HubConfig{Tunnel: tc.tunnel, TunnelDashboard: tc.dash}}}
			got := b.hubTunnelHeartbeat()
			if tc.wantNil {
				if got != nil {
					t.Fatalf("hubTunnelHeartbeat() = %+v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("hubTunnelHeartbeat() = nil, want a report")
			}
			if got.Dashboard != tc.want {
				t.Fatalf("Dashboard = %v, want %v", got.Dashboard, tc.want)
			}
		})
	}
}
