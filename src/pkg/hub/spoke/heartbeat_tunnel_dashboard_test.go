package spoke

import (
	"encoding/json"
	"strings"
	"testing"
)

// An older spoke sends hub_tunnel without the dashboard field; the hub must
// read that as "dashboard not tunnelled", never as on (hivecommons/hive#25544).
func TestHubTunnelReportDashboardDefaultsOff(t *testing.T) {
	var p HeartbeatPayload
	if err := json.Unmarshal([]byte(`{"hub_tunnel":{"up":true}}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.HubTunnel == nil || !p.HubTunnel.Up {
		t.Fatalf("HubTunnel = %+v, want up", p.HubTunnel)
	}
	if p.HubTunnel.Dashboard {
		t.Fatal("an older spoke that omits dashboard must count as off")
	}
}

func TestHubTunnelReportDashboardRoundTrip(t *testing.T) {
	raw, err := json.Marshal(HubTunnelReport{Up: true, Dashboard: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"dashboard":true`) {
		t.Fatalf("marshalled %s, want dashboard:true", raw)
	}
	var back HubTunnelReport
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Up || !back.Dashboard {
		t.Fatalf("round trip = %+v", back)
	}
	off, err := json.Marshal(HubTunnelReport{Up: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(off), "dashboard") {
		t.Fatalf("dashboard off must be omitted, got %s", off)
	}
}
