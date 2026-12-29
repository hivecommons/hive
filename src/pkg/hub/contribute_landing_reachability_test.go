package hub

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// #23490: the /contribute landing listed hives from heartbeat freshness alone,
// so spokes whose public ingress was dead stayed advertised. These tests pin
// the hub-side probe gate: unreachable hives drop off the landing and carry
// publicReachable=false in /api/registry, while a hive with no probe result
// yet stays listed exactly as before.

func landingReachabilityHive(id string) RegistryEntry {
	return RegistryEntry{
		ID:           id,
		Name:         id,
		HiveType:     "hosted",
		DashboardURL: "https://" + id + ".apps.example.com",
		IsPublic:     true,
		Online:       true,
		Owner:        "alice",
	}
}

func TestContributeLandingHivesGatesOnHubProbe(t *testing.T) {
	healthy := urlProbeResult{Status: http.StatusFound, Healthy: true}
	dead := urlProbeResult{Status: 0}
	tests := []struct {
		name       string
		probes     []urlProbeResult
		wantListed bool
		wantReach  *bool
	}{
		{name: "never probed stays listed", probes: nil, wantListed: true, wantReach: nil},
		{name: "healthy probe listed", probes: []urlProbeResult{healthy}, wantListed: true, wantReach: boolPtr(true)},
		{name: "single failure is a blip", probes: []urlProbeResult{dead}, wantListed: true, wantReach: boolPtr(true)},
		{name: "sustained failure hidden", probes: []urlProbeResult{dead, dead}, wantListed: false, wantReach: boolPtr(false)},
		{name: "recovery relists", probes: []urlProbeResult{dead, dead, healthy}, wantListed: true, wantReach: boolPtr(true)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hive.hivecommons.dev")
			s := newHubServerForTest(t)
			if s.urlHealth == nil {
				s.urlHealth = newURLHealthState()
			}
			s.registry.Hives = []RegistryEntry{landingReachabilityHive("fmaas")}
			for _, p := range tc.probes {
				s.urlHealth.observe("fmaas", p)
			}

			listed := false
			for _, h := range s.contributeLandingHives() {
				if h.ID == "fmaas" {
					listed = true
				}
			}
			if listed != tc.wantListed {
				t.Errorf("listed on /contribute = %v, want %v", listed, tc.wantListed)
			}

			rec := httptest.NewRecorder()
			s.handleRegistry(rec, httptest.NewRequest(http.MethodGet, "/api/registry", nil))
			var resp struct {
				Hives []map[string]any `json:"hives"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode /api/registry: %v", err)
			}
			if len(resp.Hives) != 1 {
				t.Fatalf("/api/registry hives = %d, want 1 (unreachable hives stay in the registry)", len(resp.Hives))
			}
			got, present := resp.Hives[0]["publicReachable"]
			if tc.wantReach == nil {
				if present {
					t.Errorf("publicReachable = %v, want omitted before any probe", got)
				}
			} else if got != *tc.wantReach {
				t.Errorf("publicReachable = %v, want %v", got, *tc.wantReach)
			}
			if _, ok := resp.Hives[0]["online"]; !ok {
				t.Error("existing online field missing from registry entry")
			}

			s.mu.RLock()
			stored := s.registry.Hives[0].PublicReachable
			s.mu.RUnlock()
			if stored != nil {
				t.Error("publicReachable leaked into the stored registry entry")
			}
		})
	}
}

func TestRunAuthAuditProbesNonHubFrontedLandingHives(t *testing.T) {
	var hits int32
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.URL.Path != authAuditPath {
			t.Errorf("probe hit %q, want %q", r.URL.Path, authAuditPath)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer dead.Close()

	// The hub domain does not match the httptest host, so these entries are
	// NOT hub-fronted: exactly the fmaas shape from #23490.
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hive.hivecommons.dev")
	t.Setenv("HIVE_NTFY_SERVER", "")
	t.Setenv("HIVE_NTFY_TOPIC", "")
	s := &HubServer{logger: slog.Default(), urlHealth: newURLHealthState()}
	listed := RegistryEntry{ID: "listed", ClusterID: "vllm-d", DashboardURL: "http://spoke.example.test", IsPublic: true, Online: true, Owner: "alice", RegisteredAt: "2026-01-01T00:00:00Z"}
	private := RegistryEntry{ID: "private", ClusterID: "vllm-d", DashboardURL: "http://spoke.example.test", IsPublic: false, Online: true, Owner: "bob"}
	offline := RegistryEntry{ID: "offline", ClusterID: "vllm-d", DashboardURL: "http://spoke.example.test", IsPublic: true, Online: false, Owner: "carol"}
	s.registry.Hives = []RegistryEntry{listed, private, offline}

	// The landing only advertises non-loopback hosts, so the entries use a
	// public-looking name and the client dials the httptest server instead.
	client := newAuditClient()
	dialDead := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(dead.URL, "http://"))
	}}
	client.Transport = dialDead
	origTransport, origResolver := landingProbeTransport, privateURLResolver
	landingProbeTransport = func() http.RoundTripper { return dialDead }
	privateURLResolver = func(context.Context, string) ([]string, error) { return []string{"93.184.216.34"}, nil }
	t.Cleanup(func() { landingProbeTransport, privateURLResolver = origTransport, origResolver })
	s.runAuthAudit(context.Background(), client)
	s.runAuthAudit(context.Background(), client)

	if got := atomic.LoadInt32(&hits); got != 2 {
		t.Errorf("probes = %d, want 2 (only the landing-eligible hive, once per pass)", got)
	}
	failures, statuses := s.urlHealth.snapshot()
	if failures["listed"] != 2 || statuses["listed"] != http.StatusServiceUnavailable {
		t.Errorf("listed hive failures=%d status=%d, want 2/503", failures["listed"], statuses["listed"])
	}
	for _, id := range []string{"private", "offline"} {
		if _, ok := statuses[id]; ok {
			t.Errorf("%s hive was probed; only landing-eligible hives should be", id)
		}
	}
	if reach := s.urlHealth.publicReachability(); reach["listed"] {
		t.Error("listed hive still reachable after two failed probes")
	}

	// The landing probe must not change alerting: a non-hub-fronted URL never
	// raises url-unreachable from the hub's vantage.
	for _, a := range s.urlUnreachableAlerts([]RegistryEntry{listed}, mustParseRFC3339("2026-06-01T00:00:00Z")) {
		if a.Type == AlertTypeURLUnreachable || a.Type == AlertTypeURLPrivateNetwork {
			t.Errorf("unexpected %s alert for non-hub-fronted landing hive: %s", a.Type, a.Reason)
		}
	}
}

func TestPublicReachabilityNilState(t *testing.T) {
	var u *urlHealthState
	if got := u.publicReachability(); got != nil {
		t.Errorf("nil state reachability = %v, want nil", got)
	}
}

func TestLandingProbeSkipsPrivateDashboardURL(t *testing.T) {
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hive.hivecommons.dev")
	s := &HubServer{logger: slog.Default(), urlHealth: newURLHealthState()}
	for _, u := range []string{"http://10.0.0.1", "http://169.254.169.254"} {
		h := landingReachabilityHive("spoke")
		h.DashboardURL = u
		if s.probeContributeLandingReachability(context.Background(), newAuditClient(), h) {
			t.Errorf("probed private dashboard URL %s", u)
		}
	}
	if _, probed := s.urlHealth.publicReachability()["spoke"]; probed {
		t.Error("private URL produced a reachability result")
	}
}

func TestLandingHidesUnreachableHiveAcrossHubRestart(t *testing.T) {
	origPath := urlHealthStatePath
	urlHealthStatePath = filepath.Join(t.TempDir(), "hub-url-health.json")
	t.Cleanup(func() { urlHealthStatePath = origPath })
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hive.hivecommons.dev")
	t.Setenv("HIVE_NTFY_SERVER", "")
	t.Setenv("HIVE_NTFY_TOPIC", "")

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer dead.Close()
	dialDead := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, strings.TrimPrefix(dead.URL, "http://"))
	}}
	origTransport, origResolver := landingProbeTransport, privateURLResolver
	landingProbeTransport = func() http.RoundTripper { return dialDead }
	privateURLResolver = func(context.Context, string) ([]string, error) { return []string{"93.184.216.34"}, nil }
	t.Cleanup(func() { landingProbeTransport, privateURLResolver = origTransport, origResolver })

	var hub *HubServer
	for range 2 { // two hub processes, one audit pass each
		hub = newHubServerForTest(t)
		hub.registry.Hives = []RegistryEntry{{ID: "fmaas", DashboardURL: "http://spoke.example.test", IsPublic: true, Online: true, Owner: "alice"}}
		client := newAuditClient()
		client.Transport = dialDead
		hub.runAuthAudit(context.Background(), client)
	}
	if got := hub.contributeLandingHives(); len(got) != 0 {
		t.Errorf("hive still listed on /contribute after a failed probe before and after a hub restart: %+v", got)
	}
}

func TestURLHealthPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "saas", "hub-url-health.json")
	fromDisk := func() *urlHealthState {
		u := newURLHealthState()
		u.path = path
		return u
	}

	first := fromDisk()
	if err := first.load(); err != nil {
		t.Fatalf("load with no file: %v", err)
	}
	first.observe("down", urlProbeResult{Status: http.StatusServiceUnavailable})
	first.observe("up", urlProbeResult{Status: http.StatusFound, Healthy: true})
	first.criticalEvaluation("down", true)
	if err := first.save(); err != nil {
		t.Fatalf("save: %v", err)
	}

	second := fromDisk()
	if err := second.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	failures, statuses := second.snapshot()
	if len(failures) != 1 || failures["down"] != 1 {
		t.Errorf("failures = %v, want only down=1", failures)
	}
	if statuses["down"] != http.StatusServiceUnavailable || statuses["up"] != http.StatusFound {
		t.Errorf("statuses = %v, want down=503 up=302", statuses)
	}
	if got := second.criticalEvaluation("down", true); got != 1 {
		t.Errorf("critical evaluations after a restart = %d, want 1 (not persisted)", got)
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := fromDisk().load(); err == nil {
		t.Error("corrupt file loaded without an error")
	}
	if err := fromDisk().load(); err != nil {
		t.Errorf("load after quarantine: %v, want a fresh start", err)
	}
	if _, err := os.Stat(path + alertAcksQuarantineSuffix); err != nil {
		t.Errorf("corrupt file was not quarantined: %v", err)
	}
}

// A probe cut short by the hub's own shutdown says nothing about the hive.
func TestCancelledAuditPassIsNotPersisted(t *testing.T) {
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hive.hivecommons.dev")
	s := newHubServerForTest(t)
	s.registry.Hives = []RegistryEntry{{ID: "fronted", DashboardURL: "https://fronted.hive.hivecommons.dev", IsPublic: true, Online: true, Owner: "alice"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.runAuthAudit(ctx, newAuditClient())
	if _, err := os.Stat(urlHealthStatePath); !os.IsNotExist(err) {
		t.Errorf("cancelled pass wrote %s (stat error: %v)", urlHealthStatePath, err)
	}
}
