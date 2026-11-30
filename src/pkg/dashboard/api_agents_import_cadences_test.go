package dashboard

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// importedCadenceAgent is the agent the definitions below create.
const importedCadenceAgent = "nightly-docs"

// cadenceDefinition is an AgentDefinition for importedCadenceAgent whose
// spec.cadences block is the given YAML (already indented under cadences).
func cadenceDefinition(cadences string) string {
	return "apiVersion: hive.kubestellar.io/v1\nkind: " + exportKind + `
metadata:
  name: ` + importedCadenceAgent + `
spec:
  backend: claude
  model: sonnet
  role: worker
  promptTemplate: "Write the nightly docs."
  cadences:
` + cadences
}

func importDefinition(t *testing.T, s *Server, content string, preview bool) (int, string) {
	t.Helper()
	rec := doPost(s, "/api/agents/import", map[string]any{"source": "paste", "content": content, "preview": preview})
	return rec.Code, rec.Body.String()
}

// governorCadences returns agent's cadence in every mode that has one.
func governorCadences(cfg *config.Config, agent string) map[string]config.Cadence {
	out := map[string]config.Cadence{}
	for mode, mc := range cfg.Governor.Modes {
		if c, ok := mc.Cadences[agent]; ok {
			out[mode] = c
		}
	}
	return out
}

func assertImportedCadences(t *testing.T, stage string, cfg *config.Config, want map[string]config.Cadence) {
	t.Helper()
	if _, ok := cfg.Agents[importedCadenceAgent]; !ok {
		t.Fatalf("%s: agent %s missing", stage, importedCadenceAgent)
	}
	if got := governorCadences(cfg, importedCadenceAgent); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: cadences = %v, want %v", stage, got, want)
	}
	for mode := range want {
		if !cfg.Governor.CadenceIsOperatorOwned(mode, importedCadenceAgent) {
			t.Fatalf("%s: %s cadence is not operator-owned, so a pack apply could reset it", stage, mode)
		}
	}
}

// hivecommons/hive#20599: an imported definition's cadences were parsed and
// then dropped. They must reach the live config and survive the import's own
// save, a reload from disk, a later save of the reloaded config, and a
// further reload.
func TestAgentImport_CadencesSurviveSaveAndReload(t *testing.T) {
	s := newFullServerWithAgents(t)
	cfg := s.deps.Config
	content := cadenceDefinition(`    idle: 30m
    quiet: "off"
    busy:
      times: ["09:00", "17:30"]
      days: [mon, fri]
      tz: UTC
`)
	if code, body := importDefinition(t, s, content, false); code != http.StatusOK {
		t.Fatalf("import: status %d: %s", code, body)
	}

	want := governorCadences(cfg, importedCadenceAgent)
	if len(want) != 3 || want["idle"] != "30m" || want["quiet"] != "off" || want["busy"].Mode() != config.CadenceModeTimes {
		t.Fatalf("live cadences after import = %v, want idle 30m, quiet off and a busy times schedule", want)
	}
	assertImportedCadences(t, "after import", cfg, want)
	if _, ok := cfg.Governor.Modes["surge"].Cadences[importedCadenceAgent]; ok {
		t.Fatal("import added a cadence for a mode the definition did not declare")
	}
	if cfg.Governor.Modes["idle"].Cadences["scanner"] != "15m" {
		t.Fatal("import changed another agent's cadence")
	}
	if _, err := os.Stat(filepath.Join(cfg.Data.AgentsDir, importedCadenceAgent+".yaml")); err != nil {
		t.Fatalf("agent overlay file not written: %v", err)
	}

	reloaded, err := config.Load(cfg.SourcePath)
	if err != nil {
		t.Fatalf("reload after import: %v", err)
	}
	assertImportedCadences(t, "after reload", reloaded, want)

	// A later dashboard save of an unrelated setting goes through the same
	// whole-config save and must carry the imported cadences along.
	if rec := doPut(s, "/api/config/agent/scanner/cadences", map[string]any{"idle": "20m"}); rec.Code != http.StatusOK {
		t.Fatalf("second save: status %d: %s", rec.Code, rec.Body.String())
	}
	reloaded, err = config.Load(cfg.SourcePath)
	if err != nil {
		t.Fatalf("reload after second save: %v", err)
	}
	assertImportedCadences(t, "after second save", reloaded, want)

	// A restarted hive saves from the config it loaded.
	if err := reloaded.Save(); err != nil {
		t.Fatalf("save of reloaded config: %v", err)
	}
	again, err := config.Load(cfg.SourcePath)
	if err != nil {
		t.Fatalf("reload after restart save: %v", err)
	}
	assertImportedCadences(t, "after restart and save", again, want)
}

// A definition without cadences imports as before and adds none.
func TestAgentImport_NoCadencesAddsNone(t *testing.T) {
	s := newFullServerWithAgents(t)
	content := strings.TrimSuffix(cadenceDefinition(""), "  cadences:\n")
	if code, body := importDefinition(t, s, content, false); code != http.StatusOK {
		t.Fatalf("import: status %d: %s", code, body)
	}
	if got := governorCadences(s.deps.Config, importedCadenceAgent); len(got) != 0 {
		t.Fatalf("cadences = %v, want none", got)
	}
}

// governorSnapshot deep-copies the governor fields an import may change.
func governorSnapshot(cfg *config.Config) (map[string]map[string]config.Cadence, map[string]map[string]string) {
	modes := map[string]map[string]config.Cadence{}
	for name, mc := range cfg.Governor.Modes {
		modes[name] = maps.Clone(mc.Cadences)
	}
	return modes, cloneCadenceOwners(cfg.Governor.CadenceOwners)
}

func assertImportLeftNothing(t *testing.T, s *Server, modes map[string]map[string]config.Cadence, owners map[string]map[string]string) {
	t.Helper()
	cfg := s.deps.Config
	if _, ok := cfg.Agents[importedCadenceAgent]; ok {
		t.Fatal("refused import left the agent in the live config")
	}
	if gotModes, gotOwners := governorSnapshot(cfg); !reflect.DeepEqual(gotModes, modes) || !reflect.DeepEqual(gotOwners, owners) {
		t.Fatalf("refused import changed governor cadences:\n modes  %v -> %v\n owners %v -> %v", modes, gotModes, owners, gotOwners)
	}
	if _, err := os.Stat(filepath.Join(cfg.Data.AgentsDir, importedCadenceAgent+".yaml")); err == nil {
		t.Fatal("refused import left an agent overlay file")
	}
}

// Invalid cadences are refused, at preview and at import, before anything is
// written.
func TestAgentImport_InvalidCadencesRefused(t *testing.T) {
	cases := map[string]string{
		"unknown mode":        "    idle: 30m\n    sometimes: 1h\n",
		"not a duration":      "    idle: banana\n",
		"negative duration":   "    idle: -5m\n",
		"empty interval":      "    idle: \"\"\n",
		"times without tz":    "    busy:\n      times: [\"09:00\"]\n",
		"bad cron":            "    busy:\n      cron: \"not cron\"\n      tz: UTC\n",
		"two schedule shapes": "    busy:\n      interval: 1h\n      cron: \"0 9 * * *\"\n      tz: UTC\n",
	}
	for name, cadences := range cases {
		t.Run(name, func(t *testing.T) {
			s := newFullServerWithAgents(t)
			modes, owners := governorSnapshot(s.deps.Config)
			content := cadenceDefinition(cadences)
			for _, preview := range []bool{true, false} {
				if code, body := importDefinition(t, s, content, preview); code != http.StatusBadRequest {
					t.Fatalf("preview=%v: status %d, want 400: %s", preview, code, body)
				}
			}
			assertImportLeftNothing(t, s, modes, owners)
			if _, err := os.Stat(s.deps.Config.SourcePath); !os.IsNotExist(err) {
				t.Fatalf("refused import wrote the config file (stat err %v)", err)
			}
		})
	}
}

// An agent deleted and imported again under the same name must not keep the
// operator-owned cadences the earlier agent had in modes the new definition
// does not declare.
func TestAgentImport_ReimportDropsStaleOwnedCadences(t *testing.T) {
	s := newFullServerWithAgents(t)
	gov := &s.deps.Config.Governor
	surge := gov.Modes["surge"]
	surge.Cadences[importedCadenceAgent] = "1m"
	gov.Modes["surge"] = surge
	gov.ClaimCadenceOwnership("surge", importedCadenceAgent)

	if code, body := importDefinition(t, s, cadenceDefinition("    idle: 30m\n"), false); code != http.StatusOK {
		t.Fatalf("import: status %d: %s", code, body)
	}
	assertImportedCadences(t, "after re-import", s.deps.Config, map[string]config.Cadence{"idle": "30m"})
	if gov.CadenceIsOperatorOwned("surge", importedCadenceAgent) {
		t.Fatal("stale surge cadence is still operator-owned")
	}
	reloaded, err := config.Load(s.deps.Config.SourcePath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, ok := reloaded.Governor.Modes["surge"].Cadences[importedCadenceAgent]; ok {
		t.Fatal("stale surge cadence was saved")
	}
}

// Preview gives the same answer as the import on a hive with no config
// source.
func TestAgentImport_PreviewRefusesCadencesWithoutConfigSource(t *testing.T) {
	s := newFullServerWithAgents(t)
	s.deps.Config.SourcePath = ""
	if code, body := importDefinition(t, s, cadenceDefinition("    idle: 30m\n"), true); code != http.StatusConflict {
		t.Fatalf("preview: status %d, want 409: %s", code, body)
	}
}

// When the config cannot be saved, the import fails and leaves no agent, no
// overlay file and no cadences behind.
func TestAgentImport_CadenceSaveFailureLeavesNothing(t *testing.T) {
	failures := []struct {
		name  string
		setup func(*testing.T, *config.Config)
		want  int
	}{
		{"no source path", func(_ *testing.T, cfg *config.Config) { cfg.SourcePath = "" }, http.StatusConflict},
		{"write fails", unwritableConfig, http.StatusInternalServerError},
	}
	for _, f := range failures {
		t.Run(f.name, func(t *testing.T) {
			s := newFullServerWithAgents(t)
			f.setup(t, s.deps.Config)
			modes, owners := governorSnapshot(s.deps.Config)
			if code, body := importDefinition(t, s, cadenceDefinition("    idle: 30m\n"), false); code != f.want {
				t.Fatalf("status %d, want %d: %s", code, f.want, body)
			}
			assertImportLeftNothing(t, s, modes, owners)
		})
	}
}

// The agent's overlay file is written after the config save. When that write
// fails, the import undoes the saved agent and cadences, in memory and on
// disk.
func TestAgentImport_OverlayFailureUndoesSavedCadences(t *testing.T) {
	s := newFullServerWithAgents(t)
	cfg := s.deps.Config
	// A regular file where the agents directory should be makes the overlay
	// write fail.
	blocked := filepath.Join(t.TempDir(), "agents")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Data.AgentsDir = filepath.Join(blocked, "sub")
	modes, owners := governorSnapshot(cfg)

	if code, body := importDefinition(t, s, cadenceDefinition("    idle: 30m\n"), false); code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500: %s", code, body)
	}
	assertImportLeftNothing(t, s, modes, owners)

	// The config was saved with the agent and then saved again by the undo.
	// It is read as text: loading it would fail on the blocked agents dir.
	saved, err := os.ReadFile(cfg.SourcePath)
	if err != nil {
		t.Fatalf("config was not saved: %v", err)
	}
	if strings.Contains(string(saved), importedCadenceAgent) {
		t.Fatalf("undone import is still in the saved config:\n%s", saved)
	}
}

func TestValidateDefinitionCadences(t *testing.T) {
	gov := &config.GovernorConfig{Modes: map[string]config.ModeConfig{"idle": {}, "busy": {}}}
	valid := map[string]config.Cadence{
		"idle": "45m",
		"busy": config.CadenceModeContinuous,
	}
	if err := validateDefinitionCadences(gov, valid); err != nil {
		t.Fatalf("valid cadences refused: %v", err)
	}
	for _, paused := range []config.Cadence{"pause", "paused", "off", "0", "on demand"} {
		if err := validateDefinitionCadences(gov, map[string]config.Cadence{"idle": paused}); err != nil {
			t.Fatalf("pause spelling %q refused: %v", paused, err)
		}
	}
	if err := validateDefinitionCadences(gov, nil); err != nil {
		t.Fatalf("no cadences refused: %v", err)
	}
	for _, bad := range []config.Cadence{"soon", "0s", "-1h", ""} {
		if err := validateDefinitionCadences(gov, map[string]config.Cadence{"idle": bad}); err == nil {
			t.Fatalf("interval %q accepted", bad)
		}
	}
	if err := validateDefinitionCadences(gov, map[string]config.Cadence{"surge": "1h"}); err == nil {
		t.Fatal("cadence for an unconfigured mode accepted")
	}
}
