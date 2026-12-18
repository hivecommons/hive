package scheduler

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/doctor"
	"github.com/hivecommons/hive/pkg/github"
)

// Tests for the hive-doctor role (hivecommons/hive#24939). The role routes by
// ROLE, not by name, so an agent called anything at all must reach the doctor
// contract when its Role is hive-doctor.

func hiveDoctorTestScheduler(t *testing.T) *Scheduler {
	t.Helper()
	cfg := &config.Config{
		Project: config.ProjectConfig{
			Org:          "test-org",
			Repos:        []string{"test-org/console"},
			WritingGuide: "Use plain language in issue summaries.",
		},
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				// The name is deliberately not "hive-doctor": the ROLE is what
				// routes the kick.
				"dr-who":  {Role: "hive-doctor", Mode: "ADVISORY"},
				"scanner": {Mode: "ISSUES_AND_PRS"},
			},
		},
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return New(cfg, logger)
}

func TestHiveDoctorRoleRoutesByRoleNotName(t *testing.T) {
	s := hiveDoctorTestScheduler(t)
	if !s.routesToHiveDoctor("dr-who") {
		t.Fatal("an agent whose Role is hive-doctor must route to the doctor contract")
	}
	if s.routesToHiveDoctor("scanner") {
		t.Fatal("a non-doctor agent must not route to the doctor contract")
	}
	msg, _ := s.buildAgentMessage("dr-who", nil, &github.ActionableResult{})
	for _, want := range []string{
		"HIVE DOCTOR",
		"DECLARED ACTIONS",
		"REFUSED",
		"DIAGNOSTICS",
		"GET /api/contribute/fleet",
		"GET /api/providers/headroom",
		"merge",
		"change-config",
		"upgrade",
		"resident agent inside the hive",
		"Never include credentials",
		"Do not use hive-doctor-file",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("doctor kick is missing %q:\n%s", want, msg)
		}
	}
	// The resident run files nothing, so the issue/PR writing guide has no
	// body template to govern (pkg/policies writing_guide_test.go).
	if strings.Contains(msg, s.cfg.Project.WritingGuide) {
		t.Errorf("resident doctor kick files no issue or PR and must not carry the writing guide:\n%s", msg)
	}
	if strings.Contains(msg, "## Project Authentication") || strings.Contains(msg, "hive-doctor-file --repo") {
		t.Errorf("resident doctor kick must not provide an issue-write contract:\n%s", msg)
	}
}

// The shipped template and the compiled-in fallback must render identically;
// otherwise an operator override that disappears silently changes the contract.
func TestHiveDoctorTemplateMatchesFallback(t *testing.T) {
	s := hiveDoctorTestScheduler(t)
	got := s.buildHiveDoctorMessage("dr-who")
	want := s.buildHiveDoctorMessageHardcoded("dr-who")
	if got != want {
		t.Errorf("shipped hive-doctor-lane.md differs from the fallback.\n--- template ---\n%s\n--- fallback ---\n%s", got, want)
	}
}

func TestDoctorRefusalsCoverTheOriginRisk(t *testing.T) {
	for _, action := range []doctor.Action{
		doctor.ActionMerge,
		doctor.ActionChangeConfig,
		doctor.ActionUpgrade,
		doctor.ActionPushOtherBranch,
		doctor.ActionRestart,
	} {
		if doctor.Allowed(action) {
			t.Errorf("%q must be refused", action)
		}
	}
}
