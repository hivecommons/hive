package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestReviewFixerDoctorCheck(t *testing.T) {
	pr := config.AgentConfig{Enabled: true, Mode: "ISSUES_AND_PRS"}
	issues := config.AgentConfig{Enabled: true, Mode: "ISSUES_ONLY"}
	tests := []struct {
		name         string
		agents       map[string]config.AgentConfig
		fixer        string
		fallbacks    []string
		wantSeverity string
		wantRefused  []string
		wantYAML     string
		noYAML       bool
	}{
		{
			name:         "fixer agent usable",
			agents:       map[string]config.AgentConfig{"quality": pr, "scanner": issues},
			fixer:        "quality",
			wantSeverity: doctorSeverityOK,
			noYAML:       true,
		},
		{
			name:         "only fallbacks resolve",
			agents:       map[string]config.AgentConfig{"quality": pr},
			fixer:        "ghost",
			fallbacks:    []string{"quality"},
			wantSeverity: doctorSeverityInfo,
			wantRefused:  []string{"ghost"},
			wantYAML:     "fixer_agent: quality",
		},
		{
			name:         "a1 shape: nothing configured and only issue-only agents",
			agents:       map[string]config.AgentConfig{"custom": issues, "scanner": issues},
			wantSeverity: doctorSeverityWarn,
			wantYAML:     "mode: ISSUES_AND_PRS",
		},
		{
			name:         "fixer disabled and fallback paused",
			agents:       map[string]config.AgentConfig{"quality": {Enabled: false, Mode: "ISSUES_AND_PRS"}, "ci": {Enabled: true, Paused: true, Mode: "ISSUES_AND_PRS"}},
			fixer:        "quality",
			fallbacks:    []string{"ci"},
			wantSeverity: doctorSeverityWarn,
			wantRefused:  []string{"quality", "ci"},
		},
		{
			name:         "fallback issue-only is refused but an implicit pusher remains",
			agents:       map[string]config.AgentConfig{"quality": pr, "scanner": issues},
			fallbacks:    []string{"scanner"},
			wantSeverity: doctorSeverityOK,
			wantYAML:     "fixer_agent: quality",
			wantRefused:  []string{"scanner"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := pushTestConfig()
			cfg.Agents = tc.agents
			cfg.Review.FixerAgent = tc.fixer
			cfg.Review.FixerFallbackAgents = tc.fallbacks
			got := reviewFixerDoctorCheck(cfg)
			if got.Severity != tc.wantSeverity {
				t.Fatalf("severity = %s, want %s (%+v)", got.Severity, tc.wantSeverity, got)
			}
			var refused []string
			for _, r := range got.Refused {
				if r.Refused == "" {
					t.Errorf("refused %s has no reason", r.Name)
				}
				refused = append(refused, r.Name)
			}
			if strings.Join(refused, ",") != strings.Join(tc.wantRefused, ",") {
				t.Errorf("refused = %v, want %v", refused, tc.wantRefused)
			}
			if tc.wantYAML != "" && !strings.Contains(got.FixYAML, tc.wantYAML) {
				t.Errorf("fix yaml %q missing %q", got.FixYAML, tc.wantYAML)
			}
			if tc.noYAML && got.FixYAML != "" {
				t.Errorf("unexpected fix yaml %q", got.FixYAML)
			}
		})
	}
}

func TestDoctorSharesStartupWarning(t *testing.T) {
	cfg := pushTestConfig()
	cfg.Agents = map[string]config.AgentConfig{"scanner": {Enabled: true, Mode: "ISSUES_ONLY"}}
	got := reviewFixerDoctorCheck(cfg)
	want := fixerConfigWarnings(cfg)
	if len(want) == 0 || strings.Join(got.Warnings, "|") != strings.Join(want, "|") {
		t.Fatalf("doctor warnings %v differ from startup warnings %v", got.Warnings, want)
	}
}

func TestWriteDoctorJSONShape(t *testing.T) {
	cfg := pushTestConfig("quality")
	cfg.Review.FixerAgent = "quality"
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(map[string]any{"checks": runDoctorChecks(cfg)}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"severity":"ok"`) || !strings.Contains(buf.String(), `"push_capable_agents":["quality"]`) {
		t.Fatalf("unexpected json %s", buf.String())
	}
}
