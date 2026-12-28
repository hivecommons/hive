package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/tokens"
)

// Tests for GET/PUT /api/config/tokens/source (#26111). Before this endpoint
// tokens.source could only be edited in hive.yaml and was read once at boot,
// so switching the report-only ccusage parallel run on meant a hand edit and
// a restart.

// tokensSourceTestServer is a server with a writable config file and a token
// collector whose claude sessions directory has the layout ccusage follows.
func tokensSourceTestServer(t *testing.T) (*Server, *tokens.Collector) {
	t.Helper()
	s := newFullServer(t)
	if s.deps.Config.SourcePath == "" {
		s.deps.Config.SourcePath = filepath.Join(t.TempDir(), "hive.yaml")
	}
	c := newTokensSourceTestCollector(t)
	s.deps.Tokens = c
	return s, c
}

func newTokensSourceTestCollector(t *testing.T) *tokens.Collector {
	t.Helper()
	sessions := filepath.Join(t.TempDir(), ".claude", "projects")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	c := tokens.NewCollector(t.TempDir(), nil)
	c.SetClaudeSessionsDir(sessions)
	return c
}

func decodeTokensSource(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode tokens.source response: %v: %s", err, rec.Body.String())
	}
	return out
}

// savedTokensSource reads tokens.source back from the config file the save
// wrote, the way a boot would parse it.
func savedTokensSource(t *testing.T, s *Server) config.TokensConfig {
	t.Helper()
	data, err := os.ReadFile(s.deps.Config.SourcePath)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	var loaded config.Config
	if err := yaml.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("parse saved config: %v", err)
	}
	if err := loaded.Tokens.ValidateSource(); err != nil {
		t.Fatalf("saved tokens.source does not validate at boot: %v", err)
	}
	return loaded.Tokens
}

var tokensSourceHybridBody = map[string]any{
	"mode":          "hybrid",
	"backends":      []string{"claude", "copilot"},
	"parallel_diff": []string{"claude", "copilot"},
}

// A PUT is echoed by the next GET, written to the config file, and the file
// applied as at boot switches the parallel run on in a fresh collector.
func TestTokensSourceSettingsRoundTrip(t *testing.T) {
	s, _ := tokensSourceTestServer(t)

	rec := doOwnerGet(s, tokensSourceConfigPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got := decodeTokensSource(t, rec)
	if got["mode"] != config.TokenSourceModeCurrent || got["parallel_run_active"] != false || got["report_only"] != true {
		t.Fatalf("defaults wrong: %+v", got)
	}

	rec = doPut(s, tokensSourceConfigPath, tokensSourceHybridBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	for name, resp := range map[string]map[string]any{
		"PUT response": decodeTokensSource(t, rec),
		"GET after":    decodeTokensSource(t, doOwnerGet(s, tokensSourceConfigPath)),
	} {
		cc, _ := resp["ccusage"].(map[string]any)
		if resp["mode"] != config.TokenSourceModeHybrid || resp["parallel_run_active"] != true {
			t.Fatalf("%s: mode or active wrong: %+v", name, resp)
		}
		// The bundled binary is filled in; the caller never named one.
		if cc["path"] != config.BundledCCUsagePath || cc["version"] != config.PinnedCCUsageVersion {
			t.Fatalf("%s: path/version = %v / %v", name, cc["path"], cc["version"])
		}
		if !reflect.DeepEqual(cc["backends"], []any{"claude", "copilot"}) || !reflect.DeepEqual(cc["parallel_diff"], []any{"claude", "copilot"}) {
			t.Fatalf("%s: lists wrong: %+v", name, cc)
		}
		if cc["timeout_seconds_effective"] != float64(config.DefaultCCUsageTimeoutSeconds) || cc["max_output_mib_effective"] != float64(config.DefaultCCUsageMaxOutputMiB) {
			t.Fatalf("%s: effective limits wrong: %+v", name, cc)
		}
	}

	saved := savedTokensSource(t, s)
	if saved.SourceMode() != config.TokenSourceModeHybrid || saved.Source == nil ||
		saved.Source.CCUsage.Path != config.BundledCCUsagePath || saved.Source.CCUsage.Version != config.PinnedCCUsageVersion ||
		!reflect.DeepEqual(saved.Source.CCUsage.Backends, []string{"claude", "copilot"}) ||
		!reflect.DeepEqual(saved.Source.CCUsage.ParallelDiff, []string{"claude", "copilot"}) {
		t.Fatalf("saved block wrong: %+v", saved.Source)
	}
	// Reload as at boot: the same wiring main.go uses, on a fresh collector.
	boot := newTokensSourceTestCollector(t)
	if err := boot.SetSourceDiff(TokenSourceDiffSettings(saved)); err != nil {
		t.Fatalf("boot wiring refused the saved block: %v", err)
	}
	if !boot.SourceDiffEnabled() {
		t.Fatal("a restart on the saved config must run the parallel run")
	}

	rows := s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), auditConfigTokensSource)
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, "mode") || !strings.Contains(rows[0].Detail, "hybrid") {
		t.Fatalf("audit rows = %+v", rows)
	}
	if !auditSensitiveActions[auditConfigTokensSource] {
		t.Fatalf("%s must be a sensitive audit action", auditConfigTokensSource)
	}
}

// The running collector follows a PUT without a restart: on after switching
// the mode on, off again after switching back, and the file agrees each time.
func TestTokensSourceSettingsApplyWithoutRestart(t *testing.T) {
	s, c := tokensSourceTestServer(t)
	if c.SourceDiffEnabled() {
		t.Fatal("the parallel run must start off")
	}
	if rec := doPut(s, tokensSourceConfigPath, tokensSourceHybridBody); rec.Code != http.StatusOK {
		t.Fatalf("PUT hybrid: %d: %s", rec.Code, rec.Body.String())
	}
	if !c.SourceDiffEnabled() {
		t.Fatal("PUT hybrid must switch the parallel run on in the running collector")
	}

	// Only the mode is sent: the lists stay as saved.
	rec := doPut(s, tokensSourceConfigPath, map[string]any{"mode": "current"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT current: %d: %s", rec.Code, rec.Body.String())
	}
	if c.SourceDiffEnabled() || c.SourceDiff() != nil {
		t.Fatal("PUT current must switch the parallel run off and drop its report")
	}
	saved := savedTokensSource(t, s)
	if saved.SourceMode() != config.TokenSourceModeCurrent || len(saved.Source.CCUsage.ParallelDiff) != 2 {
		t.Fatalf("saved block after switching back: %+v", saved.Source)
	}

	// The scan bounds are settings too, and reach the saved block.
	rec = doPut(s, tokensSourceConfigPath, map[string]any{"mode": "hybrid", "timeout_seconds": 300, "max_output_mib": 128})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT limits: %d: %s", rec.Code, rec.Body.String())
	}
	saved = savedTokensSource(t, s)
	if saved.Source.CCUsage.ScanTimeoutSeconds() != 300 || saved.Source.CCUsage.ScanMaxOutputMiB() != 128 || !c.SourceDiffEnabled() {
		t.Fatalf("limits not saved or run not on: %+v", saved.Source.CCUsage)
	}

	// A PUT that changes nothing writes no second audit row.
	before := len(s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), auditConfigTokensSource))
	if rec := doPut(s, tokensSourceConfigPath, map[string]any{"mode": "hybrid"}); rec.Code != http.StatusOK {
		t.Fatalf("no-op PUT: %d", rec.Code)
	}
	if after := len(s.audit.RecentWithPrefixSince(time.Now().Add(-time.Minute), auditConfigTokensSource)); after != before {
		t.Fatalf("a no-op PUT wrote an audit row: %d -> %d", before, after)
	}
}

// An unknown field is refused by name and nothing changes. The binary path
// and version are deliberately not fields: a caller cannot name a program.
func TestTokensSourceSettingsRejectsUnknownFields(t *testing.T) {
	for _, field := range []string{"path", "version", "offline", "ccusage"} {
		t.Run(field, func(t *testing.T) {
			s, c := tokensSourceTestServer(t)
			rec := doPut(s, tokensSourceConfigPath, map[string]any{"mode": "hybrid", "backends": []string{"claude"}, field: "/tmp/other"})
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `\"`+field+`\"`) && !strings.Contains(rec.Body.String(), `"`+field+`"`) {
				t.Fatalf("the refusal must name the field %q: %s", field, rec.Body.String())
			}
			if s.deps.Config.Tokens.Source != nil || c.SourceDiffEnabled() {
				t.Fatal("a refused body must change nothing")
			}
		})
	}
}

func TestTokensSourceSettingsValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		body map[string]any
		want string
	}{
		"unknown mode":           {map[string]any{"mode": "auto"}, "mode"},
		"backend without reader": {map[string]any{"mode": "hybrid", "backends": []string{"bob"}}, "bob"},
		"diff not in backends":   {map[string]any{"mode": "hybrid", "backends": []string{"claude"}, "parallel_diff": []string{"copilot"}}, "parallel_diff"},
		"diff checked when off":  {map[string]any{"mode": "current", "backends": []string{"claude"}, "parallel_diff": []string{"copilot"}}, "parallel_diff"},
		"on with no backends":    {map[string]any{"mode": "ccusage"}, "backends"},
		"timeout too long":       {map[string]any{"timeout_seconds": config.MaxCCUsageTimeoutSeconds + 1}, "timeout_seconds"},
		"negative output bound":  {map[string]any{"max_output_mib": -1}, "max_output_mib"},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := tokensSourceTestServer(t)
			rec := doPut(s, tokensSourceConfigPath, tc.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("expected 400 naming %q, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			if s.deps.Config.Tokens.Source != nil || c.SourceDiffEnabled() {
				t.Fatal("a refused body must change nothing")
			}
		})
	}
}

func TestTokensSourceSettingsOwnerOnly(t *testing.T) {
	s, c := tokensSourceTestServer(t)
	if rec := doPutNoRole(s, tokensSourceConfigPath, `{"mode":"hybrid","backends":["claude"],"parallel_diff":["claude"]}`); rec.Code != http.StatusForbidden {
		t.Fatalf("PUT without the owner role: expected 403, got %d", rec.Code)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tokensSourceConfigPath, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET without the owner role: expected 403, got %d", rec.Code)
	}
	if s.deps.Config.Tokens.Source != nil || c.SourceDiffEnabled() {
		t.Fatal("a refused request must change nothing")
	}
}

// A save that fails leaves the config and the running collector as they were.
func TestTokensSourceSettingsSaveFailureChangesNothing(t *testing.T) {
	s, c := tokensSourceTestServer(t)
	s.deps.Config.SourcePath = ""
	rec := doPut(s, tokensSourceConfigPath, tokensSourceHybridBody)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for a hive with no writable config, got %d: %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Tokens.Source != nil || c.SourceDiffEnabled() {
		t.Fatal("a failed save must roll the change back")
	}
}

// The governor config read carries the block for the Settings dialog.
func TestGovernorConfigCarriesTokensSource(t *testing.T) {
	s, _ := tokensSourceTestServer(t)
	rec := doOwnerGet(s, "/api/config/governor")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config/governor: %d", rec.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	ts, ok := out["tokens_source"].(map[string]any)
	if !ok || ts["mode"] != config.TokenSourceModeCurrent {
		t.Fatalf("tokens_source section = %+v", out["tokens_source"])
	}
}

// The Budget tab carries the control, and its save body sends only what was
// edited, with lists split on commas and an emptied number meaning default.
func TestTokensSourceSettingsControl(t *testing.T) {
	html := indexHTML(t)
	section := extractJSFunction(t, html, "renderGovTokenSourceSection")
	for _, want := range []string{
		"yamlHint('tokens.source.mode')",
		"yamlHint('tokens.source.ccusage.backends[]')",
		"yamlHint('tokens.source.ccusage.parallel_diff[]')",
		"yamlHint('tokens.source.ccusage.timeout_seconds')",
		"yamlHint('tokens.source.ccusage.max_output_mib')",
		`data-ux-tier="advanced" data-change-action="markDirty" data-arg0="tokens-source" data-arg1="mode"`,
	} {
		if !strings.Contains(section, want) {
			t.Fatalf("Settings, Budget, Token usage source has no %q", want)
		}
	}
	if !strings.Contains(html, "renderGovTokenSourceSection(d.tokens_source || {})") {
		t.Fatal("the Budget tab does not render the token usage source section")
	}
	if !strings.Contains(html, "section === 'tokens-source'") || !strings.Contains(html, "'/api/config/tokens/source'") {
		t.Fatal("saveConfig has no tokens-source branch for /api/config/tokens/source")
	}
	runNodeScript(t, "const assert = require('node:assert/strict');\n"+jsFunc(t, html, "tokensSourceSaveBody")+`
assert.deepEqual(tokensSourceSaveBody({ mode: 'current' }), { mode: 'current' });
assert.deepEqual(
  tokensSourceSaveBody({ mode: 'hybrid', backends: 'claude, copilot,', parallel_diff: ' claude ', timeout_seconds: '', max_output_mib: '128' }),
  { mode: 'hybrid', backends: ['claude', 'copilot'], parallel_diff: ['claude'], timeout_seconds: 0, max_output_mib: 128 });
assert.deepEqual(tokensSourceSaveBody({ parallel_diff: '' }), { parallel_diff: [] });
assert.deepEqual(tokensSourceSaveBody({}), {});
`)
}
