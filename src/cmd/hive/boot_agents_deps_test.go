package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentmode"
	cruxconfig "github.com/hivecommons/hive/crux/config"
	cruxruntime "github.com/hivecommons/hive/crux/runtime"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/governor"
)

// bootAgents builds the agent manager for real and hands every long-lived
// effect to bootAgentsDeps (#7571, step 2). These tests record those effects
// and assert on the phase's decisions: what is unconditional, what sits
// behind the usable-App gate, and what the manager was wired with.

type bootAgentsFake struct {
	deps bootAgentsDeps
	log  bootLogSink
	// supervised is the sidecar supervision bootAgentsWith handed to the
	// superviseRuntime seam; nil in-process.
	supervised *cruxRuntimeSupervision

	// relayMu guards the relay/sweep fields: since #9621 the relay
	// supervisor starts them on its own goroutine. sweepStarted receives once
	// per (re)start, after both the relays and the sweep were started.
	relayMu      sync.Mutex
	sweepStarted chan struct{}
	relayStarts  int

	loopsMgr        crux.Runtime
	dirsPrepared    bool
	auditStarted    bool
	relays          *requestRelays
	relayClient     *github.Client
	sweepClient     *github.Client
	sweepMax        int
	sweepAllowed    bool
	sweepLevel      *int
	minterCalls     int
	permWatcherRuns int
	exitCodes       []int

	// sweepOpts is the engine loop's automerge.Options as bootAgentsWith
	// handed them to the sweep (TestStageDriversSeeTheSameExhaustedFixer).
	sweepOpts automerge.Options
}

func newBootAgentsFake() *bootAgentsFake {
	f := &bootAgentsFake{sweepStarted: make(chan struct{}, fakeRelayStartBuffer)}
	f.deps = bootAgentsDeps{
		startAgentLoops:       func(_ context.Context, mgr crux.Runtime) { f.loopsMgr = mgr },
		prepareRequestDirs:    func(*slog.Logger) { f.dirsPrepared = true },
		startTokenAccessAudit: func(context.Context, *slog.Logger) { f.auditStarted = true },
		startRequestRelays: func(ctx context.Context, c *github.Client, r requestRelays) <-chan struct{} {
			f.relayMu.Lock()
			f.relayClient, f.relays = c, &r
			f.relayStarts++
			f.relayMu.Unlock()
			return ctx.Done()
		},
		startSelfAuthoredSweep: func(ctx context.Context, c *github.Client, max int, allowed bool, level *int, opts automerge.Options) <-chan struct{} {
			f.relayMu.Lock()
			f.sweepClient, f.sweepMax, f.sweepAllowed, f.sweepLevel = c, max, allowed, level
			f.sweepOpts = opts
			f.relayMu.Unlock()
			f.sweepStarted <- struct{}{}
			return ctx.Done()
		},
		buildMinter: func(*config.Config, *slog.Logger) (crux.AgentMintIssuer, error) {
			f.minterCalls++
			return nil, errors.New("no signing key in test")
		},
		startPermissionsWatcher: func(*slog.Logger) { f.permWatcherRuns++ },
		// Construction is pure, so the real in-process runtime is used: the
		// tests assert on the wiring installed on it.
		newRuntime:       newHostedRuntime,
		superviseRuntime: func(_ context.Context, s *cruxRuntimeSupervision) { f.supervised = s },
		exit:             func(code int) { f.exitCodes = append(f.exitCodes, code) },
	}
	return f
}

// fakeRelayStartBuffer is how many relay (re)starts a test may leave
// unconsumed on bootAgentsFake.sweepStarted without blocking the supervisor.
const fakeRelayStartBuffer = 8

// fakeRelayStartTimeout bounds how long a test waits for the supervisor's
// goroutine to (re)start the relays.
const fakeRelayStartTimeout = 10 * time.Second

// waitRelaysStarted blocks until the supervisor has (re)started the relays
// once more, then returns what they were started with.
func (f *bootAgentsFake) waitRelaysStarted(t *testing.T) (*github.Client, *requestRelays, *github.Client) {
	t.Helper()
	select {
	case <-f.sweepStarted:
	case <-time.After(fakeRelayStartTimeout):
		t.Fatal("request relays were not started")
	}
	f.relayMu.Lock()
	defer f.relayMu.Unlock()
	return f.relayClient, f.relays, f.sweepClient
}

func newBootAgentsBoot(t *testing.T, f *bootAgentsFake, cfg *config.Config) *boot {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(&f.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	// configureGitHubClient arms the process-wide API budget floors; disarm
	// them so a later test's low rate-limit headers are not refused.
	t.Cleanup(func() { github.SetAPIBudgetFloors(0, 0) })
	b := &boot{
		ctx:    ctx,
		cfg:    cfg,
		logger: logger,
		gov:    governor.New(cfg.Governor, cfg.EnabledAgents(), logger),
	}
	b.wireBootClosures()
	return b
}

func bootAgentsConfig() *config.Config {
	cfg := &config.Config{}
	cfg.HiveID = "boot-agents-test"
	cfg.Project.Org = "acme"
	cfg.Project.Repos = []string{"widgets"}
	cfg.Agents = map[string]config.AgentConfig{
		"scanner": {Enabled: true, Backend: "copilot", Model: "gpt-5.4"},
	}
	cfg.Governor.Gateways = []config.GatewayConfig{{Name: "corp-litellm", Kind: "litellm", Endpoint: "http://gw.internal"}}
	return cfg
}

func TestBootAgentsWith_NoAppKeepsUnconditionalWiringAndSkipsRelays(t *testing.T) {
	f := newBootAgentsFake()
	cfg := bootAgentsConfig()
	b := newBootAgentsBoot(t, f, cfg)

	b.bootAgentsWith(f.deps)

	if b.agentMgr == nil {
		t.Fatal("agent manager not constructed")
	}
	if f.loopsMgr != b.agentMgr {
		t.Fatal("agent loops not started on the manager the phase published")
	}
	if !f.dirsPrepared || !f.auditStarted || f.permWatcherRuns != 1 {
		t.Fatalf("unconditional effects: dirs=%v audit=%v perm=%d, want all", f.dirsPrepared, f.auditStarted, f.permWatcherRuns)
	}
	if c, _ := b.requestRelays.current(); c != nil {
		t.Fatal("request relays / self-authored sweep started with no App client")
	}
	if b.requestRelays == nil {
		t.Fatal("relay supervisor not built on an App-less boot; a heartbeat-delivered App could never start the relays (#9621)")
	}
	if f.minterCalls != 0 {
		t.Fatal("minter built with mint.enabled=false")
	}
	hooked := false
	for _, h := range b.preShutdownHooks.hooks {
		hooked = hooked || h.name == "archive-kick-logs"
	}
	if !hooked {
		t.Fatal("archive-kick-logs shutdown hook not registered")
	}
	// The gateway-backend predicate must be installed before any override
	// replay: a gateway-named backend is accepted, an unknown one is not.
	if err := b.agentMgr.SetBackendOverride("scanner", "corp-litellm"); err != nil {
		t.Fatalf("gateway-named backend override rejected: %v (predicate not wired, #3961)", err)
	}
	if err := b.agentMgr.SetBackendOverride("scanner", "no-such-gateway"); err == nil {
		t.Fatal("unknown backend override accepted")
	}
	if !strings.Contains(f.log.String(), "no bob api key configured") {
		t.Fatalf("bob key posture not logged:\n%s", f.log.String())
	}
}

func TestBootAgentsWith_UsableAppArmsRelaysAfterClientIsConfigured(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	f := newBootAgentsFake()
	cfg := bootAgentsConfig()
	cfg.GitHub.AppID = 4242
	cfg.GitHub.InstallationID = 99
	cfg.AutoMerge.MaxMerges = 3
	cfg.AutoMerge.RequiredChecks = []string{"build", "test"}
	b := newBootAgentsBoot(t, f, cfg)
	b.ghClient = github.NewClientForTest(srv.URL, "acme", []string{"widgets"}, b.logger)

	b.bootAgentsWith(f.deps)

	relayClient, relays, sweepClient := f.waitRelaysStarted(t)
	if relays == nil || relayClient != b.ghClient {
		t.Fatal("request relays not started on the App client")
	}
	if f.relays.prOpen == nil || f.relays.issueOpen == nil || f.relays.review == nil || f.relays.merge == nil || f.relays.pushBranch == nil || f.relays.holdLabel == nil || f.relays.topic == nil {
		t.Fatalf("a relay was armed without its authorizer: %+v", *f.relays)
	}
	// The PR relay's authorizer is the manager's own gate: an unknown agent
	// is refused, so a forged request file cannot open a PR.
	if err := f.relays.prOpen("ghost", 0); err == nil {
		t.Fatal("PR relay authorizer accepted an unknown agent")
	}
	if sweepClient != b.ghClient || f.sweepMax != 3 || f.sweepLevel != cfg.ACMMLevel {
		t.Fatalf("self-authored sweep: client ok=%v max=%d level=%v, want the App client, 3, cfg.ACMMLevel", sweepClient == b.ghClient, f.sweepMax, f.sweepLevel)
	}
	if f.sweepAllowed != cfg.AutoMerge.SelfAuthoredAutoMergeAllowed(cfg.ACMMLevel) {
		t.Fatalf("sweep acmmAllowed = %v, want the config's verdict", f.sweepAllowed)
	}
}

func TestBootAgentsWith_AppConfiguredButNotUsableKeepsRelaysOff(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)

	f := newBootAgentsFake()
	cfg := bootAgentsConfig()
	cfg.GitHub.AppID = 4242 // no InstallationID: HasUsableApp() is false
	b := newBootAgentsBoot(t, f, cfg)
	b.ghClient = github.NewClientForTest(srv.URL, "acme", []string{"widgets"}, b.logger)

	b.bootAgentsWith(f.deps)

	if c, _ := b.requestRelays.current(); c != nil {
		t.Fatal("relays armed without an installation to author as")
	}
	if !f.dirsPrepared {
		t.Fatal("request dirs must exist even when the App is not yet usable, or agent requests are discarded")
	}
}

func TestBootAgentsWith_MintFailureIsWarnOnly(t *testing.T) {
	f := newBootAgentsFake()
	cfg := bootAgentsConfig()
	cfg.Mint.Enabled = true
	b := newBootAgentsBoot(t, f, cfg)

	b.bootAgentsWith(f.deps)

	if f.minterCalls != 1 {
		t.Fatalf("buildMinter called %d times, want 1", f.minterCalls)
	}
	if !strings.Contains(f.log.String(), "minter setup failed; agents keep App token only") {
		t.Fatalf("mint failure not logged as a warning:\n%s", f.log.String())
	}
	if b.agentMgr == nil {
		t.Fatal("mint failure aborted the phase")
	}
}

func TestBootAgentsWith_MintSuccessAttachesIssuer(t *testing.T) {
	f := newBootAgentsFake()
	f.deps.buildMinter = func(*config.Config, *slog.Logger) (crux.AgentMintIssuer, error) {
		f.minterCalls++
		return fakeMintIssuer{}, nil
	}
	cfg := bootAgentsConfig()
	cfg.Mint.Enabled = true
	cfg.Mint.Issuer = "https://mint.test"
	b := newBootAgentsBoot(t, f, cfg)

	b.bootAgentsWith(f.deps)

	if !strings.Contains(f.log.String(), "mint credential enabled") {
		t.Fatalf("mint success not logged:\n%s", f.log.String())
	}
}

type fakeMintIssuer struct{}

func (fakeMintIssuer) Enabled() bool                                              { return true }
func (fakeMintIssuer) MintAgentToken(string, agentmode.TokenTier) (string, error) { return "tok", nil }

func TestDefaultBootAgentsDeps_IsFullyWired(t *testing.T) {
	d := defaultBootAgentsDeps(restoreTestLogger())
	if d.startAgentLoops == nil || d.prepareRequestDirs == nil || d.startTokenAccessAudit == nil ||
		d.startRequestRelays == nil || d.startSelfAuthoredSweep == nil || d.buildMinter == nil ||
		d.startPermissionsWatcher == nil || d.superviseRuntime == nil || d.startForgeRequestRelay == nil {
		t.Fatal("defaultBootAgentsDeps left a seam nil; production boot would panic")
	}
	// buildMinter's adapter must not smuggle a typed-nil pointer into the
	// interface on failure — SetAgentMint would then see a non-nil issuer.
	cfg := &config.Config{}
	cfg.Mint.Enabled = true
	if issuer, err := d.buildMinter(cfg, restoreTestLogger()); err == nil || issuer != nil {
		t.Fatalf("buildMinter(no key) = (%v, %v), want (nil, error)", issuer, err)
	}
}

// A runtime mode that cannot be served is a boot error: the phase exits
// before installing any wiring rather than silently running in-process
// (#14138 stage 1; the sidecar client is stage 3).
func TestBootAgentsWith_UnavailableRuntimeModeExits(t *testing.T) {
	f := newBootAgentsFake()
	f.deps.newRuntime = func(cfg cruxconfig.RuntimeConfig, _ ...cruxruntime.Option) (hostedRuntime, error) {
		return nil, fmt.Errorf("mode %q: %w", cfg.Mode, cruxruntime.ErrModeUnavailable)
	}
	cfg := bootAgentsConfig()
	b := newBootAgentsBoot(t, f, cfg)

	b.bootAgentsWith(f.deps)

	if len(f.exitCodes) != 1 || f.exitCodes[0] != 1 {
		t.Fatalf("exit codes = %v, want [1]", f.exitCodes)
	}
	if b.agentMgr != nil {
		t.Fatal("agent manager constructed despite unavailable mode")
	}
	if f.loopsMgr != nil || f.dirsPrepared || f.permWatcherRuns != 0 {
		t.Fatal("wiring installed after a failed runtime construction")
	}
	if !strings.Contains(f.log.String(), "crux runtime unavailable") {
		t.Fatalf("log missing the unavailable-mode error:\n%s", f.log.String())
	}
}

// The forge request relay is armed with the manager's own authorizers, so a
// forge-only hive's agent requests pass the same gates as the GitHub relays
// (hivecommons/hive#19670).
func TestBootAgentsWith_ArmsForgeRequestRelayWithManagerGates(t *testing.T) {
	f := newBootAgentsFake()
	var got *forgeRequestRelay
	f.deps.startForgeRequestRelay = func(_ context.Context, r *forgeRequestRelay) <-chan struct{} {
		got = r
		done := make(chan struct{})
		close(done)
		return done
	}
	b := newBootAgentsBoot(t, f, bootAgentsConfig())

	b.bootAgentsWith(f.deps)

	if got == nil {
		t.Fatal("forge request relay not started")
	}
	if got.prAuthz == nil || got.issueAuthz == nil || got.pushAuthz == nil {
		t.Fatal("forge request relay started without the manager's authorizers")
	}
	if got.pushRemote == nil || got.pushDir != github.PushBranchRequestDir || got.reviewDir != github.ReviewRequestDir || got.mergeDir != github.MergeRequestDir {
		t.Fatal("forge request relay does not serve the push, review and merge queues (#19916)")
	}
	if got.cfg() != b.cfg {
		t.Fatal("forge request relay does not read the live config")
	}
	if got.pushAudit == nil {
		t.Fatal("forge request relay does not audit pushed branches (#19960)")
	}
	if got.cloneAuthz == nil || got.cloneDir != forgeCloneRequestDir {
		t.Fatal("forge request relay does not serve the clone queue with the manager's clone authorizer (#19997)")
	}
}
