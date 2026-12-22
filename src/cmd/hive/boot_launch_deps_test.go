package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/chat"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/dashchat"
	"github.com/hivecommons/hive/pkg/discord"
	"github.com/hivecommons/hive/pkg/persona"
)

// launchHarness is a bootLaunchDeps whose spawn runs synchronously and whose
// effects are recorded, so the whole phase — including the launch loop — can
// be asserted in one test without goroutines or timers.
type launchHarness struct {
	mu        sync.Mutex
	spawned   []string
	started   []string
	waits     int
	serveErr  error
	startErr  map[string]error
	discord   *discord.Config
	discordAg []string
	discordEr error
	onDemand  map[string]bool
}

func (h *launchHarness) deps() bootLaunchDeps {
	return bootLaunchDeps{
		spawn: func(name string, fn func()) {
			h.mu.Lock()
			h.spawned = append(h.spawned, name)
			h.mu.Unlock()
			fn()
		},
		startDiscordBot: func(_ context.Context, cfg discord.Config, names []string, _ *slog.Logger) (func(string) error, error) {
			h.discord = &cfg
			h.discordAg = names
			return func(string) error { return nil }, h.discordEr
		},
		onDemandFromPack: func() map[string]bool { return h.onDemand },
		waitStagger: func(ctx context.Context) bool {
			h.waits++
			return ctx.Err() == nil
		},
		startAgent: func(_ context.Context, _ crux.Runtime, name string) error {
			h.started = append(h.started, name)
			return h.startErr[name]
		},
		serve: func(*dashboard.Server) error { return h.serveErr },
	}
}

func newLaunchBoot(t *testing.T, agents map[string]config.AgentConfig) *boot {
	t.Helper()
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: agents}}
	cfg.Dashboard.Port = 8080
	b, _ := newDepsTestBoot(t, cfg)
	b.agentMgr = cruxtest.NewRuntime(cfg.Agents, b.logger, crux.ProjectContext{})
	b.dashSrv = dashboard.NewServer(0, b.logger)
	return b
}

func healthStatus(t *testing.T, srv *dashboard.Server) int {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	return rec.Code
}

func auditActions(srv *dashboard.Server) map[string][]dashboard.AuditEntry {
	out := map[string][]dashboard.AuditEntry{}
	for _, e := range srv.GetAudit().Recent(50) {
		out[e.Action] = append(out[e.Action], e)
	}
	return out
}

func TestBootLaunchWithMarksReadyAndLaunchesPersistentAgents(t *testing.T) {
	b := newLaunchBoot(t, map[string]config.AgentConfig{
		"alpha":   {Enabled: true},
		"beta":    {Enabled: true, Paused: true},
		"lazy":    {Enabled: true, OnDemand: true},
		"packed":  {Enabled: true},
		"offline": {Enabled: false},
	})
	if healthStatus(t, b.dashSrv) != http.StatusServiceUnavailable {
		t.Fatal("dashboard should not be ready before bootLaunch")
	}
	h := &launchHarness{onDemand: map[string]bool{"packed": true}}
	b.bootLaunchWith(h.deps())

	if got := healthStatus(t, b.dashSrv); got != http.StatusOK {
		t.Fatalf("health after bootLaunch = %d, want 200", got)
	}
	if strings.Join(h.spawned, ",") != "dashboard-serve,agent-launch" {
		t.Fatalf("spawned = %v", h.spawned)
	}
	sort.Strings(h.started)
	if strings.Join(h.started, ",") != "alpha,beta" {
		t.Fatalf("started = %v, want alpha,beta (on-demand skipped)", h.started)
	}
	if h.waits != 1 {
		t.Fatalf("stagger waits = %d, want 1 (only between launches)", h.waits)
	}
	if h.discord != nil {
		t.Fatal("discord bot must not start without a token+channel")
	}
	if !b.onDemandFromPack["packed"] {
		t.Fatal("onDemandFromPack should be retained on boot")
	}

	acts := auditActions(b.dashSrv)
	if len(acts["hive_restart"]) != 1 || !strings.Contains(acts["hive_restart"][0].Detail, "build="+gitShort) {
		t.Fatalf("hive_restart audit = %+v", acts["hive_restart"])
	}
	detail := map[string]string{}
	for _, e := range acts["agent_start"] {
		detail[e.Agent] = e.Detail
	}
	if detail["alpha"] != "trigger=startup" {
		t.Fatalf("alpha detail = %q", detail["alpha"])
	}
	if !strings.Contains(detail["beta"], "restored paused") {
		t.Fatalf("beta detail = %q, want restored-paused marker", detail["beta"])
	}
}

// TestBootLaunchWithRefreshesStatusWhenStaggerQueueIsMarked pins the restart
// window fix (#24102 follow-up): the status snapshot published earlier in boot
// predates MarkStartupLaunchQueued, so bootLaunch must rebuild it as soon as
// the queue is known, while the queued agents are still stopped-but-Starting.
// Without this republish /api/status serves the pre-mark red snapshot for
// minutes until the first eval cycle.
func TestBootLaunchWithRefreshesStatusWhenStaggerQueueIsMarked(t *testing.T) {
	b := newLaunchBoot(t, map[string]config.AgentConfig{
		"scanner": {Enabled: true},
		"guide":   {Enabled: true},
		"lazy":    {Enabled: true, OnDemand: true},
	})
	var mu sync.Mutex
	refreshes := 0
	startingAtRefresh := map[string]bool{}
	b.refreshDashboard = func() {
		mu.Lock()
		defer mu.Unlock()
		refreshes++
		startingAtRefresh = map[string]bool{}
		for name, proc := range b.agentMgr.AllStatuses() {
			if proc != nil {
				startingAtRefresh[name] = proc.Starting
			}
		}
	}

	h := &launchHarness{}
	b.bootLaunchWith(h.deps())

	mu.Lock()
	gotRefreshes := refreshes
	gotStarting := map[string]bool{}
	for name, starting := range startingAtRefresh {
		gotStarting[name] = starting
	}
	mu.Unlock()

	if gotRefreshes != 1 {
		t.Fatalf("status refreshes after marking the stagger queue = %d, want 1", gotRefreshes)
	}
	for _, name := range []string{"scanner", "guide"} {
		if !gotStarting[name] {
			t.Fatalf("agent %q was not Starting in the snapshot built for the stagger window: %+v", name, gotStarting)
		}
	}
	if gotStarting["lazy"] {
		t.Fatalf("on-demand agent must not be Starting in the stagger snapshot: %+v", gotStarting)
	}
}

func TestBootLaunchWithLogsServeAndStartFailures(t *testing.T) {
	b := newLaunchBoot(t, map[string]config.AgentConfig{"alpha": {Enabled: true}})
	var sb strings.Builder
	b.logger = slog.New(slog.NewTextHandler(&sb, nil))
	h := &launchHarness{
		serveErr: errors.New("listen tcp: address in use"),
		startErr: map[string]error{"alpha": errors.New("no binary")},
	}
	b.bootLaunchWith(h.deps())

	out := sb.String()
	if !strings.Contains(out, "dashboard server failed") || !strings.Contains(out, "address in use") {
		t.Fatalf("missing serve failure log:\n%s", out)
	}
	if !strings.Contains(out, "failed to start agent") || !strings.Contains(out, "no binary") {
		t.Fatalf("missing start failure log:\n%s", out)
	}
	if got := auditActions(b.dashSrv)["agent_start"]; len(got) != 0 {
		t.Fatalf("failed start must not audit agent_start, got %+v", got)
	}
	if healthStatus(t, b.dashSrv) != http.StatusOK {
		t.Fatal("readiness must not depend on agent launch success")
	}
}

func TestBootLaunchWithAlreadyRunningAgentIsNotStartFailure(t *testing.T) {
	b := newLaunchBoot(t, map[string]config.AgentConfig{"telemetry": {Enabled: true}})
	var sb strings.Builder
	b.logger = slog.New(slog.NewTextHandler(&sb, nil))
	h := &launchHarness{
		startErr: map[string]error{"telemetry": errors.New("agent telemetry already running")},
	}
	b.bootLaunchWith(h.deps())

	if out := sb.String(); strings.Contains(out, "failed to start agent") {
		t.Fatalf("already-running agent must not log a start failure:\n%s", out)
	}
}

func TestBootLaunchWithStartsDiscordBotWhenConfigured(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		wantLog string
	}{
		{"ok", nil, "discord bot started"},
		{"fail", errors.New("bad token"), "discord bot failed to start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newLaunchBoot(t, map[string]config.AgentConfig{"alpha": {Enabled: true}})
			var sb strings.Builder
			b.logger = slog.New(slog.NewTextHandler(&sb, nil))
			b.cfg.Notifications.Discord = &config.DiscordConfig{BotToken: "tok", ChannelID: "chan", AllowedUsers: []string{"u1"}}
			t.Setenv("HIVE_DASHBOARD_TOKEN", "dash-secret")
			h := &launchHarness{discordEr: tc.err}
			b.bootLaunchWith(h.deps())

			if h.discord == nil {
				t.Fatal("discord bot not started")
			}
			if h.discord.Token != "tok" || h.discord.ChannelID != "chan" || h.discord.DashboardURL != "http://localhost:8080" ||
				h.discord.DashboardToken != "dash-secret" || len(h.discord.AllowedUsers) != 1 {
				t.Fatalf("discord config = %+v", *h.discord)
			}
			if len(h.discordAg) != 1 || h.discordAg[0] != "alpha" {
				t.Fatalf("agent names = %v", h.discordAg)
			}
			if !strings.Contains(sb.String(), tc.wantLog) {
				t.Fatalf("missing %q in:\n%s", tc.wantLog, sb.String())
			}
		})
	}
}

// TestBootLaunchWithSharesDurablePersonaStore pins #9175: every chat
// transport gets a view of the one durable persona store, so a persona written
// through a transport survives a restart; an unopenable store degrades to
// process-local personas with a warning instead of blocking the transports.
func TestBootLaunchWithSharesDurablePersonaStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat-personas.json")
	b := newLaunchBoot(t, map[string]config.AgentConfig{"alpha": {Enabled: true}})
	b.cfg.Notifications.Discord = &config.DiscordConfig{BotToken: "tok", ChannelID: "chan"}
	h := &launchHarness{}
	deps := h.deps()
	var dash *dashchat.Config
	deps.startDashChat = func(_ context.Context, cfg dashchat.Config, _ []string, _ *slog.Logger) (*dashchat.Bot, error) {
		dash = &cfg
		return nil, nil
	}
	deps.openPersonaStore = func() (*chat.FilePersonaStore, error) { return chat.OpenFilePersonaStore(path) }
	b.bootLaunchWith(deps)

	if dash == nil || dash.PersonaStore == nil {
		t.Fatal("dashboard chat started without the durable persona store")
	}
	if h.discord == nil || h.discord.PersonaStore == nil {
		t.Fatal("discord bot started without the durable persona store")
	}
	ctx := context.Background()
	if err := h.discord.PersonaStore.PutPersona(ctx, "u1", persona.Record{Depth: persona.DepthTechnical}); err != nil {
		t.Fatalf("PutPersona: %v", err)
	}
	reopened, err := chat.OpenFilePersonaStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got, ok, _ := reopened.ForTransport("discord").GetPersona(ctx, "u1"); !ok || got.Depth != persona.DepthTechnical {
		t.Fatalf("discord persona after restart = %#v (ok=%v)", got, ok)
	}
	if _, ok, _ := reopened.ForTransport("dashboard").GetPersona(ctx, "u1"); ok {
		t.Fatal("dashboard chat must not see a discord author's persona")
	}

	t.Run("unopenable store", func(t *testing.T) {
		b := newLaunchBoot(t, map[string]config.AgentConfig{"alpha": {Enabled: true}})
		var sb strings.Builder
		b.logger = slog.New(slog.NewTextHandler(&sb, nil))
		b.cfg.Notifications.Discord = &config.DiscordConfig{BotToken: "tok", ChannelID: "chan"}
		h := &launchHarness{}
		deps := h.deps()
		deps.openPersonaStore = func() (*chat.FilePersonaStore, error) { return nil, errors.New("parsing persona store: bad json") }
		b.bootLaunchWith(deps)
		if h.discord == nil || h.discord.PersonaStore != nil {
			t.Fatalf("discord config = %+v, want started with nil (process-local) persona store", h.discord)
		}
		if !strings.Contains(sb.String(), "chat persona store unavailable") || !strings.Contains(sb.String(), "bad json") {
			t.Fatalf("missing persona store warning:\n%s", sb.String())
		}
	})
}

func TestBootLaunchWithAbortsLaunchOnShutdown(t *testing.T) {
	b := newLaunchBoot(t, map[string]config.AgentConfig{
		"a1": {Enabled: true}, "a2": {Enabled: true}, "a3": {Enabled: true},
	})
	var sb strings.Builder
	b.logger = slog.New(slog.NewTextHandler(&sb, nil))
	ctx, cancel := context.WithCancel(context.Background())
	b.ctx = ctx
	// Cancel while starting the first agent (whichever map order yields): the
	// stagger before the second observes ctx.Done and the loop aborts.
	h := &launchHarness{}
	deps := h.deps()
	orig := deps.startAgent
	deps.startAgent = func(ctx context.Context, mgr crux.Runtime, name string) error {
		cancel()
		return orig(ctx, mgr, name)
	}
	b.bootLaunchWith(deps)

	if len(h.started) != 1 {
		t.Fatalf("started = %v, want exactly one before abort", h.started)
	}
	if !strings.Contains(sb.String(), "aborting staggered agent launch") {
		t.Fatalf("missing abort log:\n%s", sb.String())
	}
}

func TestDefaultBootLaunchDepsWaitStaggerHonorsContext(t *testing.T) {
	deps := defaultBootLaunchDeps(discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if deps.waitStagger(ctx) {
		t.Fatal("waitStagger must return false once ctx is done")
	}
	if deps.onDemandFromPack() == nil {
		t.Fatal("onDemandFromPack should return a (possibly empty) map")
	}
}

// TestSpawnNamedLoopRunsLoopAndLogsItsName covers the spawn-time half of
// hivecommons/hive#26055: the production spawn no longer discards the loop
// name it is handed, so each background loop is attributable in hive.log the
// moment it starts.
func TestSpawnNamedLoopRunsLoopAndLogsItsName(t *testing.T) {
	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))
	done := make(chan struct{})
	spawnNamedLoop(logger)("spawn-test-loop", func() { close(done) })
	<-done
	// The Info log precedes fn on the same goroutine, so once done is closed
	// the log record is already written.
	out := sb.String()
	for _, want := range []string{"background loop started", "loop=spawn-test-loop"} {
		if !strings.Contains(out, want) {
			t.Fatalf("spawn log missing %q:\n%s", want, out)
		}
	}
}

// TestRunNamedLoopLogsStructuredTraceAndRepanics covers the recovery half of
// hivecommons/hive#26055: a panicking loop leaves a structured error (loop
// name, panic value, stack) in the daemon's slog pipeline, and the re-panic
// that preserves the fail-fast process-death policy carries the original
// panic value through. runNamedLoop is invoked on the test's own goroutine so
// the re-panic can be observed directly; in production it runs on the
// goroutine spawnNamedLoop starts, where the same re-panic kills the process.
func TestRunNamedLoopLogsStructuredTraceAndRepanics(t *testing.T) {
	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))
	var repanicked any
	func() {
		defer func() { repanicked = recover() }()
		runNamedLoop(logger, "panic-test-loop", func() { panic("kaboom") })
	}()
	if fmt.Sprint(repanicked) != "kaboom" {
		t.Fatalf("runNamedLoop must re-panic the loop's original panic value; got %v", repanicked)
	}
	out := sb.String()
	for _, want := range []string{
		"background loop started",
		"background loop panicked",
		"loop=panic-test-loop",
		"panic=kaboom",
		"stack=",
		"goroutine", // the stack attribute carries a real runtime dump
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("panic trace log missing %q:\n%s", want, out)
		}
	}
}

// TestRunNamedLoopNilLoggerDoesNotPanic pins the defensive default: a nil
// logger (no boot logger wired) falls back to slog.Default instead of
// turning a loop start into its own panic inside the panic handler.
func TestRunNamedLoopNilLoggerDoesNotPanic(t *testing.T) {
	ran := make(chan struct{})
	runNamedLoop(nil, "nil-logger-loop", func() { close(ran) })
	<-ran
}
