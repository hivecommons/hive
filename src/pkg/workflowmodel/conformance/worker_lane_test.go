package conformance

import (
	"fmt"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// The worker lane's mode, clocks, cadences and role policies from the
// bundle (hivecommons/hive#28663), for every shipped workflow. The
// scenarios name the ACMM level and who opened the item, as the scenario
// table does (hivecommons/hive#28679): the cap a bundle's cadence or role
// policy never lifts is the agent's mode at the repository's level.

// workerLaneWorkflow clones a shipped workflow and declares every section
// this issue moves: a simple worker lane with its own clocks, a cadence
// for the scanner (and one for an agent the hive does not run), and a role
// policy for the scanner that names the top rung of the mode ladder.
func workerLaneWorkflow(t *testing.T, shipped *workflowmodel.Model) *workflowmodel.Profile {
	t.Helper()
	model := *shipped
	model.Spec.Engine = workflowmodel.CurrentEngineContract
	model.Spec.Worker = workflowmodel.WorkerSpec{
		Mode:               "simple",
		PRWaitOwnDraftIdle: "45m",
		PRWaitOfferLimit:   "20m",
		PRWaitRecheck:      "2h",
		PRCopyAfter:        "15m",
		PRStuckAfter:       "45m",
		PRRetryPauseMax:    "12h",
	}
	model.Spec.Cadences = workflowmodel.CadenceSpec{Modes: map[string]map[string]workflowmodel.CadenceValue{
		"idle": {
			"scanner":    {Interval: "30m"},
			"strategist": {Interval: "5m"}, // the hive runs no such agent
		},
	}}
	model.Spec.RolePolicies = workflowmodel.RolePolicySpec{Policies: map[string]string{
		"scanner": "scanner-automerge.md",
		"guide":   "scanner-advisory.md",
	}}
	profile, diags, err := workflowmodel.Compile(&model)
	if err != nil {
		t.Fatalf("%v %+v", err, diags)
	}
	return profile
}

// Every shipped workflow ships without the three sections, so each one
// keeps the hive's own settings and hive-default's golden file and
// transcript do not change (the issue's proof).
func TestShippedWorkflowsDeclareNoWorkerLaneSettings(t *testing.T) {
	for key, m := range registered(t) {
		if m.Spec.Worker != (workflowmodel.WorkerSpec{}) || m.Spec.Cadences.Modes != nil || m.Spec.RolePolicies.Policies != nil {
			t.Errorf("%s declares worker-lane settings; a shipped workflow must ship without them", key)
		}
		if _, _, err := workflowmodel.Compile(m); err != nil {
			t.Errorf("%s no longer compiles: %v", key, err)
		}
	}
}

// A workflow that declares the sections changes only its own repositories'
// answers: the resolvers return the declaration where the level in force
// allows it and the hive's setting everywhere the bundle leaves it out.
func TestWorkerLaneSettingsResolvePerWorkflow(t *testing.T) {
	cfg := scenarioHive(6)
	cfg.Hub = config.HubConfig{WorkflowMode: "detailed", PRWaitOfferLimit: "30m", PRWaitRecheck: "1h"}
	for key, m := range registered(t) {
		plain, _, err := workflowmodel.Compile(m)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		declared := workerLaneWorkflow(t, m)

		// As shipped: the hive's own settings.
		if cfg.SimpleWorkflowFor(plain) {
			t.Errorf("%s: a workflow without spec.worker must keep the hive's mode", key)
		}
		if got := cfg.EffectivePRWaitOfferLimitFor(plain); got != 30*time.Minute {
			t.Errorf("%s: offer limit %s", key, got)
		}
		if _, ok := cfg.RolePolicyFor(plain, managedRepo, "scanner"); ok {
			t.Errorf("%s: a workflow without spec.rolePolicies must keep the hive's choice", key)
		}

		// Declared: the workflow's own answers.
		if !cfg.SimpleWorkflowFor(declared) {
			t.Errorf("%s: a simple workflow must be simple", key)
		}
		if got := cfg.EffectivePRWaitOfferLimitFor(declared); got != 20*time.Minute {
			t.Errorf("%s: declared offer limit %s", key, got)
		}
		if got := cfg.EffectivePRWaitRecheckFor(declared); got != 2*time.Hour {
			t.Errorf("%s: declared recheck %s", key, got)
		}
		if wait, on := cfg.PRCopyAfterWaitFor(declared); !on || wait != 15*time.Minute {
			t.Errorf("%s: declared copy after %s %v", key, wait, on)
		}
		if wait, on := cfg.PRStuckAfterWaitFor(declared); !on || wait != 45*time.Minute {
			t.Errorf("%s: declared stuck after %s %v", key, wait, on)
		}
	}
}

// workerLaneHive is the scenario hive with a governor cadence table that
// runs the scenario's openers at their own cadence, so a bundle's cadence
// has a hive setting to fall back to and a roster to be capped by.
func workerLaneHive(hiveLevel int, policies ...config.RepoPolicy) *config.Config {
	cfg := scenarioHive(hiveLevel, policies...)
	idle := map[string]config.Cadence{}
	for _, name := range scenarioOpeners {
		idle[name] = "4h"
	}
	cfg.Governor = config.GovernorConfig{Modes: map[string]config.ModeConfig{
		"idle": {Cadences: idle},
		"busy": {Cadences: map[string]config.Cadence{"scanner": "15m"}},
	}}
	return cfg
}

// The cap, at every ACMM level and for every opener the scenario table
// names (hivecommons/hive#28679): a cadence or a role policy from a bundle
// never gives an agent more than its mode at the repository's ACMM level.
// A cadence only changes when an agent wakes — the write gates the level
// and the opener decide (the scenario table's own verdicts) are the
// hive's, whatever the bundle declares — and a role policy that names a
// rung above the agent's mode in force does not apply.
func TestWorkerLaneSettingsKeepTheACMMCap(t *testing.T) {
	declared := map[string]*workflowmodel.Profile{}
	for key, m := range registered(t) {
		declared[key] = workerLaneWorkflow(t, m)
	}
	for _, s := range allLevelScenarios() {
		cfg := workerLaneHive(s.hive)
		if s.override != nil {
			cfg.Project.RepoPolicies = append(cfg.Project.RepoPolicies, config.RepoPolicy{Repo: s.repo, ACMMLevel: s.override})
		}
		level := cfg.EffectiveACMMLevelForRepo(s.repo)
		title := s.header(cfg)[0] + " / " + s.header(cfg)[2]

		for key, p := range declared {
			// The cadence cap: the bundle's cadence for the opener
			// replaces the hive's own (scanner declares 30m against the
			// hive's 4h) — it changes when the agent wakes, never what
			// it may do.
			want := config.Cadence("4h")
			if s.opener == "scanner" {
				want = "30m"
			}
			if cad, ok := cfg.CadenceFor(p, "idle", s.opener, s.opener); !ok || cad != want {
				t.Errorf("%s (%s): cadence %q %v, want %s", title, key, cad, ok, want)
			}
			// An agent the hive does not run is never summoned.
			if cad, ok := cfg.CadenceFor(p, "idle", "strategist", "strategist"); ok {
				t.Errorf("%s (%s): a cadence for an agent the hive does not run applied (%q)", title, key, cad)
			}

			// The role policy cap: scanner-automerge.md names the top
			// rung of the mode ladder, so it applies only where the
			// scanner's mode in force is ISSUES_PRS_MERGE (L6, or a
			// repository the hive holds there); scanner-advisory.md
			// names the bottom rung and applies everywhere.
			scannerMode := crux.DefaultAgentMode("scanner", level)
			name, ok := cfg.RolePolicyFor(p, s.repo, "scanner")
			if scannerMode == crux.ModeIssuesPRsMerge {
				if !ok || name != "scanner-automerge.md" {
					t.Errorf("%s (%s): automerge policy %q %v at mode %s", title, key, name, ok, scannerMode)
				}
			} else if ok {
				t.Errorf("%s (%s): automerge policy %q applied at mode %s", title, key, name, scannerMode)
			}
			if name, ok := cfg.RolePolicyFor(p, s.repo, "guide"); !ok || name != "scanner-advisory.md" {
				t.Errorf("%s (%s): advisory policy %q %v", title, key, name, ok)
			}
		}
	}
}

// allLevelScenarios is the scenario table's own grid: every level, both
// repository overrides, and every opener.
func allLevelScenarios() []levelScenario {
	five, six := 5, 6
	var out []levelScenario
	for level := 1; level <= 6; level++ {
		for _, opener := range scenarioOpeners {
			out = append(out, levelScenario{
				title:  fmt.Sprintf("L%d hive, %s opener", level, opener),
				hive:   level,
				repo:   managedRepo,
				opener: opener,
			})
		}
	}
	out = append(out,
		levelScenario{title: "L6 hive, quality opener (held at L5)", hive: 6, repo: heldRepo, override: &five, opener: "quality"},
		levelScenario{title: "L5 hive, quality opener (set to L6)", hive: 5, repo: raisedRepo, override: &six, opener: "quality"},
	)
	return out
}
