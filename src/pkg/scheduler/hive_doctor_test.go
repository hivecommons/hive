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
		"duplicate",
		doctor.TitlePrefix,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("doctor kick is missing %q:\n%s", want, msg)
		}
	}
	// The caps in the kick come from the same constants the filer enforces.
	for _, want := range []string{"3 writes per run", "10 per UTC day"} {
		if !strings.Contains(msg, want) {
			t.Errorf("doctor kick is missing the volume rule %q:\n%s", want, msg)
		}
	}
	// The doctor is a guest with no hive App credential. It must be told the
	// one command that enforces dedupe and the caps, and it must not be handed
	// the resident agent's App-token write contract.
	if !strings.Contains(msg, "hive-doctor-file") {
		t.Errorf("doctor kick must name hive-doctor-file as its only write path:\n%s", msg)
	}
	guide := strings.Index(msg, s.cfg.Project.WritingGuide)
	filing := strings.Index(msg, "hive-doctor-file --repo")
	if guide < 0 || filing < 0 || guide > filing {
		t.Errorf("doctor kick must put the writing guide before the filing command:\n%s", msg)
	}
	if strings.Contains(msg, "## Project Authentication") {
		t.Errorf("doctor kick must not carry the App-token write contract:\n%s", msg)
	}
	if !strings.Contains(msg, "Do not use `gh issue create`") {
		t.Errorf("doctor kick must forbid every write path except hive-doctor-file:\n%s", msg)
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
