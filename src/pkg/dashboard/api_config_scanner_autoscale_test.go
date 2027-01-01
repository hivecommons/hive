package dashboard

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// TestScannerConfigGet_ReturnsAutoscaleSection pins the read shape the
// governor bundle and the standalone GET share: {autoscale: {...}}.
func TestScannerConfigGet_ReturnsAutoscaleSection(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Scanner.Autoscale = config.ScannerAutoscaleConfig{
		Enabled: true, Min: 1, Max: 3, TargetBacklogPerScanner: 4, Cooldown: "7m",
	}
	rec := doGet(s, "/api/config/scanner")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET scanner: %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Autoscale config.ScannerAutoscaleConfig `json:"autoscale"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	a := body.Autoscale
	if !a.Enabled || a.Min != 1 || a.Max != 3 || a.TargetBacklogPerScanner != 4 || a.Cooldown != "7m" {
		t.Fatalf("autoscale section = %+v", a)
	}
}

// TestScannerConfigPut_OwnerOnlyAndValidation covers the scanner autoscale
// write path (#21296): owner-gated, validate-before-mutate with errors that
// name the field, max clamped to the fleet replica cap, min <= max, off by
// default, and absent keys untouched.
func TestScannerConfigPut_OwnerOnlyAndValidation(t *testing.T) {
	s := covApiServer(t)
	cfg := s.deps.Config
	cfg.SourcePath = filepath.Join(t.TempDir(), "hive.yaml")

	// Non-owner cannot write, and the refusal leaves config untouched.
	if rec := doPutNoRole(s, "/api/config/scanner", `{"autoscale":{"enabled":true,"max":2}}`); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated PUT scanner: expected 403, got %d", rec.Code)
	}
	if cfg.Scanner.Autoscale.Enabled {
		t.Fatal("refused write still enabled scanner.autoscale")
	}

	// Valid band stores every field.
	if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{
		"enabled": true, "min": 1, "max": 3, "target_backlog_per_scanner": 4,
		"scale_up_cycles": 2, "scale_down_cycles": 6, "cooldown": " 7m ",
		"cpu_per_scanner": 1.5, "mem_per_scanner_mb": 1024,
	}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT valid scanner: %d: %s", rec.Code, rec.Body.String())
	}
	a := cfg.Scanner.Autoscale
	if !a.Enabled || a.Min != 1 || a.Max != 3 || a.TargetBacklogPerScanner != 4 ||
		a.ScaleUpCycles != 2 || a.ScaleDownCycles != 6 || a.Cooldown != "7m" ||
		a.CPUPerScanner != 1.5 || a.MemPerScannerMB != 1024 {
		t.Fatalf("scanner autoscale not stored/normalised: %+v", a)
	}

	// Max is clamped to the fleet replica cap, not refused.
	if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{"max": config.DefaultMaxAgentReplicas + 4}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT over-cap max: %d: %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Scanner.Autoscale.Max; got != config.DefaultMaxAgentReplicas {
		t.Fatalf("max not clamped: %d, want %d", got, config.DefaultMaxAgentReplicas)
	}

	// A raised max_agent_replicas widens the clamp: a max above the default
	// cap but below the configured one is stored verbatim, and one above the
	// configured cap clamps to it.
	cfg.MaxAgentReplicas = config.DefaultMaxAgentReplicas + 3
	if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{"enabled": true, "max": config.DefaultMaxAgentReplicas + 2}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT raised-cap max: %d: %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Scanner.Autoscale.Max; got != config.DefaultMaxAgentReplicas+2 {
		t.Fatalf("raised-cap max = %d, want %d stored verbatim", got, config.DefaultMaxAgentReplicas+2)
	}
	if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{"max": config.DefaultMaxAgentReplicas + 9}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT above-raised-cap max: %d: %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Scanner.Autoscale.Max; got != config.DefaultMaxAgentReplicas+3 {
		t.Fatalf("above-raised-cap max = %d, want the clamp at %d", got, config.DefaultMaxAgentReplicas+3)
	}

	// Absent keys leave the rest of the band alone.
	before := cfg.Scanner.Autoscale
	if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{"target_backlog_per_scanner": 9}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT partial: %d: %s", rec.Code, rec.Body.String())
	}
	if got := cfg.Scanner.Autoscale; got.TargetBacklogPerScanner != 9 || got.Min != before.Min || got.Max != before.Max || got.Cooldown != before.Cooldown {
		t.Fatalf("partial PUT disturbed absent keys: %+v", got)
	}

	// min > max is refused with an explicit reason and mutates nothing.
	snapshot := cfg.Scanner.Autoscale
	if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{"min": 4, "max": 2}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT min>max: expected 400, got %d", rec.Code)
	} else if !strings.Contains(rec.Body.String(), "greater than max") {
		t.Fatalf("PUT min>max error does not name the rule: %s", rec.Body.String())
	}
	if cfg.Scanner.Autoscale != snapshot {
		t.Fatalf("rejected request mutated config: %+v", cfg.Scanner.Autoscale)
	}

	// Negative thresholds and a malformed cooldown are refused.
	for _, bad := range []map[string]any{
		{"min": -1},
		{"target_backlog_per_scanner": -1},
		{"cpu_per_scanner": -0.5},
		{"cooldown": "soon"},
	} {
		if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": bad}); rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT %v: expected 400, got %d", bad, rec.Code)
		}
	}
	if cfg.Scanner.Autoscale != snapshot {
		t.Fatalf("rejected requests mutated config: %+v", cfg.Scanner.Autoscale)
	}

	// Disabled skips band validation (off by default), so the lane can always
	// be turned off even with stale numbers in the form.
	if rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{"enabled": false, "min": 9, "max": 1}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT disabled: %d: %s", rec.Code, rec.Body.String())
	}
	if cfg.Scanner.Autoscale.Enabled {
		t.Fatal("disabled PUT left the lane enabled")
	}
}

func TestScannerConfigPut_SaveFailureRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sourcePath func(*testing.T) string
		wantStatus int
	}{
		{
			name: "no config source",
			sourcePath: func(*testing.T) string {
				return ""
			},
			wantStatus: http.StatusConflict,
		},
		{
			name: "write failure",
			sourcePath: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing", "hive.yaml")
			},
			wantStatus: http.StatusInternalServerError,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := covApiServer(t)
			cfg := s.deps.Config
			cfg.Scanner.Autoscale = config.ScannerAutoscaleConfig{Enabled: true, Min: 1, Max: 3}
			cfg.SourcePath = tc.sourcePath(t)

			rec := doPut(s, "/api/config/scanner", map[string]any{"autoscale": map[string]any{"max": 4}})
			if rec.Code != tc.wantStatus {
				t.Fatalf("PUT scanner = %d (%s), want %d", rec.Code, rec.Body.String(), tc.wantStatus)
			}
			// Field-by-field: the band also carries the stamped (unexported)
			// fleet replica cap, which a struct-literal comparison would
			// flag even when nothing operator-visible changed.
			got := cfg.Scanner.Autoscale
			if !got.Enabled || got.Min != 1 || got.Max != 3 {
				t.Fatalf("failed save left scanner settings mutated: %+v", got)
			}
		})
	}
}
