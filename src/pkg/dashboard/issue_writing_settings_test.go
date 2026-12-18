package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/scheduler"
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

// The General tab renders the switch as a toggle with its YAML key, its help,
// and under it the reminder and the issue-writing agents, whether the switch
// is on or off.
func TestWriteForFloorTierToggleIsRendered(t *testing.T) {
	html := indexHTML(t)
	if !strings.Contains(extractJSFunction(t, html, "renderGovGeneral"), "renderGovWriteForFloorTier(genAdv)") {
		t.Fatal("the General tab does not render the write_for_floor_tier toggle")
	}
	body := extractJSFunction(t, html, "renderGovWriteForFloorTier")
	for _, want := range []string{
		"Write contributor issues for the weakest model contributors use",
		"yamlHint('issues.write_for_floor_tier')",
		`data-action="toggleWriteForFloorTier"`,
		"genAdv.write_for_floor_tier",
		"never changes who may take an issue",
		"never blocks or drops an issue",
		"issueWritersHtml(genAdv.write_for_floor_tier_writers)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("renderGovWriteForFloorTier is missing %q", want)
		}
	}
	// The writers line is rendered outside the on/off branch: it does not
	// depend on the switch.
	if strings.Contains(body, "on ? issueWritersHtml") || strings.Contains(body, "on && issueWritersHtml") {
		t.Error("the issue writers must be shown whether the switch is on or off")
	}
	for _, bad := range []string{"T1", "T2", "T3", "tier", "standby", "floor"} {
		if strings.Contains(strings.NewReplacer("write_for_floor_tier", "", "WriteForFloorTier", "").Replace(body), bad) {
			t.Errorf("the toggle still says %q", bad)
		}
	}
	writers := extractJSFunction(t, html, "issueWritersHtml")
	for _, want := range []string{
		"The resident agents that write issues should run stronger models than your contributors.",
		"Issue writers: ",
		"w.agent", "w.backend", "w.model",
	} {
		if !strings.Contains(writers, want) {
			t.Errorf("issueWritersHtml is missing %q", want)
		}
	}
	if !strings.Contains(html, "async function toggleWriteForFloorTier(el)") {
		t.Error("index.html has no toggleWriteForFloorTier handler")
	}
}

// writeTaskRunLog writes lines as the contributor task-run log the run
// statistics read, and points the server at it.
func writeTaskRunLog(t *testing.T, s *Server, lines []string) {
	t.Helper()
	dir := t.TempDir()
	s.contributorsDir = dir
	logPath := filepath.Join(dir, taskRunLogFileName)
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The same resolution the run-stats endpoints use: the hub's log file
	// when a hub is wired, else the contributors dir.
	if s.contributeHub != nil {
		orig := s.contributeHub.taskRunLogFile
		s.contributeHub.taskRunLogFile = logPath
		t.Cleanup(func() { s.contributeHub.taskRunLogFile = orig })
	}
}

func taskRunLine(at time.Time, backend, model, effort, outcome string, verified bool) string {
	rec := map[string]any{"ts": at.UTC().Format(time.RFC3339), "task_id": "t", "username": "u", "backend": backend, "model": model, "outcome": outcome}
	if effort != "" {
		rec["effort"] = effort
	}
	if verified {
		rec["pr_verified"] = true
	}
	b, _ := json.Marshal(rec)
	return string(b)
}

// The model list is the distinct backend/model/effort configurations
// contributors ran in task mode inside the window, from the task-run log,
// with the run-stats computation's runs, verified-PR share and failure rate,
// in a fixed order. Ranking and the cap are pkg/issuewriting's.
func TestContributorModelUseFromTheRunLog(t *testing.T) {
	s, _ := apiServer(t)
	now := time.Now().UTC()
	hour := time.Hour
	lines := []string{
		// claude/big-model high: 4 runs, 3 verified, 1 failed.
		taskRunLine(now.Add(-hour), "claude", "big-model", "high", "completed", true),
		taskRunLine(now.Add(-2*hour), "claude", "big-model", "high", "completed", true),
		taskRunLine(now.Add(-3*hour), "claude", "Big-Model", "HIGH", "completed", true),
		taskRunLine(now.Add(-4*hour), "claude", "big-model", "high", "failed", false),
		// The same model at another effort is its own configuration.
		taskRunLine(now.Add(-hour), "claude", "big-model", "low", "failed", false),
		// codex/small-model: 2 runs inside the window, one outside it.
		taskRunLine(now.Add(-hour), "codex", "small-model", "", "completed", false),
		taskRunLine(now.Add(-5*hour), "codex", "small-model", "", "failed", false),
		taskRunLine(now.Add(-40*24*hour), "codex", "small-model", "", "completed", true),
		// Only outside the window: not listed.
		taskRunLine(now.Add(-31*24*hour), "codex", "old-model", "", "completed", true),
		// No model: skipped, as the run-stats reader skips it.
		taskRunLine(now.Add(-hour), "codex", "", "", "completed", true),
		"not json",
	}
	// A role-mode run is a contributor acting as a resident role, not one
	// picking up an issue: not counted.
	role, _ := json.Marshal(map[string]any{"ts": now.Add(-hour).Format(time.RFC3339), "task_id": "r", "username": "u", "backend": "codex", "model": "role-model", "role": "quality", "outcome": "completed"})
	lines = append(lines, string(role))
	writeTaskRunLog(t, s, lines)

	got, err := s.ContributorModelUse(30*24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("models = %+v, want the three task-mode configurations inside the window", got)
	}
	// Sorted by backend, model, effort.
	high, low, small := got[0], got[1], got[2]
	if high.Backend != "claude" || !strings.EqualFold(high.Model, "big-model") || !strings.EqualFold(high.Effort, "high") || high.Runs != 4 {
		t.Fatalf("first = %+v, want claude/big-model high with 4 runs", high)
	}
	if high.VerifiedPRShare != 0.75 || high.FailureRate != 0.25 {
		t.Fatalf("big-model rates = %v verified, %v failed; want 0.75 and 0.25", high.VerifiedPRShare, high.FailureRate)
	}
	if low.Effort != "low" || low.Runs != 1 || low.FailureRate != 1 {
		t.Fatalf("second = %+v, want claude/big-model low with 1 failed run", low)
	}
	if small.Model != "small-model" || small.Runs != 2 || small.VerifiedPRShare != 0 || small.FailureRate != 0.5 {
		t.Fatalf("third = %+v, want codex/small-model with 2 runs, 0 verified, half failed", small)
	}
	for _, m := range got {
		if m.Model == "old-model" || m.Model == "role-model" {
			t.Fatalf("%s must not be listed", m.Model)
		}
	}
	again, _ := s.ContributorModelUse(30*24*time.Hour, now)
	for i := range got {
		if got[i] != again[i] {
			t.Fatalf("order is not deterministic at %d: %+v vs %+v", i, got[i], again[i])
		}
	}

	// No log: no models and no error, a genuine zero-run window.
	s.contributorsDir = t.TempDir()
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = filepath.Join(s.contributorsDir, taskRunLogFileName)
	}
	if got, err := s.ContributorModelUse(30*24*time.Hour, now); err != nil || len(got) != 0 {
		t.Fatalf("no log: %+v, %v", got, err)
	}
	// An unreadable log is an error, so the caller can say the list is unknown.
	unreadable := filepath.Join(s.contributorsDir, taskRunLogFileName)
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ContributorModelUse(30*24*time.Hour, now); err == nil {
		t.Fatal("an unreadable log must be an error, not an empty list")
	}
}

// The general-advanced GET carries the issue-writing agents from the
// scheduler, with each one's current backend and model, whether the switch is
// on or off.
func TestGeneralAdvancedListsTheIssueWriters(t *testing.T) {
	s, deps := apiServer(t)
	// With a real scheduler: scanner's kick template renders
	// ${WRITING_GUIDE}, so it is an issue writer, on the runtime's
	// backend and model.
	agent := deps.Config.Agents["scanner"]
	agent.KickTemplate = "scanner-full.md"
	deps.Config.Agents["scanner"] = agent
	deps.Scheduler = scheduler.New(deps.Config, slog.New(slog.DiscardHandler))

	for _, on := range []bool{false, true} {
		deps.Config.Issues.WriteForFloorTier = on
		got := decodeJSON(t, doOwnerGet(s, generalAdvancedPath))
		writers, ok := got["write_for_floor_tier_writers"].([]any)
		if !ok || len(writers) != 1 {
			t.Fatalf("switch %v: write_for_floor_tier_writers = %#v, want scanner", on, got["write_for_floor_tier_writers"])
		}
		w, _ := writers[0].(map[string]any)
		if w["agent"] != "scanner" || w["backend"] != "claude" || w["model"] != "sonnet" {
			t.Fatalf("switch %v: writer = %#v, want scanner on claude/sonnet", on, w)
		}
	}

	// A scheduler that cannot list writers: an empty list, never null.
	deps.Scheduler = nil
	got := decodeJSON(t, doOwnerGet(s, generalAdvancedPath))
	if writers, ok := got["write_for_floor_tier_writers"].([]any); !ok || len(writers) != 0 {
		t.Fatalf("no scheduler: write_for_floor_tier_writers = %#v, want []", got["write_for_floor_tier_writers"])
	}
}
