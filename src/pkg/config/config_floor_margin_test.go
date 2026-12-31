package config

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/sentinel"
	"github.com/hivecommons/hive/pkg/writeback"
)

// pkg/config sits right on the coverage gate's 90% default floor (89.9%
// measured on v5 HEAD), so any refactor that trims a covered line can fail
// v2-tests with no behavior change. These tests cover the pure accessors that
// were at 0% — theme wrappers, ACMM repo policy, contribute toggles, and the
// gateway key digest — to restore headroom above the floor.

// APIKeySHA256 must never leak the key: an empty key yields an empty digest
// (not the hash of ""), and a real key yields the exact lowercase hex SHA-256
// the gateway will compare against.
func TestAPIKeySHA256FloorMargin(t *testing.T) {
	if got := APIKeySHA256(""); got != "" {
		t.Errorf("APIKeySHA256(\"\") = %q, want empty", got)
	}
	key := "sk-hive-test-key"
	want := sha256.Sum256([]byte(key))
	if got := APIKeySHA256(key); got != hex.EncodeToString(want[:]) {
		t.Errorf("APIKeySHA256(%q) = %q, want %q", key, got, hex.EncodeToString(want[:]))
	}
	if got := APIKeySHA256(key); got != strings.ToLower(got) {
		t.Errorf("digest %q is not lowercase", got)
	}
}

// Bot and Dependabot filtering both default ON when unset (nil), honor an
// explicit false, and honor an explicit true.
func TestGitHubActivityFilterDefaults(t *testing.T) {
	off, on := false, true
	cases := []struct {
		name string
		g    GitHubActivityConfig
		bots bool
		dep  bool
	}{
		{"unset defaults on", GitHubActivityConfig{}, true, true},
		{"explicit off", GitHubActivityConfig{FilterBots: &off, FilterDependabot: &off}, false, false},
		{"explicit on", GitHubActivityConfig{FilterBots: &on, FilterDependabot: &on}, true, true},
	}
	for _, tc := range cases {
		if got := tc.g.BotsFiltered(); got != tc.bots {
			t.Errorf("%s: BotsFiltered() = %v, want %v", tc.name, got, tc.bots)
		}
		if got := tc.g.DependabotFiltered(); got != tc.dep {
			t.Errorf("%s: DependabotFiltered() = %v, want %v", tc.name, got, tc.dep)
		}
	}
}

// The already-done auto-close toggle is the opposite polarity of the cooldown
// toggle: unset means DISABLED (default action stays comment + label).
func TestIsContributeCloseAlreadyDone(t *testing.T) {
	on, off := true, false
	if (HubConfig{}).IsContributeCloseAlreadyDone() {
		t.Error("unset ContributeCloseAlreadyDone must default to false")
	}
	if !(HubConfig{ContributeCloseAlreadyDone: &on}).IsContributeCloseAlreadyDone() {
		t.Error("explicit true not honored")
	}
	if (HubConfig{ContributeCloseAlreadyDone: &off}).IsContributeCloseAlreadyDone() {
		t.Error("explicit false not honored")
	}
}

// The already-done hold falls back to the unverified hold, then the default,
// and is clamped to [min, max] days.
func TestContributeAlreadyDoneHoldDaysOrDefault(t *testing.T) {
	cases := []struct {
		name       string
		hold, unvf int
		want       int
	}{
		{"both unset -> default", 0, 0, contributeAlreadyDoneDefaultDays},
		{"falls back to unverified", 0, 14, 14},
		{"hold wins over unverified", 7, 14, 7},
		{"clamped to min", -3, 0, contributeAlreadyDoneDefaultDays},
		{"below min clamps up", 0, -1, contributeAlreadyDoneDefaultDays},
		{"above max clamps down", 4000, 0, contributeAlreadyDoneMaxDays},
	}
	for _, tc := range cases {
		h := HubConfig{
			ContributeAlreadyDoneHoldDays:           tc.hold,
			ContributeAlreadyDoneUnverifiedHoldDays: tc.unvf,
		}
		if got := h.ContributeAlreadyDoneHoldDaysOrDefault(); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

// EffectiveMaxLevel resolves the autonomy ceiling: unset means the global max,
// the hive ceiling caps it, and the result is clamped to [Min, Max]ACMMLevel.
func TestAutonomyEffectiveMaxLevel(t *testing.T) {
	cases := []struct {
		name         string
		max, ceiling int
		want         int
	}{
		{"unset means global max", 0, 0, MaxACMMLevel},
		{"ceiling caps", 0, 4, 4},
		{"explicit below ceiling", 3, 5, 3},
		{"explicit above ceiling capped", 6, 4, 4},
		{"never above global max", 99, 0, MaxACMMLevel},
		{"never below global min", -2, -2, MaxACMMLevel},
		{"ceiling below min clamps up", 5, 0, 5},
	}
	for _, tc := range cases {
		a := AutonomyConfig{MaxLevel: tc.max}
		if got := a.EffectiveMaxLevel(tc.ceiling); got != tc.want {
			t.Errorf("%s: EffectiveMaxLevel(%d) with MaxLevel=%d = %d, want %d",
				tc.name, tc.ceiling, tc.max, got, tc.want)
		}
	}
}

// OnDemandIsOperatorOwned fires only for the operator owner stamp.
func TestOnDemandIsOperatorOwned(t *testing.T) {
	if (AgentConfig{}).OnDemandIsOperatorOwned() {
		t.Error("unset owner must not read as operator-owned")
	}
	if !(AgentConfig{OnDemandOwner: FieldOwnerOperator}).OnDemandIsOperatorOwned() {
		t.Error("operator owner stamp not honored")
	}
}

// EffectiveFallback: empty means pinned; the two named policies and any other
// non-empty string pass through trimmed.
func TestReviewModelsEffectiveFallback(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ReviewModelsFallbackPinned},
		{"   ", ReviewModelsFallbackPinned},
		{ReviewModelsFallbackSkip, ReviewModelsFallbackSkip},
		{ReviewModelsFallbackRequiresHuman, ReviewModelsFallbackRequiresHuman},
		{"  gpt-fallback  ", "gpt-fallback"},
	}
	for _, tc := range cases {
		if got := (ReviewModelsConfig{Fallback: tc.in}).EffectiveFallback(); got != tc.want {
			t.Errorf("EffectiveFallback(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func acmmTestConfig(t *testing.T, hiveLevel int, policies ...RepoPolicy) *Config {
	t.Helper()
	dir := t.TempDir()
	hermeticPersistPaths(t, dir)
	cfg := &Config{
		SourcePath: filepath.Join(dir, "hive.yaml"),
		Project:    ProjectConfig{Org: "acme", Repos: []string{"console"}, RepoPolicies: policies},
		GitHub:     GitHubConfig{AppID: 3568013},
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{"scanner": {Backend: "claude"}},
		},
		Data: DataConfig{AgentsDir: t.TempDir()},
	}
	if hiveLevel > 0 {
		cfg.ACMMLevel = &hiveLevel
	}
	return cfg
}

// A repo policy may only LOWER the hive-wide ACMM level, never raise it, and
// with no hive level set the answer stays zero regardless of policy.
func TestEffectiveACMMLevelForRepo(t *testing.T) {
	lower, higher := 2, 6
	cfg := acmmTestConfig(t, 4,
		RepoPolicy{Repo: "console", ACMMLevel: &lower},
		RepoPolicy{Repo: "dashboard", ACMMLevel: &higher},
	)
	if got := cfg.EffectiveACMMLevelForRepo("console"); got != 2 {
		t.Errorf("policy below hive level: got %d, want 2", got)
	}
	if got := cfg.EffectiveACMMLevelForRepo("dashboard"); got != 4 {
		t.Errorf("policy above hive level must not raise it: got %d, want 4", got)
	}
	if got := cfg.EffectiveACMMLevelForRepo("unlisted"); got != 4 {
		t.Errorf("repo without policy: got %d, want hive level 4", got)
	}
	unleveled := acmmTestConfig(t, 0, RepoPolicy{Repo: "console", ACMMLevel: &lower})
	if got := unleveled.EffectiveACMMLevelForRepo("console"); got != 0 {
		t.Errorf("no hive level: got %d, want 0", got)
	}
}

// Pinning a repo's ACMM level persists to disk, is idempotent, and validates
// its input; RepoACMMPinned reads the same state back.
func TestSetRepoACMMPinnedAndSave(t *testing.T) {
	cfg := acmmTestConfig(t, 4)

	if cfg.RepoACMMPinned("console") {
		t.Fatal("fresh config reports console pinned")
	}
	changed, err := cfg.SetRepoACMMPinnedAndSave("console", true)
	if err != nil {
		t.Fatalf("SetRepoACMMPinnedAndSave: %v", err)
	}
	if !changed {
		t.Fatal("changed = false for a real pin")
	}
	if !cfg.RepoACMMPinned("console") {
		t.Fatal("pin not visible via RepoACMMPinned")
	}
	raw, err := os.ReadFile(cfg.SourcePath)
	if err != nil {
		t.Fatalf("reading persisted config: %v", err)
	}
	if !strings.Contains(string(raw), "acmm_pinned") {
		t.Errorf("persisted config missing acmm_pinned:\n%s", raw)
	}

	// Re-pinning is a no-op and must not rewrite the file.
	changed, err = cfg.SetRepoACMMPinnedAndSave("console", true)
	if err != nil || changed {
		t.Fatalf("re-pin: changed=%v err=%v, want false,nil", changed, err)
	}
	// Unpinning an unknown repo is also a no-op.
	changed, err = cfg.SetRepoACMMPinnedAndSave("never-pinned", false)
	if err != nil || changed {
		t.Fatalf("unpin unknown: changed=%v err=%v, want false,nil", changed, err)
	}
	// Unpin flips the stored policy back.
	changed, err = cfg.SetRepoACMMPinnedAndSave("console", false)
	if err != nil || !changed {
		t.Fatalf("unpin: changed=%v err=%v, want true,nil", changed, err)
	}
	if cfg.RepoACMMPinned("console") {
		t.Fatal("console still pinned after unpin")
	}

	if _, err := cfg.SetRepoACMMPinnedAndSave("   ", true); err == nil {
		t.Error("blank repo accepted")
	}
	var nilCfg *Config
	if _, err := nilCfg.SetRepoACMMPinnedAndSave("console", true); err == nil {
		t.Error("nil config accepted")
	}
}

// The config-side theme wrappers must stay faithful one-line delegates: the
// catalog is non-empty, the default id resolves as a builtin and canonicalizes
// to itself, Effective honors DashboardConfig, and CSS/ETag digests are
// non-empty and distinct between full and preview renders.
func TestDashboardThemeWrappers(t *testing.T) {
	catalog := DashboardThemeCatalog()
	if len(catalog) == 0 {
		t.Fatal("empty theme catalog")
	}
	def := DefaultDashboardThemeID()
	if def == "" {
		t.Fatal("empty default theme id")
	}
	if got := CanonicalDashboardThemeID(def); got != def {
		t.Errorf("CanonicalDashboardThemeID(%q) = %q, want identity", def, got)
	}
	th, ok := DashboardThemeBuiltin(def)
	if !ok {
		t.Fatalf("default theme %q is not a builtin", def)
	}
	if _, ok := DashboardThemeBuiltin("no-such-theme-xyz"); ok {
		t.Error("unknown id reported as builtin")
	}

	eff, err := DashboardThemeEffective(DashboardConfig{Theme: def})
	if err != nil {
		t.Fatalf("DashboardThemeEffective: %v", err)
	}
	if eff.ID != th.ID {
		t.Errorf("effective theme id %q, want %q", eff.ID, th.ID)
	}

	css, err := DashboardThemeCSS(th)
	if err != nil || css == "" {
		t.Fatalf("DashboardThemeCSS: css empty or err %v", err)
	}
	preview, err := DashboardThemePreviewCSS(th)
	if err != nil || preview == "" {
		t.Fatalf("DashboardThemePreviewCSS: css empty or err %v", err)
	}
	etag, err := DashboardThemeETag(th)
	if err != nil || etag == "" {
		t.Fatalf("DashboardThemeETag: etag empty or err %v", err)
	}
	previewETag, err := DashboardThemePreviewETag(th)
	if err != nil || previewETag == "" {
		t.Fatalf("DashboardThemePreviewETag: etag empty or err %v", err)
	}
	if etag == previewETag && css != preview {
		t.Error("full and preview CSS differ but share an ETag")
	}
}

// A second batch for the same floor: v6's base commits can grow pkg/config
// with helpers whose only callers live in other packages (cmd/hive, the stage
// engine, the dashboard), so the per-package profile never sees them
// exercised and the package slips under its 90% floor on an otherwise-clean
// branch. The tests below pin the pre-existing contracts of that shape.

// The merge-hotspot advisor defaults on, its numeric knobs fall back to their
// documented defaults when unset or non-positive, and explicit values pass
// through unchanged.
func TestHotspotAdvisorDefaults(t *testing.T) {
	off, on := false, true
	if !(GovernorConfig{}).HotspotIssuesEnabled() {
		t.Error("unset HotspotEnabled must default to true")
	}
	if (GovernorConfig{HotspotEnabled: &off}).HotspotIssuesEnabled() {
		t.Error("explicit false not honored")
	}
	if !(GovernorConfig{HotspotEnabled: &on}).HotspotIssuesEnabled() {
		t.Error("explicit true not honored")
	}

	set := GovernorConfig{
		HotspotWindowDays:  30,
		HotspotMinPRs:      2,
		HotspotMinOverlaps: 9,
		HotspotMinLines:    42,
		HotspotRefileDays:  90,
		HotspotMaxOpen:     4,
		HotspotMaxPerPass:  3,
	}
	for _, tc := range []struct {
		name string
		got  int
		want int
	}{
		{"window days", set.HotspotWindowDaysOrDefault(), 30},
		{"min PRs", set.HotspotMinPRsOrDefault(), 2},
		{"min overlaps", set.HotspotMinOverlapsOrDefault(), 9},
		{"min lines", set.HotspotMinLinesOrDefault(), 42},
		{"refile days", set.HotspotRefileDaysOrDefault(), 90},
		{"max open", set.HotspotMaxOpenOrDefault(), 4},
		{"max per pass", set.HotspotMaxPerPassOrDefault(), 3},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, tc.got, tc.want)
		}
	}

	unset := GovernorConfig{}
	for _, tc := range []struct {
		name string
		got  int
		want int
	}{
		{"window days", unset.HotspotWindowDaysOrDefault(), DefaultHotspotWindowDays},
		{"min PRs", unset.HotspotMinPRsOrDefault(), DefaultHotspotMinPRs},
		{"min overlaps", unset.HotspotMinOverlapsOrDefault(), DefaultHotspotMinOverlaps},
		{"min lines", unset.HotspotMinLinesOrDefault(), DefaultHotspotMinLines},
		{"refile days", unset.HotspotRefileDaysOrDefault(), DefaultHotspotRefileDays},
		{"max open", unset.HotspotMaxOpenOrDefault(), DefaultHotspotMaxOpen},
		{"max per pass", unset.HotspotMaxPerPassOrDefault(), DefaultHotspotMaxPerPass},
	} {
		if tc.got != tc.want {
			t.Errorf("unset %s: got %d, want %d", tc.name, tc.got, tc.want)
		}
	}
	if got := (GovernorConfig{HotspotMinPRs: -1}).HotspotMinPRsOrDefault(); got != DefaultHotspotMinPRs {
		t.Errorf("negative min PRs: got %d, want default %d", got, DefaultHotspotMinPRs)
	}
}

// StallAfterDuration: unset, unparsable, zero and negative values all keep
// the fix-loop stall detector off; a positive duration passes through.
func TestFixLoopStallAfterDuration(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{
		{"", 0},
		{"0", 0},
		{"-1h", 0},
		{"not-a-duration", 0},
		{"2h", 2 * time.Hour},
		{"  30m ", 30 * time.Minute},
	} {
		if got := (FixLoopDecisionsConfig{StallAfter: tc.in}).StallAfterDuration(); got != tc.want {
			t.Errorf("StallAfterDuration(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// OwnerActionNudgeIntervalDuration falls back to the documented default when
// unset or unparsable.
func TestOwnerActionNudgeIntervalDuration(t *testing.T) {
	if got := (DecisionsConfig{}).OwnerActionNudgeIntervalDuration(); got != DefaultOwnerActionNudgeInterval {
		t.Errorf("unset: got %v, want %v", got, DefaultOwnerActionNudgeInterval)
	}
	if got := (DecisionsConfig{OwnerActionNudgeInterval: "5h"}).OwnerActionNudgeIntervalDuration(); got != 5*time.Hour {
		t.Errorf("explicit: got %v, want 5h", got)
	}
	if got := (DecisionsConfig{OwnerActionNudgeInterval: "junk"}).OwnerActionNudgeIntervalDuration(); got != DefaultOwnerActionNudgeInterval {
		t.Errorf("unparsable: got %v, want default %v", got, DefaultOwnerActionNudgeInterval)
	}
}

// WritebackPolicy snapshots the write-back gate with the live project org
// applied, so a bare repo lookup resolves against the owner-qualified
// per-repo override.
func TestWritebackPolicyAppliesRepoOwner(t *testing.T) {
	cfg := &Config{
		Project: ProjectConfig{Org: "acme"},
		Writeback: writeback.Config{
			PerRepo: map[string]writeback.RepoOverride{
				"acme/alpha": {Mode: writeback.RepoModeOff},
			},
		},
	}
	pol := cfg.WritebackPolicy()
	if got := pol.RepoModeFor("alpha"); got != writeback.RepoModeOff {
		t.Errorf("RepoModeFor(alpha) = %q, want %q", got, writeback.RepoModeOff)
	}
	if got := pol.RepoModeFor("beta"); got != writeback.RepoModeDefault {
		t.Errorf("RepoModeFor(beta) = %q, want default", got)
	}
}

// SaveWritebackEdit publishes the edit only after its persistence succeeds:
// with no source path there is nothing to persist, and a refused save rolls
// the policy back to its previous value.
func TestSaveWritebackEditPersistence(t *testing.T) {
	cfg := &Config{Project: ProjectConfig{Org: "acme"}}
	var gotOrg string
	if err := cfg.SaveWritebackEdit(func(w *writeback.Config, org string) {
		gotOrg = org
		w.PerRepo = map[string]writeback.RepoOverride{
			"acme/alpha": {Mode: writeback.RepoModeIssuesOnly},
		}
	}); err != nil {
		t.Fatalf("SaveWritebackEdit without a source path: %v", err)
	}
	if gotOrg != "acme" {
		t.Errorf("edit saw org %q, want acme", gotOrg)
	}
	if got := cfg.Writeback.PerRepo["acme/alpha"].Mode; got != writeback.RepoModeIssuesOnly {
		t.Errorf("edit not applied in memory: %q", got)
	}

	// A save the guard refuses (empty project.org) must not keep the edit.
	refused := &Config{SourcePath: filepath.Join(t.TempDir(), "hive.yaml")}
	if err := refused.SaveWritebackEdit(func(w *writeback.Config, org string) {
		w.PerRepo = map[string]writeback.RepoOverride{
			"acme/alpha": {Mode: writeback.RepoModeOff},
		}
	}); err == nil {
		t.Fatal("save with empty project.org succeeded")
	}
	if refused.Writeback.PerRepo != nil {
		t.Errorf("edit survived a refused save: %v", refused.Writeback.PerRepo)
	}
}

// WriteSurfaceEnforceLanes returns nil for a nil config and an empty list,
// and a copy the caller may keep while a reload swaps the config's slice.
func TestWriteSurfaceEnforceLanesSnapshot(t *testing.T) {
	var nilCfg *Config
	if lanes := nilCfg.WriteSurfaceEnforceLanes(); lanes != nil {
		t.Errorf("nil config: got %v, want nil", lanes)
	}
	if lanes := (&Config{}).WriteSurfaceEnforceLanes(); lanes != nil {
		t.Errorf("empty enforce list: got %v, want nil", lanes)
	}
	cfg := &Config{WriteSurface: WriteSurfaceConfig{Enforce: []string{"scanner", "reviewer"}}}
	lanes := cfg.WriteSurfaceEnforceLanes()
	if !reflect.DeepEqual(lanes, []string{"scanner", "reviewer"}) {
		t.Errorf("lanes = %v, want [scanner reviewer]", lanes)
	}
	lanes[0] = "mutated"
	if cfg.WriteSurface.Enforce[0] != "scanner" {
		t.Error("returned slice aliases the config's enforce list")
	}
}

// ValidateSentinel accepts a refinement naming a known shape and rejects a
// blank path or shape, an unknown shape, and a duplicate (path, shape) pair.
func TestValidateSentinelRefinements(t *testing.T) {
	if len(sentinel.RefinableShapes) == 0 {
		t.Fatal("sentinel.RefinableShapes is empty")
	}
	shape := sentinel.RefinableShapes[0]
	if err := ValidateSentinel(SentinelConfig{
		Refinements: []SentinelRefinement{{Path: "package.json", Shape: shape}},
	}); err != nil {
		t.Fatalf("valid refinement rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		r    SentinelRefinement
		want string
	}{
		{"blank path", SentinelRefinement{Path: "  ", Shape: shape}, "must name both a path and a shape"},
		{"blank shape", SentinelRefinement{Path: "package.json", Shape: ""}, "must name both a path and a shape"},
		{"unknown shape", SentinelRefinement{Path: "package.json", Shape: "no-such-shape"}, "unknown refinement shape"},
	} {
		err := ValidateSentinel(SentinelConfig{Refinements: []SentinelRefinement{tc.r}})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
	err := ValidateSentinel(SentinelConfig{Refinements: []SentinelRefinement{
		{Path: "package.json", Shape: shape},
		{Path: "package.json", Shape: shape},
	}})
	if err == nil || !strings.Contains(err.Error(), "duplicate refinement") {
		t.Errorf("duplicate refinement: err = %v, want it to mention duplicate", err)
	}
}

// SentinelRefinableShapes mirrors the shape list without importing
// pkg/sentinel and returns a fresh copy on every call.
func TestSentinelRefinableShapesCopy(t *testing.T) {
	got := SentinelRefinableShapes()
	if !reflect.DeepEqual(got, sentinel.RefinableShapes) {
		t.Errorf("SentinelRefinableShapes() = %v, want %v", got, sentinel.RefinableShapes)
	}
	if len(got) == 0 {
		t.Fatal("empty refinable shapes")
	}
	got[0] = "mutated"
	if sentinel.RefinableShapes[0] == "mutated" {
		t.Error("SentinelRefinableShapes aliases sentinel.RefinableShapes")
	}
}

// EvaluatorConfig carries the operator's refinements into the pure
// evaluator's config unchanged.
func TestSentinelEvaluatorConfigRefinements(t *testing.T) {
	ec := SentinelConfig{
		Refinements: []SentinelRefinement{{Path: "package.json", Shape: sentinel.ShapeWorkflowNonPermission}},
	}.EvaluatorConfig()
	if len(ec.Refinements) != 1 ||
		ec.Refinements[0].Path != "package.json" ||
		ec.Refinements[0].Shape != sentinel.ShapeWorkflowNonPermission {
		t.Errorf("refinements not carried: %+v", ec.Refinements)
	}
}

// MinReleasesOrDefault resolves the auto-refine release floor: an explicit
// positive value wins, anything else takes the default.
func TestSentinelAutoRefineMinReleasesOrDefault(t *testing.T) {
	if got := (SentinelAutoRefine{MinReleases: 5}).MinReleasesOrDefault(); got != 5 {
		t.Errorf("explicit: got %d, want 5", got)
	}
	if got := (SentinelAutoRefine{}).MinReleasesOrDefault(); got != DefaultSentinelAutoRefineMinReleases {
		t.Errorf("unset: got %d, want %d", got, DefaultSentinelAutoRefineMinReleases)
	}
}

// SetProjectOrg keeps owner changes synchronized with config saves and
// write-back lookups.
func TestSetProjectOrg(t *testing.T) {
	cfg := &Config{Project: ProjectConfig{Org: "old"}}
	cfg.SetProjectOrg("acme")
	if cfg.Project.Org != "acme" {
		t.Errorf("Project.Org = %q, want acme", cfg.Project.Org)
	}
}

// EffectiveModel prefers the configured model over the provider default, and
// a nil config resolves to no Jev key.
func TestJevEffectiveModelAndNilResolve(t *testing.T) {
	if got := (JevConfig{Model: "  provider-x  "}).EffectiveModel(); got != "provider-x" {
		t.Errorf("EffectiveModel(explicit) = %q, want provider-x", got)
	}
	var nilCfg *Config
	if got := nilCfg.ResolveJevAPIKey(); got != "" {
		t.Errorf("ResolveJevAPIKey(nil) = %q, want empty", got)
	}
}

// NormalizeDisabledReposForRepos leaves an empty disabled list untouched,
// drops blank entries, collapses duplicates after normalization, leaves a
// short name that is ambiguous across orgs exactly as spelled, never
// rewrites wildcard repo entries, and has nothing to qualify with when no
// org is configured.
func TestNormalizeDisabledReposEdgeCases(t *testing.T) {
	if out, changed := NormalizeDisabledReposForRepos("acme", []string{"alpha"}, nil); changed || len(out) != 0 {
		t.Errorf("no disabled repos: out=%v changed=%v, want none/unchanged", out, changed)
	}

	out, changed := NormalizeDisabledReposForRepos("acme", []string{"alpha"}, []string{"alpha", "  ", "alpha"})
	if !changed || !reflect.DeepEqual(out, []string{"acme/alpha"}) {
		t.Errorf("blank and duplicate entries: out=%v changed=%v, want [acme/alpha]/true", out, changed)
	}

	out, changed = NormalizeDisabledReposForRepos("acme", []string{"acme/alpha", "other/alpha"}, []string{"alpha"})
	if changed || !reflect.DeepEqual(out, []string{"alpha"}) {
		t.Errorf("ambiguous short name: out=%v changed=%v, want [alpha]/false", out, changed)
	}

	out, changed = NormalizeDisabledReposForRepos("acme", []string{"*", "beta"}, []string{"beta"})
	if !changed || !reflect.DeepEqual(out, []string{"acme/beta"}) {
		t.Errorf("wildcard repo entry: out=%v changed=%v, want [acme/beta]/true", out, changed)
	}

	if out, changed = NormalizeDisabledReposForRepos("", []string{"alpha"}, []string{"beta"}); changed || !reflect.DeepEqual(out, []string{"beta"}) {
		t.Errorf("no org: out=%v changed=%v, want [beta]/false", out, changed)
	}
}
