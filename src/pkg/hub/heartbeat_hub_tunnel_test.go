package hub

import (
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

// hivecommons/hive#24407: a self-hosted hive behind a tailnet or NAT is
// reachable only over its opt-in outbound tunnel (hub.tunnel), so the spoke
// reports the tunnel's state on every beat and the hub must keep it on the
// registry entry the My Hives row renders. A field silently dropped on
// receive is the classic wire-integration miss these tests exist to catch
// (same shape as heartbeat_divergence_fields_test.go).

// storedHubTunnel reads the registry entry's tunnel report for a hive id.
func storedHubTunnel(t *testing.T, s *HubServer, id string) *spoke.HubTunnelReport {
	t.Helper()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, h := range s.registry.Hives {
		if h.ID == id {
			return h.HubTunnel
		}
	}
	t.Fatalf("hive %q not in registry", id)
	return nil
}

// TestHeartbeatHubTunnel_Stored pins the pass-through: a beat reporting the
// tunnel up, then one reporting it down, each lands on the entry verbatim.
func TestHeartbeatHubTunnel_Stored(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()

	rec := postHeartbeat(t, s, `{"hive_id":"h1","org":"o","repos":["r"],"hub_tunnel":{"up":true}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	if ht := storedHubTunnel(t, s, "h1"); ht == nil || !ht.Up {
		t.Fatalf("stored hub tunnel = %+v, want up", ht)
	}

	rec = postHeartbeat(t, s, `{"hive_id":"h1","org":"o","repos":["r"],"hub_tunnel":{"up":false}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	if ht := storedHubTunnel(t, s, "h1"); ht == nil || ht.Up {
		t.Fatalf("stored hub tunnel = %+v, want down", ht)
	}
}

// TestHeartbeatHubTunnel_AbsentMeansNone pins the semantics the My Hives row
// relies on: an old spoke (or one that runs no tunnel) sends no hub_tunnel
// and the entry shows nothing, never a down tunnel; and because the entry is
// rebuilt verbatim from each beat, a beat that stops reporting it clears the
// previous state rather than carrying a stale one forward.
func TestHeartbeatHubTunnel_AbsentMeansNone(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	s := newHeartbeatHub()

	rec := postHeartbeat(t, s, `{"hive_id":"h1","org":"o","repos":["r"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	if ht := storedHubTunnel(t, s, "h1"); ht != nil {
		t.Fatalf("beat with no hub_tunnel stored %+v, want nil", ht)
	}

	rec = postHeartbeat(t, s, `{"hive_id":"h1","org":"o","repos":["r"],"hub_tunnel":{"up":false}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	if ht := storedHubTunnel(t, s, "h1"); ht == nil || ht.Up {
		t.Fatalf("stored hub tunnel = %+v, want down", ht)
	}

	rec = postHeartbeat(t, s, `{"hive_id":"h1","org":"o","repos":["r"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	if ht := storedHubTunnel(t, s, "h1"); ht != nil {
		t.Fatalf("beat that stopped reporting hub_tunnel kept %+v, want nil (verbatim rebuild)", ht)
	}
}
