package config

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// The settings a workflow bundle may declare (hivecommons/hive#28663),
// resolved against the hive's own: the bundle's declaration where it makes
// one, the hive's setting everywhere the bundle leaves it out, and the
// caps — a cadence only changes when an agent wakes, a role policy never
// gives an agent more than its mode at the repository's ACMM level.

func bundleProfile(worker workflowmodel.WorkerSpec, cadences workflowmodel.CadenceSpec, rolePolicies workflowmodel.RolePolicySpec) *workflowmodel.Profile {
	return &workflowmodel.Profile{
		Name:         "bundle-test",
		Version:      "1",
		Worker:       compiledWorker(worker),
		Cadences:     compiledCadences(cadences),
		RolePolicies: rolePolicies.Policies,
	}
}

func compiledWorker(ws workflowmodel.WorkerSpec) *workflowmodel.Worker {
	w, _ := workflowmodel.CompileWorker(ws)
	return w
}

func compiledCadences(cs workflowmodel.CadenceSpec) map[string]map[string]workflowmodel.CadenceValue {
	out, _ := workflowmodel.CompileCadences(cs)
	return out
}

func bundleSettingsConfig() *Config {
	return &Config{
		Agents: map[string]AgentConfig{
			"scanner": {Role: "scanner", Enabled: true},
		},
		Governor: GovernorConfig{Modes: map[string]ModeConfig{
			"idle": {Cadences: map[string]Cadence{"scanner": "4h"}},
			"busy": {Cadences: map[string]Cadence{"scanner": "15m"}},
		}},
	}
}

func TestCadenceFromSpec(t *testing.T) {
	cases := []struct {
		name string
		in   workflowmodel.CadenceValue
		want Cadence
	}{
		{"interval", workflowmodel.CadenceValue{Interval: "15m"}, "15m"},
		{"pause", workflowmodel.CadenceValue{Interval: "pause"}, "pause"},
		{"continuous", workflowmodel.CadenceValue{Interval: "continuous"}, "continuous"},
	}
	for _, tc := range cases {
		got, err := CadenceFromSpec(tc.in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
	// The object form canonicalises to the governor's own object cadence.
	got, err := CadenceFromSpec(workflowmodel.CadenceValue{Times: []string{"09:00"}, TZ: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode() != CadenceModeTimes || len(got.Interval()) != 0 {
		t.Fatalf("times form %q mode %s", got, got.Mode())
	}
	if _, err := CadenceFromSpec(workflowmodel.CadenceValue{Times: []string{"9h00"}, TZ: "UTC"}); err == nil {
		t.Fatal("a bad time of day must not convert")
	}
	if _, err := CadenceFromSpec(workflowmodel.CadenceValue{Interval: "soon"}); err == nil {
		t.Fatal("an unreadable interval must not convert")
	}
}

func TestCadenceForFallbackAndCap(t *testing.T) {
	cfg := bundleSettingsConfig()
	declared := bundleProfile(workflowmodel.WorkerSpec{}, workflowmodel.CadenceSpec{Modes: map[string]map[string]workflowmodel.CadenceValue{
		"idle": {"scanner": {Interval: "30m"}, "strategist": {Interval: "5m"}},
	}}, workflowmodel.RolePolicySpec{})

	// No declaration: the hive's own table.
	if cad, ok := cfg.CadenceFor(nil, "idle", "scanner", "scanner"); !ok || cad != "4h" {
		t.Fatalf("no profile: %q %v", cad, ok)
	}
	// The workflow's declaration replaces the hive's cadence.
	if cad, ok := cfg.CadenceFor(declared, "idle", "scanner", "scanner"); !ok || cad != "30m" {
		t.Fatalf("declared: %q %v", cad, ok)
	}
	// The ACMM cap: a bundle never summons an agent the hive's own table
	// does not run.
	if _, ok := cfg.CadenceFor(declared, "idle", "strategist", "strategist"); ok {
		t.Fatal("a cadence for an agent the hive does not run must not apply")
	}
	// An unreadable declaration falls back to the hive's cadence.
	bad := bundleProfile(workflowmodel.WorkerSpec{}, workflowmodel.CadenceSpec{}, workflowmodel.RolePolicySpec{})
	bad.Cadences = map[string]map[string]workflowmodel.CadenceValue{"idle": {"scanner": {Interval: "soon"}}}
	if cad, ok := cfg.CadenceFor(bad, "idle", "scanner", "scanner"); !ok || cad != "4h" {
		t.Fatalf("invalid declaration: %q %v", cad, ok)
	}
	// The ACMM cap holds for a paused agent too: a table entry the
	// operator paused or switched off cannot be un-paused by a bundle.
	pausedHive := bundleSettingsConfig()
	pausedHive.Governor.Modes["idle"] = ModeConfig{Cadences: map[string]Cadence{"scanner": "off"}}
	if cad, ok := pausedHive.CadenceFor(declared, "idle", "scanner", "scanner"); !ok || !cad.IsPaused() {
		t.Fatalf("paused hive: %q %v", cad, ok)
	}
	offHive := bundleSettingsConfig()
	offHive.Governor.Modes["idle"] = ModeConfig{Cadences: map[string]Cadence{"scanner": "pause"}}
	if cad, ok := offHive.CadenceFor(declared, "idle", "scanner", "scanner"); !ok || !cad.IsPaused() {
		t.Fatalf("off hive: %q %v", cad, ok)
	}
}

func TestCadenceAcrossReposTakesTheLeastFrequent(t *testing.T) {
	cfg := bundleSettingsConfig()
	often := bundleProfile(workflowmodel.WorkerSpec{}, workflowmodel.CadenceSpec{Modes: map[string]map[string]workflowmodel.CadenceValue{
		"idle": {"scanner": {Interval: "10m"}},
	}}, workflowmodel.RolePolicySpec{})
	rarely := bundleProfile(workflowmodel.WorkerSpec{}, workflowmodel.CadenceSpec{Modes: map[string]map[string]workflowmodel.CadenceValue{
		"idle": {"scanner": {Interval: "8h"}},
	}}, workflowmodel.RolePolicySpec{})
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	// One kick serving repositories on two workflows: the least frequent
	// cadence applies, so no workflow makes the agent run more often than
	// every bound workflow allows.
	cad, ok := cfg.CadenceAcrossRepos([]*workflowmodel.Profile{often, rarely}, "idle", "scanner", "scanner", now)
	if !ok || cad != "8h" {
		t.Fatalf("across repos: %q %v", cad, ok)
	}
	// A workflow that pauses the agent pauses the shared kick.
	paused := bundleProfile(workflowmodel.WorkerSpec{}, workflowmodel.CadenceSpec{Modes: map[string]map[string]workflowmodel.CadenceValue{
		"idle": {"scanner": {Interval: "pause"}},
	}}, workflowmodel.RolePolicySpec{})
	if _, ok := cfg.CadenceAcrossRepos([]*workflowmodel.Profile{often, paused}, "idle", "scanner", "scanner", now); ok {
		t.Fatal("a paused workflow must pause the shared kick")
	}
	// No workflows: the hive's own cadence.
	if cad, ok := cfg.CadenceAcrossRepos(nil, "idle", "scanner", "scanner", now); !ok || cad != "4h" {
		t.Fatalf("no workflows: %q %v", cad, ok)
	}
	// A continuous cadence is the most frequent one, so it never wins the
	// least-frequent pick, whatever order the workflows are listed in.
	continuous := bundleProfile(workflowmodel.WorkerSpec{}, workflowmodel.CadenceSpec{Modes: map[string]map[string]workflowmodel.CadenceValue{
		"idle": {"scanner": {Interval: "continuous"}},
	}}, workflowmodel.RolePolicySpec{})
	for _, profiles := range [][]*workflowmodel.Profile{
		{rarely, continuous},
		{continuous, rarely},
		{often, continuous, rarely},
	} {
		cad, ok := cfg.CadenceAcrossRepos(profiles, "idle", "scanner", "scanner", now)
		if !ok || cad != "8h" {
			t.Fatalf("continuous among timed: %q %v", cad, ok)
		}
	}
	// Every workflow continuous: the shared kick is continuous.
	if cad, ok := cfg.CadenceAcrossRepos([]*workflowmodel.Profile{continuous, continuous}, "idle", "scanner", "scanner", now); !ok || cad != "continuous" {
		t.Fatalf("all continuous: %q %v", cad, ok)
	}
}

func TestWorkerLaneResolvers(t *testing.T) {
	cfg := &Config{Hub: HubConfig{WorkflowMode: "detailed", PRWaitOwnDraftIdle: "30m", PRWaitOfferLimit: "30m", PRWaitRecheck: "1h"}}

	// No declaration: the hive's settings.
	if cfg.SimpleWorkflowFor(nil) {
		t.Fatal("hive is detailed")
	}
	if after, ok := cfg.PRWaitOwnDraftIdleAfterFor(nil); !ok || after != 30*time.Minute {
		t.Fatalf("own draft idle %q %v", after, ok)
	}
	if wait := cfg.EffectivePRWaitOfferLimitFor(nil); wait != 30*time.Minute {
		t.Fatalf("offer limit %q", wait)
	}

	// The workflow's declarations.
	simple := bundleProfile(workflowmodel.WorkerSpec{
		Mode:               "simple",
		PRWaitOwnDraftIdle: "45m",
		PRWaitOfferLimit:   "20m",
		PRCopyAfter:        "off",
	}, workflowmodel.CadenceSpec{}, workflowmodel.RolePolicySpec{})
	if !cfg.SimpleWorkflowFor(simple) {
		t.Fatal("the workflow is simple")
	}
	if after, ok := cfg.PRWaitOwnDraftIdleAfterFor(simple); !ok || after != 45*time.Minute {
		t.Fatalf("own draft idle %q %v", after, ok)
	}
	if wait := cfg.EffectivePRWaitOfferLimitFor(simple); wait != 20*time.Minute {
		t.Fatalf("offer limit %q", wait)
	}
	if !cfg.DraftTakeoverEnabledFor(simple) {
		t.Fatal("simple with an offered own draft takes over")
	}
	// On a default detailed hive the hive-authored rework lane offers the
	// copy, so the seam answers what the hive's own DraftTakeoverEnabled
	// answers — a workflow that changes only the mode cannot switch the
	// takeover off.
	if !cfg.DraftTakeoverEnabledFor(nil) {
		t.Fatal("detailed with rework on takes over")
	}
	reworkOff := false
	noRework := &Config{Hub: HubConfig{WorkflowMode: "detailed", PRWaitOwnDraftIdle: "30m"}, Contribute: ContributeConfig{HiveAuthoredRework: &reworkOff}}
	if noRework.DraftTakeoverEnabledFor(nil) {
		t.Fatal("detailed with rework off must not take over")
	}
	if !noRework.DraftTakeoverEnabledFor(simple) {
		t.Fatal("simple takes over whatever the rework lane")
	}
	// The copy clock the workflow switches off keeps the stuck clock off,
	// as the hive's own coupling does.
	if _, on := cfg.PRCopyAfterWaitFor(simple); on {
		t.Fatal("copy after must be off")
	}
	if _, on := cfg.PRStuckAfterWaitFor(simple); on {
		t.Fatal("stuck after must be off with no copy step")
	}
	// A declared stuck clock with no copy declaration falls back to the
	// hive's copy clock, which is on.
	stuck := bundleProfile(workflowmodel.WorkerSpec{PRStuckAfter: "90m"}, workflowmodel.CadenceSpec{}, workflowmodel.RolePolicySpec{})
	if wait, on := cfg.PRStuckAfterWaitFor(stuck); !on || wait != 90*time.Minute {
		t.Fatalf("stuck after %q %v", wait, on)
	}
	// A workflow that declares only the mode keeps every hive clock.
	modeOnly := bundleProfile(workflowmodel.WorkerSpec{Mode: "detailed"}, workflowmodel.CadenceSpec{}, workflowmodel.RolePolicySpec{})
	if cfg.SimpleWorkflowFor(modeOnly) {
		t.Fatal("the workflow is detailed")
	}
	if after, ok := cfg.PRWaitOwnDraftIdleAfterFor(modeOnly); !ok || after != 30*time.Minute {
		t.Fatalf("own draft idle %q %v", after, ok)
	}
}

func TestRolePolicyForModeCap(t *testing.T) {
	six := 6
	two := 2
	cfg := &Config{
		ACMMLevel: &six,
		Agents:    map[string]AgentConfig{"scanner": {Role: "scanner", Enabled: true}},
		Project:   ProjectConfig{RepoPolicies: []RepoPolicy{{Repo: "acme/held", ACMMLevel: &two}}},
	}
	policies := bundleProfile(workflowmodel.WorkerSpec{}, workflowmodel.CadenceSpec{}, workflowmodel.RolePolicySpec{Policies: map[string]string{
		"scanner": "scanner-automerge.md",
		"quality": "scanner-advisory.md",
		"guide":   "team-conventions.md",
	}})

	// At the hive's level (L6) the scanner's mode allows the automerge
	// policy.
	if name, ok := cfg.RolePolicyFor(policies, "acme/free", "scanner"); !ok || name != "scanner-automerge.md" {
		t.Fatalf("L6: %q %v", name, ok)
	}
	// A repository held at L2 keeps the scanner advisory: a policy from a
	// bundle never gives an agent more than its mode at the repository's
	// ACMM level.
	if _, ok := cfg.RolePolicyFor(policies, "acme/held", "scanner"); ok {
		t.Fatal("an automerge policy must not apply at L2")
	}
	// A policy below the mode in force applies.
	advisory := bundleProfile(workflowmodel.WorkerSpec{}, workflowmodel.CadenceSpec{}, workflowmodel.RolePolicySpec{Policies: map[string]string{"scanner": "scanner-advisory.md"}})
	if name, ok := cfg.RolePolicyFor(advisory, "acme/held", "scanner"); !ok || name != "scanner-advisory.md" {
		t.Fatalf("advisory at L2: %q %v", name, ok)
	}
	// A name with no mode suffix names no rung of the ladder: the
	// write-mode seams around the prompt hold whatever it says.
	if name, ok := cfg.RolePolicyFor(policies, "acme/held", "guide"); !ok || name != "team-conventions.md" {
		t.Fatalf("unsuffixed: %q %v", name, ok)
	}
	// An agent the workflow names no policy for keeps the hive's choice.
	if _, ok := cfg.RolePolicyFor(policies, "acme/free", "reviewer"); ok {
		t.Fatal("no declaration must fall back")
	}
	if _, ok := cfg.RolePolicyFor(nil, "acme/free", "scanner"); ok {
		t.Fatal("no profile must fall back")
	}
}
