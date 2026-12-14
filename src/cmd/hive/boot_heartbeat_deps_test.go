package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/cruxtest"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/governor"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// bootHeartbeatFake records what bootHeartbeatWith asked for. The collector
// and the hub→spoke callbacks are captured, not run.
type bootHeartbeatFake struct {
	deps bootHeartbeatDeps
	log  bytes.Buffer

	identity        []any
	heartbeatURL    string
	interval        time.Duration
	collect         spoke.StatusCollector
	callbacks       []any
	taskURL         string
	taskCollect     spoke.TaskStatusCollector
	heartbeatStarts int
}

func newBootHeartbeatFake() *bootHeartbeatFake {
	f := &bootHeartbeatFake{}
	f.deps = bootHeartbeatDeps{
		publishIdentity: func(hiveID, org, primaryRepo string, repos []string, reporter, startedAt, gitHash string) {
			f.identity = []any{hiveID, org, primaryRepo, repos, reporter, startedAt, gitHash}
		},
		startHeartbeat: func(_ context.Context, hubURL string, collect spoke.StatusCollector, interval time.Duration, _ *slog.Logger, callbacks ...any) {
			f.heartbeatStarts++
			f.heartbeatURL, f.collect, f.interval, f.callbacks = hubURL, collect, interval, callbacks
		},
		startTaskStatusPush: func(_ context.Context, hubURL string, collect spoke.TaskStatusCollector, _ *slog.Logger) {
			f.taskURL, f.taskCollect = hubURL, collect
		},
	}
	return f
}

// callback returns the single callback of type T the phase registered.
func heartbeatCallback[T any](t *testing.T, f *bootHeartbeatFake) T {
	t.Helper()
	var found []T
	for _, cb := range f.callbacks {
		if v, ok := cb.(T); ok {
			found = append(found, v)
		}
	}
	if len(found) != 1 {
		var zero T
		t.Fatalf("registered %d callbacks of type %T, want exactly 1", len(found), zero)
	}
	return found[0]
}

func bootHeartbeatConfig() *config.Config {
	cfg := &config.Config{}
	cfg.HiveID = "boot-heartbeat-test"
	cfg.Project.Org = "acme"
	cfg.Project.PrimaryRepo = "widgets"
	cfg.Project.Repos = []string{"widgets", "gadgets"}
	cfg.Hub.Enabled = true
	cfg.Hub.URL = "https://hub.example.test"
	cfg.Agents = map[string]config.AgentConfig{}
	return cfg
}

func newBootHeartbeatBoot(t *testing.T, f *bootHeartbeatFake, cfg *config.Config) *boot {
	t.Helper()
	t.Setenv("HIVE_HUB_URL", "")
	t.Setenv("HIVE_CLUSTER_ID", "")
	t.Setenv(config.TaskStatusPushEnvVar, "")
	logger := slog.New(slog.NewTextHandler(&f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b := &boot{
		ctx:                     ctx,
		cfg:                     cfg,
		logger:                  logger,
		startTime:               time.Now(),
		reporterName:            "test-host/1",
		processStartedAt:        time.Now(),
		repoTargetMisconfigured: func() bool { return false },
		repoTargetIssueMessage:  func() string { return "" },
		gov:                     governor.New(cfg.Governor, cfg.Agents, logger),
		agentMgr:                cruxtest.NewRuntime(cfg.Agents, logger, crux.ProjectContext{}),
		dashSrv:                 dashboard.NewServer(0, logger),
		onDemandFromPack:        map[string]bool{},
	}
	b.wireBootClosures()
	return b
}

func TestBootHeartbeatWith_NoHubStartsNothing(t *testing.T) {
	for name, mutate := range map[string]func(*config.Config){
		"disabled": func(c *config.Config) { c.Hub.Enabled = false },
		"no url":   func(c *config.Config) { c.Hub.URL = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newBootHeartbeatFake()
			cfg := bootHeartbeatConfig()
			mutate(cfg)
			b := newBootHeartbeatBoot(t, f, cfg)

			b.bootHeartbeatWith(f.deps)

			if f.identity != nil || f.heartbeatStarts != 0 || f.taskCollect != nil {
				t.Fatal("a hive with no hub to beat to must not publish or start push loops")
			}
		})
	}
}

func TestBootHeartbeatWith_EnvHubTargetOverridesConfigAndIsWrittenBack(t *testing.T) {
	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	cfg.Hub.Enabled = false
	b := newBootHeartbeatBoot(t, f, cfg)
	t.Setenv("HIVE_HUB_URL", "https://env-hub.example.test")
	t.Setenv("HIVE_CLUSTER_ID", "cluster-42")

	b.bootHeartbeatWith(f.deps)

	if !cfg.Hub.Enabled || cfg.Hub.URL != "https://env-hub.example.test" || cfg.Hub.ClusterID != "cluster-42" {
		t.Fatalf("resolved hub target not written back to cfg.Hub: %+v", cfg.Hub)
	}
	if f.heartbeatURL != "https://env-hub.example.test" || f.taskURL != f.heartbeatURL {
		t.Fatalf("push loops aimed at %q / %q, want the env hub", f.heartbeatURL, f.taskURL)
	}
}

func TestBootHeartbeatWith_PublishesIdentityBeforeTheLoopAndWiresEveryCallback(t *testing.T) {
	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	b := newBootHeartbeatBoot(t, f, cfg)

	b.bootHeartbeatWith(f.deps)

	if f.identity == nil {
		t.Fatal("identity not published — a spoke whose first collect times out would read OFFLINE")
	}
	if f.identity[0] != cfg.HiveID || f.identity[1] != cfg.Project.Org || f.identity[2] != cfg.Project.PrimaryRepo {
		t.Fatalf("identity = %v, want hive/org/primary repo from cfg", f.identity)
	}
	if f.heartbeatStarts != 1 || f.interval != heartbeatSendInterval || f.collect == nil {
		t.Fatalf("heartbeat starts=%d interval=%v collect=%v; want one loop at the fixed cadence", f.heartbeatStarts, f.interval, f.collect != nil)
	}
	if f.interval >= 5*time.Minute {
		t.Fatalf("interval %v is not under the hub's 5-minute staleness threshold", f.interval)
	}
	// One of each hub→spoke callback; a missing one is a silently-ignored
	// instruction on every heartbeat-only spoke.
	heartbeatCallback[spoke.RestartSpokeCallback](t, f)
	heartbeatCallback[spoke.UpgradeCallback](t, f)
	heartbeatCallback[spoke.GitHubAppConfigCallback](t, f)
	heartbeatCallback[spoke.HubBannerCallback](t, f)
	heartbeatCallback[spoke.UpgradePolicyCallback](t, f)
	heartbeatCallback[spoke.VisibilityCallback](t, f)
	heartbeatCallback[spoke.SwitchBranchCallback](t, f)
	heartbeatCallback[spoke.AgentRestartResetCallback](t, f)
	heartbeatCallback[spoke.BreakerCallback](t, f)
	heartbeatCallback[spoke.AuthorizedUsersCallback](t, f)
	heartbeatCallback[spoke.ProjectConfigCallback](t, f)
	heartbeatCallback[spoke.GatewayConfigCallback](t, f)
	heartbeatCallback[spoke.ClusterIDCallback](t, f)
	heartbeatCallback[spoke.FreshStatusCollector](t, f)
	heartbeatCallback[spoke.UpgradeAnnounceCallback](t, f)
	heartbeatCallback[spoke.PermissionsSignalCallback](t, f)
	heartbeatCallback[spoke.SkinUpdatesCallback](t, f)
	activity := heartbeatCallback[spoke.ActivitySource](t, f)
	if len(f.callbacks) != 18 {
		t.Fatalf("registered %d callbacks, want 18 (one of each)", len(f.callbacks))
	}
	// hub.activity is self-hosted opt-in: this config is not hosted, so the
	// digest stays off until the operator enables it, and the options are
	// read per build so a reload applies without restarting the loop.
	if opts := activity.Options(); opts.Enabled {
		t.Fatalf("self-hosted activity options = %+v, want disabled by default", opts)
	}
	on := true
	cfg.Hub.Activity = config.HubActivityConfig{Enabled: &on, MaxItems: 40, SharePrivate: true}
	if opts := activity.Options(); !opts.Enabled || opts.MaxItems != 40 || !opts.SharePrivate {
		t.Fatalf("opted-in activity options = %+v, want enabled with the configured cap and share_private", opts)
	}
	if items, ok := activity.Items(context.Background()); ok || items != nil {
		t.Fatalf("activity items before any status = %v, %v; want none", items, ok)
	}
	activity.Subscribe(func() {})
	activity.Subscribe(nil)

	// The collector honours a runtime hub.enabled=false without being torn
	// down: it returns nil so StartHeartbeat skips the beat.
	cfg.Hub.Enabled = false
	if p := f.collect(); p != nil {
		t.Fatalf("collect() with hub disabled = %+v, want nil", p)
	}
}

func TestBootHeartbeatWith_CallbacksReconcileRunningConfig(t *testing.T) {
	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	cfg.Dashboard.AuthorizedUsers = []string{"alice"}
	b := newBootHeartbeatBoot(t, f, cfg)
	b.bootHeartbeatWith(f.deps)

	heartbeatCallback[spoke.VisibilityCallback](t, f)(true)
	if !cfg.Hub.IsPublic || !strings.Contains(f.log.String(), "hub overrode visibility") {
		t.Fatal("visibility override not applied/logged")
	}
	f.log.Reset()
	heartbeatCallback[spoke.VisibilityCallback](t, f)(true)
	if strings.Contains(f.log.String(), "hub overrode visibility") {
		t.Fatal("unchanged visibility logged as an override")
	}

	users := heartbeatCallback[spoke.AuthorizedUsersCallback](t, f)
	users([]string{"bob"}, map[string]string{"bob": "Bob"})
	if !sameStringSlice(cfg.Dashboard.AuthorizedUsers, []string{"bob"}) || cfg.Dashboard.AuthorizedUserNames["bob"] != "Bob" {
		t.Fatalf("authorized users not reconciled: %v %v", cfg.Dashboard.AuthorizedUsers, cfg.Dashboard.AuthorizedUserNames)
	}
	f.log.Reset()
	users([]string{"bob"}, nil)
	if strings.Contains(f.log.String(), "authorized users updated") {
		t.Fatal("unchanged allowlist logged as an update")
	}
	if cfg.Dashboard.AuthorizedUserNames != nil {
		t.Fatal("cosmetic names must follow the hub even to nil")
	}

	// Banner set/clear and upgrade policy are pass-throughs to the dashboard;
	// they must accept the hub's nil ("clear") spelling.
	banner := heartbeatCallback[spoke.HubBannerCallback](t, f)
	banner(&spoke.HubBanner{ID: "b1", Message: "maintenance", Color: "amber"})
	banner(nil)
	heartbeatCallback[spoke.UpgradePolicyCallback](t, f)(&spoke.HeartbeatUpgradePolicy{HubManaged: true})
	heartbeatCallback[spoke.UpgradePolicyCallback](t, f)(nil)
	// A hub roll announce (#15788) lands on the dashboard as an in-flight
	// upgrade so the operator sees the animation before the kill.
	heartbeatCallback[spoke.UpgradeAnnounceCallback](t, f)(&spoke.UpgradeAnnounce{Target: "0123456789abcdef", Source: spoke.UpgradeSourceHub})
	if p := b.dashSrv.AnnounceRestart(time.Now()); p.Target != "0123456" || p.Source != spoke.UpgradeSourceHub {
		t.Fatalf("announce did not reach the dashboard: %+v", p)
	}

	// Unknown agent: warn, never panic — the hub may name an agent this
	// spoke's pack no longer has.
	f.log.Reset()
	heartbeatCallback[spoke.AgentRestartResetCallback](t, f)("ghost")
	if !strings.Contains(f.log.String(), "agent restart reset from hub failed") {
		t.Fatalf("missing-agent reset not reported:\n%s", f.log.String())
	}

	// A gateway delivery without a key is a no-op, not an error.
	f.log.Reset()
	gw := heartbeatCallback[spoke.GatewayConfigCallback](t, f)
	gw(nil)
	gw(&spoke.HeartbeatGatewayConfig{Name: "openrouter"})
	if strings.Contains(f.log.String(), "failed to apply hub-delivered gateway") {
		t.Fatal("keyless gateway delivery treated as an apply")
	}
}

// #15092: a hub "Pause hive" / "Resume hive" click reaches the spoke as
// HeartbeatResponse.Breaker and must drive the same fleet breaker as the
// dashboard's top-bar ⏸ button; anything else is ignored, never applied.
func TestBootHeartbeatWith_BreakerCallbackDrivesFleetBreaker(t *testing.T) {
	f := newBootHeartbeatFake()
	b := newBootHeartbeatBoot(t, f, bootHeartbeatConfig())
	b.bootHeartbeatWith(f.deps)
	apply := heartbeatCallback[spoke.BreakerCallback](t, f)

	apply(spoke.BreakerEngage)
	if engaged, _ := b.agentMgr.BreakerState(); !engaged {
		t.Fatal("engage from hub did not engage the fleet breaker")
	}
	if !strings.Contains(f.log.String(), "fleet breaker engaged from hub") {
		t.Fatalf("engage not audited:\n%s", f.log.String())
	}

	apply("bogus")
	if engaged, _ := b.agentMgr.BreakerState(); !engaged {
		t.Fatal("an unknown instruction changed the breaker")
	}
	if !strings.Contains(f.log.String(), "unknown breaker instruction from hub") {
		t.Fatalf("unknown instruction not reported:\n%s", f.log.String())
	}

	apply(spoke.BreakerRelease)
	if engaged, _ := b.agentMgr.BreakerState(); engaged {
		t.Fatal("release from hub did not release the fleet breaker")
	}
	if !strings.Contains(f.log.String(), "fleet breaker released from hub") {
		t.Fatalf("release not audited:\n%s", f.log.String())
	}
}

func TestBootHeartbeatWith_ClusterIDCallbackAdoptsAndPersistsWhenEmpty(t *testing.T) {
	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	cfg.RemovedAgents = []string{"retired"}
	cfg.SourcePath = filepath.Join(t.TempDir(), "hive.yaml")
	b := newBootHeartbeatBoot(t, f, cfg)
	b.bootHeartbeatWith(f.deps)

	adopt := heartbeatCallback[spoke.ClusterIDCallback](t, f)
	adopt("vllm-d")
	if cfg.Hub.ClusterID != "vllm-d" {
		t.Fatalf("cluster id = %q, want the hub-delivered vllm-d", cfg.Hub.ClusterID)
	}
	if !strings.Contains(f.log.String(), "adopted cluster_id from hub heartbeat") {
		t.Fatalf("adoption not logged:\n%s", f.log.String())
	}
	saved, err := os.ReadFile(cfg.SourcePath)
	if err != nil {
		t.Fatalf("adopted cluster id not persisted: %v", err)
	}
	if !strings.Contains(string(saved), "cluster_id: vllm-d") {
		t.Fatalf("hive.yaml lacks the adopted cluster id:\n%s", saved)
	}
	if !shouldCollectHeartbeatClusterHealth(cfg.Hub.ClusterID) {
		t.Fatal("adopted cluster id must turn on cluster_health for the next beat")
	}
}

func TestBootHeartbeatWith_ClusterIDCallbackKeepsConfiguredID(t *testing.T) {
	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	cfg.Hub.ClusterID = "hive-oke"
	b := newBootHeartbeatBoot(t, f, cfg)
	b.bootHeartbeatWith(f.deps)

	heartbeatCallback[spoke.ClusterIDCallback](t, f)("vllm-d")
	if cfg.Hub.ClusterID != "hive-oke" {
		t.Fatalf("configured cluster id overridden to %q", cfg.Hub.ClusterID)
	}
	if strings.Contains(f.log.String(), "adopted cluster_id from hub heartbeat") {
		t.Fatal("a configured cluster id was reported as adopted")
	}
}

func TestBootHeartbeatWith_TaskStatusPayloadCarriesHiveID(t *testing.T) {
	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	b := newBootHeartbeatBoot(t, f, cfg)
	b.bootHeartbeatWith(f.deps)

	if f.taskCollect == nil {
		t.Fatal("task-status push not started")
	}
	p := f.taskCollect()
	if p == nil || p.HiveID != cfg.HiveID {
		t.Fatalf("task-status payload = %+v, want HiveID %q", p, cfg.HiveID)
	}
	if p.Leaderboard == nil {
		t.Fatal("Leaderboard must be an empty slice, not nil, so the hub sees [] rather than null")
	}
}

func TestBootHeartbeatWith_TaskStatusSwitchPreservesControlPlane(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setting *bool
		env     string
		want    bool
	}{
		{"default on", nil, "", true},
		{"config off", heartbeatTaskPushBool(false), "", false},
		{"config on", heartbeatTaskPushBool(true), "", true},
		{"env off", heartbeatTaskPushBool(true), "false", false},
		{"env on", heartbeatTaskPushBool(false), "true", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBootHeartbeatFake()
			cfg := bootHeartbeatConfig()
			cfg.Hub.TaskStatusPush = tc.setting
			b := newBootHeartbeatBoot(t, f, cfg)
			t.Setenv(config.TaskStatusPushEnvVar, tc.env)
			b.bootHeartbeatWith(f.deps)

			if got := f.taskCollect != nil; got != tc.want {
				t.Fatalf("task-status loop started = %v, want %v", got, tc.want)
			}
			if f.heartbeatStarts != 1 || f.collect == nil || f.identity == nil {
				t.Fatal("task-status switch must preserve core heartbeat and identity")
			}
			heartbeatCallback[spoke.UpgradePolicyCallback](t, f)
			heartbeatCallback[spoke.ProjectConfigCallback](t, f)
			heartbeatCallback[spoke.GitHubAppConfigCallback](t, f)
			if !tc.want && !strings.Contains(f.log.String(), "task-status push disabled by operator") {
				t.Fatal("disabled task-status loop must be logged")
			}
		})
	}
}

func heartbeatTaskPushBool(v bool) *bool { return &v }

// slowSessionRuntime makes every SessionMissing take delay, standing in for a
// tmux that answers slowly on a loaded node.
type slowSessionRuntime struct {
	hostedRuntime
	delay time.Duration
	calls atomic.Int32
}

func (r *slowSessionRuntime) SessionMissing(string) bool {
	r.calls.Add(1)
	time.Sleep(r.delay)
	return false
}

// #23999: with the per-agent blocking checks slower than their budget, the
// full collect stops making them after the budget is spent instead of running
// one per agent past the 10s collect deadline. Every agent is still reported,
// from the in-memory activity the fresh overlay uses.
func TestHeartbeatAgents_BlockingChecksStopAtBudget(t *testing.T) {
	old := heartbeatAgentBlockingBudget
	heartbeatAgentBlockingBudget = 200 * time.Millisecond
	t.Cleanup(func() { heartbeatAgentBlockingBudget = old })

	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	cfg.Agents = map[string]config.AgentConfig{
		"a1": {Mode: "ISSUES_AND_PRS", Model: "m1"},
		"a2": {Mode: "ISSUES_AND_PRS", Model: "m2"},
		"a3": {Mode: "ISSUES_AND_PRS", Model: "m3"},
		"a4": {Mode: "ISSUES_AND_PRS", Model: "m4"},
	}
	b := newBootHeartbeatBoot(t, f, cfg)
	for name, ac := range cfg.Agents {
		b.agentMgr.AddAgent(name, ac)
	}
	slow := &slowSessionRuntime{hostedRuntime: b.agentMgr, delay: 300 * time.Millisecond}
	b.agentMgr = slow

	agents := b.heartbeatAgents(governor.State{}, "busy", true)

	if n := slow.calls.Load(); n != 1 {
		t.Errorf("SessionMissing consulted %d times, want 1: checks must stop once the budget is spent", n)
	}
	if len(agents) != len(cfg.Agents) {
		t.Fatalf("heartbeat reported %d agents, want %d: past the budget agents fall back, they are not dropped", len(agents), len(cfg.Agents))
	}
	for _, a := range agents {
		if want := cfg.Agents[a.Name].Model; a.Model != want {
			t.Errorf("agent %s reported model %q, want %q", a.Name, a.Model, want)
		}
	}
}

// #12876: heartbeatAgents must carry the governor's per-lane queue depth on
// both the full and the inline paths; an agent outside the reviewer lane stays
// nil so the hub falls back to the hive-wide backlog.
func TestHeartbeatAgents_CarriesLaneQueuedWork(t *testing.T) {
	f := newBootHeartbeatFake()
	cfg := bootHeartbeatConfig()
	level := 5
	cfg.ACMMLevel = &level
	cfg.Agents = map[string]config.AgentConfig{
		"adjudicator": {Role: "reviewer", Mode: "ISSUES_AND_PRS"},
		"scanner":     {Mode: "ISSUES_AND_PRS", Model: "scanner-fixture-model"},
	}
	b := newBootHeartbeatBoot(t, f, cfg)
	b.sched = scheduler.New(cfg, b.logger)
	b.agentMgr.AddAgent("adjudicator", cfg.Agents["adjudicator"])
	b.agentMgr.AddAgent("scanner", cfg.Agents["scanner"])

	for _, blocking := range []bool{true, false} {
		byName := map[string]spoke.AgentSummary{}
		for _, a := range b.heartbeatAgents(governor.State{}, "busy", blocking) {
			byName[a.Name] = a
		}
		lane, ok := byName["adjudicator"]
		if !ok {
			t.Fatalf("blocking=%v: adjudicator missing from heartbeat agents", blocking)
		}
		if lane.LaneQueuedWork == nil {
			t.Errorf("blocking=%v: reviewer-lane agent must report a lane depth", blocking)
		}
		if other := byName["scanner"]; other.LaneQueuedWork != nil {
			t.Errorf("blocking=%v: non-lane agent reported lane depth %d, want nil", blocking, *other.LaneQueuedWork)
		}
		if other := byName["scanner"]; other.Model != "scanner-fixture-model" {
			t.Errorf("blocking=%v: scanner must report its configured model on the heartbeat, got %q", blocking, other.Model)
		}
	}
}
