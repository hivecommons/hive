package dashboard

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/standby"
	"gopkg.in/yaml.v3"
)

// issues.write_for_floor_tier defaults off and round-trips through the
// general-advanced GET and PUT (the endpoint the General tab toggle and the
// admin MCP's governor.general_settings both use) and hive.yaml.
func TestWriteForFloorTierSettingRoundTrips(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.SourcePath = filepath.Join(t.TempDir(), "hive.yaml")

	got := decodeJSON(t, doOwnerGet(s, generalAdvancedPath))
	if v, ok := got["write_for_floor_tier"].(bool); !ok || v {
		t.Fatalf("default write_for_floor_tier = %v (present %v), want false", got["write_for_floor_tier"], ok)
	}

	if rec := doPutRaw(s, generalAdvancedPath, `{"write_for_floor_tier": "yes"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a non-boolean write_for_floor_tier: status = %d, want 400", rec.Code)
	}
	if deps.Config.Issues.WriteForFloorTier {
		t.Fatal("a rejected PUT turned the switch on")
	}

	rec := doPut(s, generalAdvancedPath, map[string]any{"write_for_floor_tier": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	if !deps.Config.Issues.WriteForFloorTier {
		t.Fatal("PUT did not turn issues.write_for_floor_tier on")
	}
	if resp := decodeJSON(t, rec); resp["write_for_floor_tier"] != true {
		t.Fatalf("PUT response write_for_floor_tier = %v", resp["write_for_floor_tier"])
	}
	if got := decodeJSON(t, doOwnerGet(s, generalAdvancedPath)); got["write_for_floor_tier"] != true {
		t.Fatalf("GET after PUT write_for_floor_tier = %v", got["write_for_floor_tier"])
	}
	data, err := os.ReadFile(deps.Config.SourcePath)
	if err != nil {
		t.Fatalf("hive.yaml not written: %v", err)
	}
	var saved config.Config
	if err := yaml.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.Issues.WriteForFloorTier {
		t.Fatalf("hive.yaml does not carry issues.write_for_floor_tier:\n%s", data)
	}

	// A PUT that does not name it leaves it alone.
	if rec := doPut(s, generalAdvancedPath, map[string]any{"eval_interval_s": 120}); rec.Code != http.StatusOK {
		t.Fatalf("PUT eval_interval_s: %d", rec.Code)
	}
	if !deps.Config.Issues.WriteForFloorTier {
		t.Fatal("an unrelated PUT changed issues.write_for_floor_tier")
	}
	if rec := doPut(s, generalAdvancedPath, map[string]any{"write_for_floor_tier": false}); rec.Code != http.StatusOK || deps.Config.Issues.WriteForFloorTier {
		t.Fatalf("PUT false did not turn the switch off: %d", rec.Code)
	}
}

// The General tab renders the switch as a toggle with its YAML key and help.
func TestWriteForFloorTierToggleIsRendered(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(extractJSFunction(t, html, "renderGovGeneral"), "renderGovWriteForFloorTier(genAdv)") {
		t.Fatal("the General tab does not render the write_for_floor_tier toggle")
	}
	body := extractJSFunction(t, html, "renderGovWriteForFloorTier")
	for _, want := range []string{
		"yamlHint('issues.write_for_floor_tier')",
		`data-action="toggleWriteForFloorTier"`,
		"genAdv.write_for_floor_tier",
		"never changes who may take an issue",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("renderGovGeneral is missing %q", want)
		}
	}
	if !strings.Contains(html, "async function toggleWriteForFloorTier(el)") {
		t.Error("index.html has no toggleWriteForFloorTier handler")
	}
}

// The observation source reads the contributor task-run log, maps each run's
// whole configuration through hub.standby_model_tiers, and keeps the run time.
func TestContributorTierObservationsMapRunsToTiers(t *testing.T) {
	s, deps := apiServer(t)
	dir := t.TempDir()
	s.contributorsDir = dir
	deps.Config.Hub.StandbyModelTiers = []config.StandbyModelTier{
		{Backend: "claude", Model: "big-model", ReasoningEffort: "high", Tier: "T1"},
		{Backend: "codex", Model: "small-model", Tier: "T3"},
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	lines := strings.Join([]string{
		`{"ts":"` + now.Add(-time.Hour).Format(time.RFC3339) + `","task_id":"a","username":"u1","backend":"claude","model":"big-model","effort":"high","outcome":"completed"}`,
		`{"ts":"` + now.Add(-2*time.Hour).Format(time.RFC3339) + `","task_id":"b","username":"u2","backend":"codex","model":"small-model","outcome":"failed"}`,
		`{"ts":"` + now.Add(-3*time.Hour).Format(time.RFC3339) + `","task_id":"c","username":"u3","backend":"codex","model":"unmapped","outcome":"completed"}`,
		`{"ts":"` + now.Add(-60*24*time.Hour).Format(time.RFC3339) + `","task_id":"d","username":"u4","backend":"codex","model":"small-model","outcome":"completed"}`,
		`not json`,
	}, "\n") + "\n"
	logPath := filepath.Join(dir, taskRunLogFileName)
	if err := os.WriteFile(logPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	// The same resolution the run-stats endpoints use: the hub's log file
	// when a hub is wired, else the contributors dir.
	if s.contributeHub != nil {
		orig := s.contributeHub.taskRunLogFile
		s.contributeHub.taskRunLogFile = logPath
		t.Cleanup(func() { s.contributeHub.taskRunLogFile = orig })
	}
	obs := s.ContributorTierObservations(30*24*time.Hour, now)
	if len(obs) != 3 {
		t.Fatalf("observations = %+v, want the three runs inside the window", obs)
	}
	if obs[0].Tier != standby.T1 || obs[1].Tier != standby.T3 || obs[2].Tier != standby.TierUnknown {
		t.Fatalf("tiers = %s, %s, %s, want T1, T3, unknown", obs[0].Tier, obs[1].Tier, obs[2].Tier)
	}
	if !obs[0].At.Equal(now.Add(-time.Hour)) {
		t.Fatalf("run time = %v", obs[0].At)
	}
	// The unmapped run means the weakest model seen is unknown: T3.
	if got := standby.WritingTarget(obs, standby.TierUnknown, now, 0); got != standby.T3 {
		t.Fatalf("WritingTarget over the log = %s, want T3", got)
	}
	// Without it, the weakest mapped run decides.
	if got := standby.WritingTarget(obs[:1], standby.TierUnknown, now, 0); got != standby.T1 {
		t.Fatalf("WritingTarget over the T1 run = %s, want T1", got)
	}
}
