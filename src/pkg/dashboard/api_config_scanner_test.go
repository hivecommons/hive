package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#21296: scanner.autoscale Settings control and its config
// API sub-object.

const scanner21296Token = "shared-secret-token-21296"

func scanner21296Server(t *testing.T) *Server {
	t.Helper()
	s := newFullServerWithAgents(t)
	s.authToken = scanner21296Token
	return s
}

func scanner21296Request(s *Server, method, body string, owner bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/config/scanner", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if owner {
		req.Header.Set("Authorization", "Bearer "+scanner21296Token)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return w
}

type scanner21296Put struct {
	Status     string         `json:"status"`
	Before     scannerSection `json:"before"`
	After      scannerSection `json:"after"`
	ClampedMax bool           `json:"clamped_max"`
}

func decodeScanner21296Put(t *testing.T, w *httptest.ResponseRecorder) scanner21296Put {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("PUT = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var resp scanner21296Put
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad json: %v; body=%s", err, w.Body.String())
	}
	return resp
}

func TestScannerConfig21296_GetDefaultsOff(t *testing.T) {
	s := scanner21296Server(t)
	w := scanner21296Request(s, http.MethodGet, "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("GET = %d; body=%s", w.Code, w.Body.String())
	}
	var resp scannerSection
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if resp.Autoscale.Enabled {
		t.Fatal("scanner.autoscale must be off by default")
	}
	if resp.Agent != "scanner" {
		t.Fatalf("agent = %q, want scanner", resp.Agent)
	}
	if resp.ReplicaCap != config.MaxAgentReplicas {
		t.Fatalf("replica_cap = %d, want %d", resp.ReplicaCap, config.MaxAgentReplicas)
	}
}

func TestScannerConfig21296_GovernorSectionCarriesScanner(t *testing.T) {
	s := scanner21296Server(t)
	s.deps.Config.Scanner.Autoscale = config.ScannerAutoscaleConfig{Enabled: true, Max: 3}
	resp := governorConfigResponse21296(t, s)
	sc, ok := resp["scanner"].(map[string]interface{})
	if !ok {
		t.Fatalf("governor config has no scanner section: %v", resp["scanner"])
	}
	a, _ := sc["autoscale"].(map[string]interface{})
	if a["enabled"] != true || a["max"] != float64(3) {
		t.Fatalf("scanner.autoscale = %v, want enabled max=3", a)
	}
}

func governorConfigResponse21296(t *testing.T, s *Server) map[string]interface{} {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/config/governor", nil)
	req.Header.Set("Authorization", "Bearer "+scanner21296Token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/config/governor = %d; body=%s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	return resp
}

func TestScannerConfig21296_ValidBandSavesWithBeforeAfter(t *testing.T) {
	s := scanner21296Server(t)
	w := scanner21296Request(s, http.MethodPut, `{"autoscale":{"enabled":true,"min":2,"max":4,"target_backlog_per_scanner":3,"scale_up_cycles":1,"scale_down_cycles":6,"cooldown":"10m","cpu_per_scanner":0.5,"mem_per_scanner_mb":1024}}`, true)
	resp := decodeScanner21296Put(t, w)
	if resp.Status != "updated" {
		t.Fatalf("status = %q", resp.Status)
	}
	if resp.Before.Autoscale.Enabled {
		t.Fatal("before must show the previous (off) band")
	}
	want := config.ScannerAutoscaleConfig{Enabled: true, Min: 2, Max: 4, TargetBacklogPerScanner: 3, ScaleUpCycles: 1, ScaleDownCycles: 6, Cooldown: "10m", CPUPerScanner: 0.5, MemPerScannerMB: 1024}
	if resp.After.Autoscale != want {
		t.Fatalf("after = %+v, want %+v", resp.After.Autoscale, want)
	}
	if got := s.deps.Config.Scanner.Autoscale; got != want {
		t.Fatalf("live config = %+v, want %+v", got, want)
	}
	if resp.ClampedMax {
		t.Fatal("max within the cap must not report clamped_max")
	}
}

func TestScannerConfig21296_AbsentKeysUnchanged(t *testing.T) {
	s := scanner21296Server(t)
	s.deps.Config.Scanner.Autoscale = config.ScannerAutoscaleConfig{Enabled: true, Min: 1, Max: 3, Cooldown: "7m"}
	resp := decodeScanner21296Put(t, scanner21296Request(s, http.MethodPut, `{"autoscale":{"max":4}}`, true))
	got := resp.After.Autoscale
	if got.Max != 4 || got.Min != 1 || got.Cooldown != "7m" || !got.Enabled {
		t.Fatalf("absent keys must be unchanged, got %+v", got)
	}
	if resp.Before.Autoscale.Max != 3 {
		t.Fatalf("before.max = %d, want 3", resp.Before.Autoscale.Max)
	}
}

func TestScannerConfig21296_MaxClampedToReplicaCap(t *testing.T) {
	s := scanner21296Server(t)
	resp := decodeScanner21296Put(t, scanner21296Request(s, http.MethodPut, `{"autoscale":{"enabled":true,"min":1,"max":99}}`, true))
	if !resp.ClampedMax {
		t.Fatal("a max above the replica cap must report clamped_max")
	}
	if resp.After.Autoscale.Max != config.MaxAgentReplicas || s.deps.Config.Scanner.Autoscale.Max != config.MaxAgentReplicas {
		t.Fatalf("max = %d (live %d), want the replica cap %d", resp.After.Autoscale.Max, s.deps.Config.Scanner.Autoscale.Max, config.MaxAgentReplicas)
	}
}

func TestScannerConfig21296_MinAboveMaxRejected(t *testing.T) {
	s := scanner21296Server(t)
	before := s.deps.Config.Scanner.Autoscale
	for _, tc := range []struct {
		name, body, reason string
	}{
		{"min>max", `{"autoscale":{"enabled":true,"min":4,"max":2}}`, "min 4 is greater than max 2"},
		{"min>cap", `{"autoscale":{"enabled":true,"min":9}}`, "exceeds the replica cap"},
		{"negative", `{"autoscale":{"enabled":true,"scale_up_cycles":-1}}`, "must not be negative"},
		{"cooldown", `{"autoscale":{"enabled":true,"cooldown":"soon"}}`, "cooldown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := scanner21296Request(s, http.MethodPut, tc.body, true)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("PUT %s = %d, want 400; body=%s", tc.body, w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tc.reason) || !strings.Contains(w.Body.String(), "scanner.autoscale") {
				t.Fatalf("400 must name the field and reason %q, got %s", tc.reason, w.Body.String())
			}
			if s.deps.Config.Scanner.Autoscale != before {
				t.Fatalf("rejected PUT mutated live config: %+v", s.deps.Config.Scanner.Autoscale)
			}
		})
	}
}

func TestScannerConfig21296_LaneClashRejected(t *testing.T) {
	s := scanner21296Server(t)
	s.deps.Config.Review.Reviewers.Autoscale = config.ReviewerAutoscaleConfig{Enabled: true, Agent: "scanner"}
	w := scanner21296Request(s, http.MethodPut, `{"autoscale":{"enabled":true}}`, true)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "reviewer autoscale lane") {
		t.Fatalf("lane clash = %d %s, want 400 naming the reviewer lane", w.Code, w.Body.String())
	}
	if s.deps.Config.Scanner.Autoscale.Enabled {
		t.Fatal("rejected PUT must not enable the lane")
	}
}

func TestScannerConfig21296_DisableSaves(t *testing.T) {
	s := scanner21296Server(t)
	s.deps.Config.Scanner.Autoscale = config.ScannerAutoscaleConfig{Enabled: true, Min: 1, Max: 3}
	resp := decodeScanner21296Put(t, scanner21296Request(s, http.MethodPut, `{"autoscale":{"enabled":false}}`, true))
	if resp.After.Autoscale.Enabled || s.deps.Config.Scanner.Autoscale.Enabled {
		t.Fatal("enabled:false must turn the lane off")
	}
	if !resp.Before.Autoscale.Enabled {
		t.Fatal("before must show the lane on")
	}
	if resp.After.Autoscale.Max != 3 {
		t.Fatalf("disabling must keep the band, got max %d", resp.After.Autoscale.Max)
	}
}

func TestScannerConfig21296_NonOwnerRejected(t *testing.T) {
	s := scanner21296Server(t)
	w := scanner21296Request(s, http.MethodPut, `{"autoscale":{"enabled":true}}`, false)
	if w.Code == http.StatusOK {
		t.Fatalf("PUT without owner credentials must be rejected, got 200")
	}
	if s.deps.Config.Scanner.Autoscale.Enabled {
		t.Fatal("a rejected non-owner PUT must not change the config")
	}
}

// TestScannerConfig21296_ParityAllowlistHasNoScannerAutoscale pins that the
// deferred TODO is gone now that the Settings control references every leaf.
func TestScannerConfig21296_ParityAllowlistHasNoScannerAutoscale(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("settings_parity_allowlist.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "scanner.autoscale.") || strings.Contains(line, "#21236") {
			t.Fatalf("settings parity allowlist still carries the scanner autoscale TODO: %q", line)
		}
	}
	corpus := dashboardSettingsCorpus(t)
	for _, leaf := range []string{"enabled", "min", "max", "target_backlog_per_scanner", "scale_up_cycles", "scale_down_cycles", "cooldown", "cpu_per_scanner", "mem_per_scanner_mb"} {
		if !settingsParityReferenced(corpus, "scanner.autoscale."+leaf) {
			t.Fatalf("Settings UI does not reference scanner.autoscale.%s", leaf)
		}
	}
}
