package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func fakeStageEngineStatus() stageengine.Status {
	return stageengine.Status{Mode: "shadow", Derivations: 12, Anomalies: 1, Healed: 3}
}

// governor.labels.stage.engine.mode round-trips through the Labels tab's
// GET/PUT, rejects unknown modes before touching the config, and the tab
// renders a control with the YAML hint and help mark (ADR-0025, PR-E).
func TestGovernorLabelsStageEngineModeRoundTrip(t *testing.T) {
	s := covApiServer(t)
	for _, bad := range []any{"audit", "ON", "off", 7} {
		if rec := doPut(s, "/api/config/governor/labels", map[string]any{"stage_engine_mode": bad}); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v: expected 400, got %d — %s", bad, rec.Code, rec.Body.String())
		}
	}
	if got := s.deps.Config.Governor.Labels.Stage.Engine.Mode; got != "" {
		t.Fatalf("a rejected PUT changed the mode to %q", got)
	}
	rec := doGet(s, "/api/config/governor")
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["stageEngineMode"] != "enforce" {
		t.Fatalf("default stageEngineMode = %v, want enforce", got["stageEngineMode"])
	}
	if rec := doPut(s, "/api/config/governor/labels", map[string]any{"stage_engine_mode": " shadow "}); rec.Code != http.StatusOK {
		t.Fatalf("labels PUT: %d — %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Governor.Labels.Stage.Engine.Mode; got != "shadow" {
		t.Fatalf("mode = %q, want shadow", got)
	}
	rec = doGet(s, "/api/config/governor")
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["stageEngineMode"] != "shadow" {
		t.Fatalf("stageEngineMode after PUT = %v", got["stageEngineMode"])
	}

	html := indexHTML(t)
	labels := extractJSFunction(t, html, "renderGovLabels")
	for _, want := range []string{
		"yamlHint('governor.labels.stage.engine.mode')",
		`id="cfg-stage-engine-mode" data-change-action="markDirty" data-arg0="labels" data-arg1="stage_engine_mode" data-arg-types="s,s,v"`,
		"settingHelpMark('settings', 'labels', 'Central stage engine',",
		"_configState.data.stageEngineMode || 'enforce'",
		"['shadow',", "['enforce',",
	} {
		if !strings.Contains(labels, want) {
			t.Errorf("renderGovLabels lacks %q", want)
		}
	}
	if strings.Contains(labels, "['off',") {
		t.Error("renderGovLabels still offers the retired off mode")
	}
	if !strings.Contains(html, "key: 'governor.labels.stage.engine.mode'") {
		t.Error("settings search index has no entry for governor.labels.stage.engine.mode")
	}
}

// /api/status carries stageEngine{mode,derivations,anomalies,healed} when
// the hive wires a status source, and omits it otherwise.
func TestStatusStageEngineBlock(t *testing.T) {
	s := covApiServer(t)
	s.statusMu.Lock()
	s.status = &StatusPayload{HiveID: "engine-test"}
	s.statusMu.Unlock()

	rec := httptest.NewRecorder()
	s.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var status map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	if _, ok := status["stageEngine"]; ok {
		t.Fatal("stageEngine present without a status source")
	}

	s.deps.StageEngineStatus = fakeStageEngineStatus
	rec = httptest.NewRecorder()
	s.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatal(err)
	}
	eng, ok := status["stageEngine"].(map[string]any)
	if !ok {
		t.Fatalf("stageEngine missing: %s", rec.Body.String())
	}
	for k, want := range map[string]any{"mode": "shadow", "derivations": 12.0, "anomalies": 1.0, "healed": 3.0} {
		if eng[k] != want {
			t.Errorf("stageEngine.%s = %v, want %v", k, eng[k], want)
		}
	}
	for _, gone := range []string{"mismatches", "lastMismatchExamples"} {
		if _, ok := eng[gone]; ok {
			t.Errorf("stageEngine.%s still present; the shadow comparator left with PR-F", gone)
		}
	}
}

// The activity monitor's header carries no engine or anomaly badge
// (hivecommons/hive#28061), and its payload no longer repeats the counts:
// they are on /api/status and /metrics, and the mode is in Settings.
func TestStageTrackerHeaderHasNoEngineBadges(t *testing.T) {
	now := time.Date(2026, 10, 17, 11, 0, 0, 0, time.UTC)
	s, store := stageTrackerFixture(t, now)
	if s.deps == nil {
		s.deps = &Dependencies{}
	}
	s.deps.StageEngineStatus = fakeStageEngineStatus
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	raw, err := json.Marshal(s.buildStageTracker(status, store, now))
	if err != nil {
		t.Fatal(err)
	}
	if containsJSONKey(t, raw, "engine") {
		t.Fatalf("the tracker payload still carries the engine block: %s", raw)
	}

	html := indexHTML(t)
	if want := `</span>${stageTrackerUpdatedHtml(d, nowMs, _stageTrackerPollError, _stageTrackerPollErrorSince)}`; !strings.Contains(html, want) {
		t.Errorf("the header line is not the count followed by the update time: %q", want)
	}
	for _, gone := range []string{"stageTrackerEngineHtml", "ham-engine", "Transition anomalies:"} {
		if strings.Contains(html, gone) {
			t.Errorf("tracker page still carries %q", gone)
		}
	}
}

// /metrics renders every stageengine series (zero when idle) with the
// hive_ prefix and sorted labels.
func TestWriteStageEngineMetrics(t *testing.T) {
	c := stageengine.NewCounters()
	var b strings.Builder
	headers := 0
	writeHeader := func(name, help, typ string) {
		headers++
		if typ != "counter" || help == "" || !strings.HasPrefix(name, "hive_stage_") {
			t.Errorf("header %s %q %s", name, help, typ)
		}
	}
	writeStageEngineMetrics(&b, "h1", writeHeader, c)
	out := b.String()
	if headers != 4 {
		t.Fatalf("headers = %d, want 4", headers)
	}
	for _, want := range []string{
		`hive_stage_derivations_total{hive_id="h1"} 0`,
		`hive_stage_transition_anomaly_total{hive_id="h1"} 0`,
		`hive_stage_writer_writes_total{hive_id="h1"} 0`,
		`hive_stage_duplicate_pills_healed_total{hive_id="h1"} 0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("idle output lacks %q:\n%s", want, out)
		}
	}

	c.Derivation(stagelabels.PRItem, stagelabels.ReviewPending)
	c.TransitionAnomaly(stagelabels.IssueItem, stagelabels.Claimed, stagelabels.Actionable)
	b.Reset()
	writeStageEngineMetrics(&b, "h1", func(string, string, string) {}, c)
	out = b.String()
	for _, want := range []string{
		`hive_stage_derivations_total{hive_id="h1",kind="pr",stage=`,
		`hive_stage_transition_anomaly_total{hive_id="h1",from=`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	b.Reset()
	writeStageEngineMetrics(&b, "h1", writeHeader, nil)
	if b.Len() != 0 {
		t.Fatal("nil counters wrote output")
	}
}
