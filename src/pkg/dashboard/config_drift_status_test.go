package dashboard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/configdrift"
)

// hivecommons/hive#29523, section 3: a live setting that diverges from the
// persisted config must be visible where every other health signal is — the
// /api/status config block and the deep-health summary — naming the layer
// that carries the winning value, and an unreadable persisted config must
// read as unknown, never as clean.
func TestConfigDriftOnStatusConfigBlock(t *testing.T) {
	t.Cleanup(func() { configdrift.Replace(configdrift.Snapshot{}) })
	s := newFullServer(t)

	// Clean: neither key is present.
	out := s.configHealthStatus()
	if len(out.Drift) != 0 || out.DriftUnknown != "" {
		t.Fatalf("clean config block = %+v", out)
	}

	// The incident shape: live max=1, the dashboard overlay says 5.
	configdrift.Replace(configdrift.Snapshot{Drifts: []configdrift.Drift{{
		Field: "review.reviewers.autoscale.max", Live: "1", Persisted: "5",
		Layer: "dashboard-overlay", Path: "/data/hive.yaml.dashboard",
		AlsoSetBy: []string{"persisted-config"},
	}}})
	out = s.configHealthStatus()
	if len(out.Drift) != 1 || out.Drift[0].Field != "review.reviewers.autoscale.max" {
		t.Fatalf("drift = %+v", out.Drift)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"drift":[{"field":"review.reviewers.autoscale.max"`,
		`"layer":"dashboard-overlay"`,
		`"also_set_by":["persisted-config"]`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("config block JSON missing %s: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), "drift_unknown") {
		t.Errorf("drift_unknown must be absent when the pass could read the files: %s", raw)
	}

	// Unknown: the pass could not read the persisted config.
	configdrift.Replace(configdrift.Snapshot{Unknown: true, Detail: "reading persisted config /data/hive.yaml.runtime: no such file"})
	out = s.configHealthStatus()
	if len(out.Drift) != 0 || out.DriftUnknown == "" {
		t.Fatalf("unknown config block = %+v", out)
	}
	if !strings.Contains(out.DriftUnknown, "no such file") {
		t.Errorf("drift_unknown = %q", out.DriftUnknown)
	}
}

func TestConfigDriftHealthSummaryRows(t *testing.T) {
	t.Cleanup(func() { configdrift.Replace(configdrift.Snapshot{}) })
	s := newFullServer(t)
	status := &StatusPayload{Agents: []FrontendAgent{{Name: "scanner"}}}

	configdrift.Replace(configdrift.Snapshot{Drifts: []configdrift.Drift{{
		Field: "review.reviewers.autoscale.max", Live: "1", Persisted: "5",
		Layer: "dashboard-overlay", Path: "/data/hive.yaml.dashboard",
	}}})
	health := s.healthSummaryFor(status, true)
	raw, err := json.Marshal(health)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"name":"config_drift:review.reviewers.autoscale.max"`) ||
		!strings.Contains(string(raw), `"status":"warn"`) ||
		!strings.Contains(string(raw), `persisted 5 (dashboard-overlay)`) {
		t.Errorf("deep health missing the config drift row: %s", raw)
	}

	configdrift.Replace(configdrift.Snapshot{Unknown: true, Detail: "reading persisted config: gone"})
	health = s.healthSummaryFor(status, true)
	raw, _ = json.Marshal(health)
	if !strings.Contains(string(raw), `"name":"config_drift"`) || !strings.Contains(string(raw), `"status":"unknown"`) {
		t.Errorf("deep health missing the unknown config drift row: %s", raw)
	}

	configdrift.Replace(configdrift.Snapshot{})
	health = s.healthSummaryFor(status, true)
	raw, _ = json.Marshal(health)
	if strings.Contains(string(raw), "config_drift") {
		t.Errorf("a clean pass must leave no config_drift rows: %s", raw)
	}
}
