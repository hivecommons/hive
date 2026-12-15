package dashboard

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestExperienceLayersBrowserBehavior executes the shipped experience, gate
// and coach functions under node against a fake DOM and localStorage. CI also
// runs src/pkg/dashboard/*.test.js; this wrapper keeps the same behavior in
// the Go job so it cannot be skipped by a workflow that only runs Go tests.
func TestExperienceLayersBrowserBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - experience layer behavior not executed")
	}
	if out, err := exec.Command(node, "--test", "experience_layers.test.js").CombinedOutput(); err != nil {
		t.Fatalf("experience layer behavior failed: %v\n%s", err, out)
	}
}

// TestExperienceStaticWiring pins the generated dashboard to the hooks the Go
// matrix and the status stream depend on. Editing static/index.html directly
// is never the fix: the sources live in static-src/.
func TestExperienceStaticWiring(t *testing.T) {
	b, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("read static index: %v", err)
	}
	s := string(b)
	for _, want := range []string{
		// Getting-started gate, driven by /api/onboarding/status and the
		// status stream's onboarding block.
		`id="onboarding-gate"`,
		`id="onboarding-gate-progress-bar"`,
		`id="onboarding-gate-reclaim"`,
		`id="onboarding-gate-optional"`,
		`function hiveApplyOnboardingGate(status)`,
		`function hiveOnboardingGateState(status)`,
		`function hiveOnboardingGateReclaimRemaining(deadline, now)`,
		`function hiveFirstRunAutoSwitch(status)`,
		`function hiveOnboardingBudgetRender(status, owner)`,
		`hiveApplyOnboardingGate(data.onboarding)`,
		`/api/onboarding/status`,
		// Experience layers.
		`function hiveApplyExperienceLayer(status)`,
		`function hiveExperienceResolve(level, tier)`,
		`function hiveExperienceNoteLevel(level, tier, layer, hiveID)`,
		`/api/experience/layers`,
		`id="oc-xp-tier"`,
		`data-experience-control="repo-auto-merge"`,
		`data-acmm-min="6"`,
		`xp-section-hidden`,
		`xp-control-hidden`,
		`xp-levelup`,
		// Skin Coach.
		`id="skin-coach-overlay"`,
		`function hiveSkinCoachPropose(answers, signals)`,
		`function hiveSkinCoachApplyProposal(proposal)`,
		`hiveSkinCoachRecordSection(section)`,
		`hiveSkinCoachRecordDensityChange()`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("static dashboard missing %q", want)
		}
	}
	// The coach is local-only: no fetch in its shipped body.
	coachStart := strings.Index(s, "// ── Skin Coach")
	coachEnd := strings.Index(s, "// data-action entry points")
	if coachStart < 0 || coachEnd <= coachStart {
		t.Fatal("Skin Coach block not found in static dashboard")
	}
	if strings.Contains(s[coachStart:coachEnd], "fetch(") {
		t.Fatal("Skin Coach must not call fetch: signals stay local")
	}
}
