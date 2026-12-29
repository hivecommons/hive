package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
)

// Two drivers run the stage-label pass: the engine loop (bootAgentsWith,
// main.go) and the governor's automerge sweep (governorAutoMergeOptions,
// main_sweeps.go). The governor's options lacked FixDispatchStatus and
// RebaseEpisode, so its pass routed a hive PR whose fixer gave up to 070
// while the engine loop routed the same head to 085 fixer-exhausted:N; the
// dampener then froze it at 070 with nobody on it
// (projectbluefin/utah-packages#1278, hivecommons/hive#15744).

// stageDriverOnlyAtOneSite lists the automerge.Options fields exactly one
// driver sets, and why. Anything else a driver sets must be set by both,
// or come from applyStageDriverOptions. A field added at one site only
// fails TestStageDriversShareStageOptions until it moves into the helper
// (stage-relevant) or is listed here with its reason (driver-specific).
var stageDriverOnlyAtOneSite = map[string]string{
	// Stage-pass inputs whose source is the driver's own:
	"OpenPRs":          "engine loop: the forgestate cache only bootAgentsWith holds; the governor's pass lists /pulls for the same open set",
	"MutationBoundary": "engine loop: b.mutationBoundary; the governor's engine gets the same boundary from the client (automerge.New falls back to transport.MutationBoundary)",
	// Lane-only (the stage pass does not read them):
	"SweepTrigger":                 "engine loop: event-driven sweep wake-ups",
	"VerdictTrigger":               "starts the engine loop's passes for a finished review; the governor's pass runs on its own cadence and the stage pass reads no trigger",
	"IntegrationSelfAllowed":       "engine loop: integration self-merge admission",
	"ApprovalDesk":                 "engine loop: self-merge approval desk",
	"SelfAuthorizationHoldEnabled": "engine loop: self-authored lane hold",
	"BotTakeoverEnabled":           "engine loop: bot takeover lane",
	"OnTerminalHold":               "engine loop: dependency-bot terminal hold hand-off",
	"IntentGate":                   "engine loop: self-merge intent gate",
	"HotspotRecorder":              "engine loop: merge-hotspot advisor intake",
	"PROverlap":                    "engine loop: early head-comparison policy (auto_merge.pr_overlap); the intake is nil-safe, so the governor's pass simply does not feed it",
	"PROverlapRecorder":            "engine loop: early head-comparison intake (pr_overlap.go), reporting only — no stage pass reads it",
	"QueueOnApproveAndUnhold":      "governor sweep: queued lane's approve-and-unhold",
}

// optionsFieldsSet returns the automerge.Options fields function fn of
// file sets on variable v (composite-literal keys of an automerge.Options
// assigned to v, and v.Field = …), and whether fn calls
// applyStageDriverOptions(&v, …).
func optionsFieldsSet(t *testing.T, file, fn, v string) (map[string]bool, bool) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var decl *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == fn {
			decl = fd
		}
	}
	if decl == nil {
		t.Fatalf("%s: func %s not found", file, fn)
	}
	fields := map[string]bool{}
	callsHelper := false
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				switch l := lhs.(type) {
				case *ast.Ident:
					if l.Name != v || i >= len(n.Rhs) {
						continue
					}
					lit, ok := n.Rhs[i].(*ast.CompositeLit)
					if !ok {
						continue
					}
					if sel, ok := lit.Type.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Options" {
						continue
					}
					for _, el := range lit.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							if key, ok := kv.Key.(*ast.Ident); ok {
								fields[key.Name] = true
							}
						}
					}
				case *ast.SelectorExpr:
					if x, ok := l.X.(*ast.Ident); ok && x.Name == v {
						fields[l.Sel.Name] = true
					}
				}
			}
		case *ast.CallExpr:
			name, ok := n.Fun.(*ast.Ident)
			if !ok || name.Name != "applyStageDriverOptions" || len(n.Args) == 0 {
				return true
			}
			if u, ok := n.Args[0].(*ast.UnaryExpr); ok && u.Op == token.AND {
				if x, ok := u.X.(*ast.Ident); ok && x.Name == v {
					callsHelper = true
				}
			}
		}
		return true
	})
	return fields, callsHelper
}

func sortedFieldNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestStageDriversShareStageOptions(t *testing.T) {
	helper, _ := optionsFieldsSet(t, "stage_driver_options.go", "applyStageDriverOptions", "opts")
	engine, engineCalls := optionsFieldsSet(t, "main.go", "bootAgentsWith", "autoMergeOpts")
	governor, governorCalls := optionsFieldsSet(t, "main_sweeps.go", "governorAutoMergeOptions", "opts")
	if !engineCalls {
		t.Error("bootAgentsWith does not call applyStageDriverOptions(&autoMergeOpts, ...): the engine loop's stage pass would drift from the governor's")
	}
	if !governorCalls {
		t.Error("governorAutoMergeOptions does not call applyStageDriverOptions(&opts, ...): the governor's stage pass would drift from the engine loop's")
	}
	// The fields the bug was about.
	for _, want := range []string{"FixDispatchStatus", "RebaseEpisode", "RebaseResolver", "DecisionGate"} {
		if !helper[want] {
			t.Errorf("applyStageDriverOptions does not set %s", want)
		}
	}
	// A helper field set again at a site would let that site drift.
	for _, f := range sortedFieldNames(helper) {
		if engine[f] {
			t.Errorf("bootAgentsWith sets %s, which applyStageDriverOptions owns", f)
		}
		if governor[f] {
			t.Errorf("governorAutoMergeOptions sets %s, which applyStageDriverOptions owns", f)
		}
	}
	// One site only: must be a listed driver-specific field.
	for _, f := range sortedFieldNames(engine) {
		if !governor[f] {
			if _, ok := stageDriverOnlyAtOneSite[f]; !ok {
				t.Errorf("automerge.Options.%s is set by the engine loop (bootAgentsWith) only: if the stage pass reads it, set it in applyStageDriverOptions; otherwise list it in stageDriverOnlyAtOneSite with its reason", f)
			}
		}
	}
	for _, f := range sortedFieldNames(governor) {
		if !engine[f] {
			if _, ok := stageDriverOnlyAtOneSite[f]; !ok {
				t.Errorf("automerge.Options.%s is set by the governor sweep (governorAutoMergeOptions) only: if the stage pass reads it, set it in applyStageDriverOptions; otherwise list it in stageDriverOnlyAtOneSite with its reason", f)
			}
		}
	}
	// Keep the list honest: every entry is set by exactly one site.
	for f := range stageDriverOnlyAtOneSite {
		if engine[f] == governor[f] {
			t.Errorf("stageDriverOnlyAtOneSite lists %s, but engine loop sets it=%v and governor sweep sets it=%v", f, engine[f], governor[f])
		}
	}
	// Every field named must exist on automerge.Options.
	typ := reflect.TypeOf(automerge.Options{})
	for _, set := range []map[string]bool{helper, engine, governor} {
		for f := range set {
			if _, ok := typ.FieldByName(f); !ok {
				t.Errorf("automerge.Options has no field %s", f)
			}
		}
	}
}

// Both drivers, given the same exhausted fixer on the same head, read it as
// exhausted: the input the stage pass's 085 fixer-exhausted:N route
// (automerge_stage_labels.go, fixerKnown && fixer.Exhausted()) needs. The
// engine loop's options are the ones bootAgentsWith really builds; the
// governor's are governorAutoMergeOptions'.
func TestStageDriversSeeTheSameExhaustedFixer(t *testing.T) {
	redirectReviewPaths(t)
	const head = "873d3e6f00000000000000000000000000000000"
	if err := review.WriteDispatchState("", review.DispatchState{FixAttempts: []review.FixAttempt{{
		// "scanner" is the one enabled agent in bootAgentsConfig, so the
		// reroute policy has no untried candidate here and the exhausted
		// reading is the dispatcher's own.
		Repo: "acme/widgets", Number: 1278, HeadSHA: head, Agent: "scanner", Attempts: escalation.MaxReEngagements,
	}}}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	f := newBootAgentsFake()
	cfg := bootAgentsConfig()
	cfg.GitHub.AppID = 4242
	cfg.GitHub.InstallationID = 99
	cfg.AutoMerge.RequiredChecks = []string{"build"}
	b := newBootAgentsBoot(t, f, cfg)
	b.ghClient = github.NewClientForTest(srv.URL, "acme", []string{"widgets"}, b.logger)
	b.bootAgentsWith(f.deps)
	f.waitRelaysStarted(t)
	f.relayMu.Lock()
	engineOpts := f.sweepOpts
	f.relayMu.Unlock()
	governorOpts := governorAutoMergeOptions(cfg, nil, nil, b.logger)

	helper, _ := optionsFieldsSet(t, "stage_driver_options.go", "applyStageDriverOptions", "opts")
	for name, opts := range map[string]automerge.Options{"engine loop": engineOpts, "governor sweep": governorOpts} {
		// Every callback the shared helper installs is present on both.
		v := reflect.ValueOf(opts)
		for _, field := range sortedFieldNames(helper) {
			fv := v.FieldByName(field)
			switch fv.Kind() {
			case reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer:
				if fv.IsNil() {
					t.Errorf("%s: automerge.Options.%s is nil", name, field)
				}
			}
		}
		if opts.FixDispatchStatus == nil || opts.RebaseEpisode == nil || opts.RebaseResolver == nil {
			t.Fatalf("%s: FixDispatchStatus/RebaseEpisode/RebaseResolver not wired", name)
		}
		st, known := opts.FixDispatchStatus("acme/widgets", 1278, head)
		if !known || !st.Exhausted() || st.Attempts != escalation.MaxReEngagements {
			t.Errorf("%s: fixer status = %+v known=%v, want exhausted after %d attempts (085 fixer-exhausted:%d)", name, st, known, escalation.MaxReEngagements, escalation.MaxReEngagements)
		}
	}
	// The reroute policy's read side: the same head, but every recorded
	// attempt ran on an agent this hive does not enable, so "scanner" is an
	// untried candidate and both drivers must read the head fixable until
	// the dispatcher kicks the reroute or parks it.
	if err := review.WriteDispatchState("", review.DispatchState{FixAttempts: []review.FixAttempt{{
		Repo: "acme/widgets", Number: 1278, HeadSHA: head, Agent: "fixer", Attempts: escalation.MaxReEngagements,
	}}}); err != nil {
		t.Fatal(err)
	}
	for name, opts := range map[string]automerge.Options{"engine loop": engineOpts, "governor sweep": governorOpts} {
		st, known := opts.FixDispatchStatus("acme/widgets", 1278, head)
		if !known || st.Exhausted() {
			t.Errorf("%s: fixer status = %+v known=%v, want the reroute grant to read fixable", name, st, known)
		}
	}
}

// The per-repository auto-merge switch (project.repo_policies[].auto_merge)
// as the two drivers read it across a toggle. The governor's sweep runs on a
// configuration snapshot (publishSweepConfig) that a save republishes only
// once no governor cycle holds the config lock; built from the snapshot
// alone, its lanes kept merging after a switch off until the next publish.
// It now reads the switch from the hive's config too, on only while both
// say on. A switch off reaches both drivers' options with no publish, and
// they stage the repository alike (observe-only, 090
// repo-auto-merge-disabled). A switch on reaches the governor only at the
// next publish, so until then the drivers disagree by design: the
// governor reads the repository as off but not as switched off, so it skips
// it with no observe-only pass instead of staging it against the engine
// loop. The engine loop's options are the ones bootAgentsWith really builds;
// the governor's are governorAutoMergeOptions' over the published snapshot,
// as the sweep job builds them. The promotion hand-off (Promotions) moves
// with each driver's switch.
func TestStageDriversReadTheRepoAutoMergeSwitchAcrossAToggle(t *testing.T) {
	const repo = "acme/widgets"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	f := newBootAgentsFake()
	cfg := bootAgentsConfig()
	cfg.GitHub.AppID = 4242
	cfg.GitHub.InstallationID = 99
	level := config.SelfMergeMinACMMLevel
	cfg.ACMMLevel = &level
	off := false
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "widgets", AutoMerge: &off}}
	cfg.AutoMerge.Promotions = map[string][]config.PromotionRule{
		repo: {{Source: "main", Target: "stable", Authors: []string{"github-actions[bot]"}, HeadRefPrefix: "auto/promote-"}},
	}
	b := newBootAgentsBoot(t, f, cfg)
	b.ghClient = github.NewClientForTest(srv.URL, "acme", []string{"widgets"}, b.logger)
	b.bootAgentsWith(f.deps)
	f.waitRelaysStarted(t)
	f.relayMu.Lock()
	engineOpts := f.sweepOpts
	f.relayMu.Unlock()

	// publishedGovernorOpts publishes a fresh snapshot, as the start of a
	// governor cycle does, and builds the sweep job's options over it.
	publishedGovernorOpts := func() automerge.Options {
		t.Helper()
		b.publishSweepConfig()
		snapshot := b.sweepConfig.Load()
		if snapshot == nil {
			t.Fatal("no sweep configuration snapshot published")
		}
		return governorAutoMergeOptions(snapshot, b.cfg, nil, b.logger)
	}
	// The config has no source path here, so the save is refused after the
	// switch is set in memory, which is all the drivers read.
	toggle := func(enabled bool) {
		t.Helper()
		if changed, _ := cfg.SetRepoAutoMergeForRepoAndSave(repo, &enabled); !changed {
			t.Fatalf("switching %s auto-merge to %v changed nothing", repo, enabled)
		}
	}
	// want is one driver's reading of the switch: RepoAutoMergeEnabled,
	// RepoAutoMergeSwitchedOff, RepoLanesEvaluate (some driver's lanes
	// evaluate the repository, so the stage pass waits for every lane), and
	// whether the promotion rule is handed out.
	type want struct{ on, switchedOff, lanes bool }
	check := func(when string, governorOpts automerge.Options, engineWant, governorWant want) {
		t.Helper()
		for name, tc := range map[string]struct {
			opts automerge.Options
			want want
		}{"engine loop": {engineOpts, engineWant}, "governor sweep": {governorOpts, governorWant}} {
			opts := tc.opts
			if opts.RepoAutoMergeEnabled == nil || opts.RepoAutoMergeSwitchedOff == nil || opts.RepoLanesEvaluate == nil || opts.Promotions == nil {
				t.Fatalf("%s: RepoAutoMergeEnabled/RepoAutoMergeSwitchedOff/RepoLanesEvaluate/Promotions not wired", name)
			}
			if got := opts.RepoAutoMergeEnabled(repo); got != tc.want.on {
				t.Errorf("%s, %s: RepoAutoMergeEnabled = %v, want %v", when, name, got, tc.want.on)
			}
			if got := opts.RepoAutoMergeSwitchedOff(repo); got != tc.want.switchedOff {
				t.Errorf("%s, %s: RepoAutoMergeSwitchedOff = %v, want %v", when, name, got, tc.want.switchedOff)
			}
			if got := opts.RepoLanesEvaluate(repo); got != tc.want.lanes {
				t.Errorf("%s, %s: RepoLanesEvaluate = %v, want %v", when, name, got, tc.want.lanes)
			}
			if got := len(opts.Promotions(repo)); (got == 1) != tc.want.on {
				t.Errorf("%s, %s: %d promotion rule(s), want the rule only while the switch is on (on=%v)", when, name, got, tc.want.on)
			}
		}
	}
	onWant := want{on: true, lanes: true}
	offWant := want{switchedOff: true, lanes: true}

	governorOpts := publishedGovernorOpts()
	check("published off", governorOpts, offWant, offWant)
	toggle(true)
	// The governor reads the repository as off until the next publish, but
	// not as switched off: it skips the repository with no observe-only pass.
	// The engine loop's lanes evaluate it, so the governor's stage pass still
	// waits for every lane there.
	check("published off, then switched on with no publish since", governorOpts, onWant, want{lanes: true})

	governorOpts = publishedGovernorOpts()
	check("published on", governorOpts, onWant, onWant)
	toggle(false)
	check("published on, then switched off with no publish since", governorOpts, offWant, offWant)
}

// In a sweep worker, cfg is the configuration snapshot the pass runs on and
// live is the hive's config. The switch is on only while both say on, so
// either one turns it off. The observe-only predicate is live's alone: a
// repository live still has on while the snapshot reads it off is skipped
// (not switched off), so the governor records no 090
// repo-auto-merge-disabled stage against heads the engine loop stages for
// merge. Promotions moves with the switch. The engine loop passes one config
// twice and a nil live means cfg, so both read cfg alone.
func TestRepoAutoMergeSwitchReadsBothConfigsWhenTheyDiffer(t *testing.T) {
	const repo = "acme/widget"
	build := func(on bool) *config.Config {
		cfg := &config.Config{}
		level := config.SelfMergeMinACMMLevel
		cfg.ACMMLevel = &level
		cfg.Project.Org = "acme"
		cfg.Project.Repos = []string{"widget"}
		cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "widget", AutoMerge: &on}}
		cfg.AutoMerge.Promotions = map[string][]config.PromotionRule{
			repo: {{Source: "main", Target: "stable", Authors: []string{"github-actions[bot]"}, HeadRefPrefix: "auto/promote-"}},
		}
		return cfg
	}
	// wantLanes is RepoLanesEvaluate: some driver's lanes evaluate the
	// repository into the shared stage tracker. At L6 that holds in every
	// combination, including the snapshot off with live on, where the
	// governor skips the repository but the engine loop's lanes evaluate it.
	for _, tc := range []struct {
		snapshot, live               bool
		wantOn, wantSwOff, wantLanes bool
		wantPromotionRules           int
	}{
		{snapshot: true, live: true, wantOn: true, wantSwOff: false, wantLanes: true, wantPromotionRules: 1},
		{snapshot: true, live: false, wantOn: false, wantSwOff: true, wantLanes: true, wantPromotionRules: 0},
		{snapshot: false, live: true, wantOn: false, wantSwOff: false, wantLanes: true, wantPromotionRules: 0},
		{snapshot: false, live: false, wantOn: false, wantSwOff: true, wantLanes: true, wantPromotionRules: 0},
	} {
		snapshot, live := build(tc.snapshot), build(tc.live)
		when := fmt.Sprintf("snapshot on=%v, live on=%v", tc.snapshot, tc.live)
		if got := len(promotionRulesFunc(snapshot, live)(repo)); got != tc.wantPromotionRules {
			t.Errorf("%s: promotionRulesFunc returned %d rule(s), want %d", when, got, tc.wantPromotionRules)
		}
		var opts automerge.Options
		applyStageDriverOptions(&opts, snapshot, live, sweepTestLogger(nil))
		if opts.RepoAutoMergeEnabled == nil || opts.RepoAutoMergeSwitchedOff == nil || opts.RepoLanesEvaluate == nil || opts.Promotions == nil {
			t.Fatalf("%s: RepoAutoMergeEnabled/RepoAutoMergeSwitchedOff/RepoLanesEvaluate/Promotions not wired", when)
		}
		if got := opts.RepoAutoMergeEnabled(repo); got != tc.wantOn {
			t.Errorf("%s: RepoAutoMergeEnabled = %v, want %v", when, got, tc.wantOn)
		}
		if got := opts.RepoAutoMergeSwitchedOff(repo); got != tc.wantSwOff {
			t.Errorf("%s: RepoAutoMergeSwitchedOff = %v, want %v", when, got, tc.wantSwOff)
		}
		if got := opts.RepoLanesEvaluate(repo); got != tc.wantLanes {
			t.Errorf("%s: RepoLanesEvaluate = %v, want %v", when, got, tc.wantLanes)
		}
		if got := len(opts.Promotions(repo)); got != tc.wantPromotionRules {
			t.Errorf("%s: Promotions returned %d rule(s), want %d", when, got, tc.wantPromotionRules)
		}

		// One config passed twice, or a nil live: that config's switch alone.
		for name, liveArg := range map[string]*config.Config{"same config": live, "nil live": nil} {
			var single automerge.Options
			applyStageDriverOptions(&single, live, liveArg, sweepTestLogger(nil))
			if got := single.RepoAutoMergeEnabled(repo); got != tc.live {
				t.Errorf("%s, %s: RepoAutoMergeEnabled = %v, want %v", when, name, got, tc.live)
			}
			if got := single.RepoAutoMergeSwitchedOff(repo); got != !tc.live {
				t.Errorf("%s, %s: RepoAutoMergeSwitchedOff = %v, want %v", when, name, got, !tc.live)
			}
			if got := single.RepoLanesEvaluate(repo); !got {
				t.Errorf("%s, %s: RepoLanesEvaluate = false, want true (the repository is on or switched off)", when, name)
			}
			if got := len(promotionRulesFunc(live, liveArg)(repo)); (got == 1) != tc.live {
				t.Errorf("%s, %s: promotionRulesFunc returned %d rule(s), want the rule only while the switch is on", when, name, got)
			}
		}
	}

	// Below L6 no driver's lanes reach the repository (auto-merge is off and
	// nothing is observed), so the stage pass has no lane to wait for.
	below := build(true)
	below.ACMMLevel = nil
	var opts automerge.Options
	applyStageDriverOptions(&opts, below, below, sweepTestLogger(nil))
	if opts.RepoLanesEvaluate == nil || opts.RepoLanesEvaluate(repo) {
		t.Error("below L6: RepoLanesEvaluate is nil or true, want false")
	}
}

// auto_merge.branch_updates reaches both stage drivers through the shared
// helper, with the config's defaults, and is read live
// (hivecommons/hive#26219).
func TestStageDriverOptionsWireBranchUpdates(t *testing.T) {
	cfg := &config.Config{}
	var opts automerge.Options
	applyStageDriverOptions(&opts, cfg, cfg, sweepTestLogger(nil))
	if opts.BranchUpdates == nil {
		t.Fatal("BranchUpdates not wired")
	}
	want := automerge.BranchUpdatePolicy{MaxPerRepoPerSweep: config.DefaultBranchUpdatesMaxPerRepoPerSweep, MergeReadyOnlyOnStrictBase: true}
	if got := opts.BranchUpdates(); got != want {
		t.Fatalf("default policy = %+v, want %+v", got, want)
	}
	off := false
	cfg.AutoMerge.BranchUpdates = config.BranchUpdatesAutoMergeConfig{MaxPerRepoPerSweep: 2, MergeReadyOnlyOnStrictBase: &off}
	want = automerge.BranchUpdatePolicy{MaxPerRepoPerSweep: 2}
	if got := opts.BranchUpdates(); got != want {
		t.Fatalf("policy after a config change = %+v, want %+v", got, want)
	}
}
