package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/crux/proxy"
	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/advisor"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/datajanitor"
	"github.com/hivecommons/hive/pkg/jev"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/knowledge/connector"
	"github.com/hivecommons/hive/pkg/tokens"
)

// namingCtxCollector records that Start ran.
type namingCtxCollector struct {
	started chan struct{}
}

func (c *namingCtxCollector) Start(context.Context) { close(c.started) }

// namingPublisher accepts every publish batch.
type namingPublisher struct{}

func (namingPublisher) Publish(context.Context, string, []connector.Page) error { return nil }

// assertLoopStarted fails unless the captured log carries the guard's start
// line naming the loop: the boot deps' default spawn must run their loops
// under spawnBackgroundLoop instead of a bare goroutine (#28086). The start
// line is written synchronously by the spawner, so no wait is needed.
func assertLoopStarted(t *testing.T, out, loop string) {
	t.Helper()
	if !strings.Contains(out, "background loop started") || !strings.Contains(out, loop) {
		t.Fatalf("boot dep must start %q under the named panic guard:\n%s", loop, out)
	}
}

// TestDefaultBootCollectorsDepsStartCollectorNamesLoop pins that
// startCollector uses the name it is handed (it used to discard it, #28086):
// the collector runs on a goroutine whose crash is attributed to that name.
func TestDefaultBootCollectorsDepsStartCollectorNamesLoop(t *testing.T) {
	sb := &bootLogSink{}
	deps := defaultBootCollectorsDeps(slog.New(slog.NewTextHandler(sb, nil)))

	ran := make(chan struct{})
	deps.startCollector(context.Background(), "probe-collector", &namingCtxCollector{started: ran})
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("collector loop did not run")
	}
	assertLoopStarted(t, sb.String(), "probe-collector")
}

// TestDefaultBootCollectorsDepsTokenCollectorNamesLoop pins that the token
// collector boot helper spawns through the guard under its own name.
func TestDefaultBootCollectorsDepsTokenCollectorNamesLoop(t *testing.T) {
	sb := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(sb, nil))
	c := tokens.NewCollector(t.TempDir(), logger)
	persist := filepath.Join(t.TempDir(), "token-summary.json")
	c.SetPersistPath(persist)
	stop := make(chan struct{})
	defer close(stop)

	defaultBootCollectorsDeps(logger).startTokenCollector(c, stop)
	assertLoopStarted(t, sb.String(), "token-collector")
	testutil.Eventually(t, 5*time.Second, func() bool {
		_, err := os.Stat(persist)
		return err == nil
	}, "the first scan must save its snapshot before the temp dirs are removed")
}

// TestDefaultBootCollectorsDepsDataJanitorNamesLoop pins that the /data
// janitor boot helper spawns through the guard under its own name. The
// janitor is disabled here, so the loop body returns at once.
func TestDefaultBootCollectorsDepsDataJanitorNamesLoop(t *testing.T) {
	sb := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(sb, nil))
	j := datajanitor.New(datajanitor.Settings{}, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	defaultBootCollectorsDeps(logger).startDataJanitor(ctx, j)
	assertLoopStarted(t, sb.String(), "data-janitor")
}

// TestDefaultBootKnowledgeDepsGitSyncerNamesLoop pins that the knowledge git
// syncer boot helper spawns through the guard. The syncer has no vaults, so
// the loop body returns at once.
func TestDefaultBootKnowledgeDepsGitSyncerNamesLoop(t *testing.T) {
	sb := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(sb, nil))

	defaultBootKnowledgeDeps(logger).startGitSyncer(context.Background(), knowledge.NewGitSyncer(logger))
	assertLoopStarted(t, sb.String(), "knowledge-git-syncer")
}

// TestDefaultBootKnowledgeDepsConnectorSyncerNamesLoop pins that the
// knowledge connector syncer boot helper spawns through the guard. The
// syncer has no connectors, so Run only waits for ctx.
func TestDefaultBootKnowledgeDepsConnectorSyncerNamesLoop(t *testing.T) {
	sb := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(sb, nil))
	s, err := connector.NewSyncer(nil, connector.SyncerOptions{
		VaultDir: func(string) (string, error) { return t.TempDir(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	defaultBootKnowledgeDeps(logger).startConnectorSyncer(ctx, s)
	assertLoopStarted(t, sb.String(), "knowledge-connector-syncer")
}

// TestDefaultBootKnowledgeDepsPublishMirrorNamesLoop pins that the knowledge
// publish mirror boot helper spawns through the guard. The mirror publishes
// nothing (empty vault) and then waits for ctx.
func TestDefaultBootKnowledgeDepsPublishMirrorNamesLoop(t *testing.T) {
	sb := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(sb, nil))
	// The mirror goroutine calls VaultDir, so the temp dir is made here.
	vault := t.TempDir()
	m, err := connector.NewMirror(connector.MirrorOptions{
		Config:    connector.PublishConfig{Connector: "docs", Layers: []string{"org"}, Root: "Hive/Knowledge"},
		Publisher: namingPublisher{},
		VaultDir:  func(string) (string, error) { return vault, nil },
		StatePath: filepath.Join(t.TempDir(), "publish.json"),
		Logger:    logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	defaultBootKnowledgeDeps(logger).startPublishMirror(ctx, m)
	assertLoopStarted(t, sb.String(), "knowledge-publish-mirror")
	testutil.Eventually(t, 5*time.Second, func() bool {
		return strings.Contains(sb.String(), "knowledge publish batch")
	}, "the first batch must save its state before the temp dirs are removed")
}

// TestDefaultBootWatchersDepsStartConfigWatcherNamesLoop pins that the
// config watcher boot helper spawns through the guard instead of a bare
// `go w.Start(ctx)`.
func TestDefaultBootWatchersDepsStartConfigWatcherNamesLoop(t *testing.T) {
	sb := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(sb, nil))
	w := config.NewWatcher(filepath.Join(t.TempDir(), "hive.yaml"), func(*config.Config) {}, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	defaultBootWatchersDeps(logger).startConfigWatcher(ctx, w)
	assertLoopStarted(t, sb.String(), "config-watcher")
}

// TestDefaultBootAgentsDepsStartAgentLoopsNamesLoops pins that the five
// crux background loops startAgentLoops starts (the per-agent scoped-token
// refresh, the credential watchdog, the Copilot session refresh, the
// transcript activity refresh and the repeat-failure monitor) spawn through
// the guard instead of bare `go` calls (#28086). The Recorder's Start*
// methods block on ctx, so the loops stay parked until the test's cancel.
func TestDefaultBootAgentsDepsStartAgentLoopsNamesLoops(t *testing.T) {
	log := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	defaultBootAgentsDeps(logger).startAgentLoops(ctx, cruxtest.NewRecorder())
	for _, loop := range []string{
		"scoped-agent-token-refresh",
		"credential-watchdog",
		"copilot-session-refresh",
		"transcript-activity-refresh",
		"repeat-failure-monitor",
	} {
		assertLoopStarted(t, log.String(), loop)
	}
}

// TestDefaultBootHeartbeatDepsNamesLoops pins that both hub push loops spawn
// through the guard (#28086). An empty hub URL makes each spoke loop return
// at once, so nothing beats or pushes anywhere; the guard's start lines are
// written synchronously by the spawner.
func TestDefaultBootHeartbeatDepsNamesLoops(t *testing.T) {
	log := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	deps := defaultBootHeartbeatDeps()
	// nil collectors are never called: spoke.StartHeartbeat and
	// spoke.StartTaskStatusPush both return before their first collect when
	// no hub URL is configured.
	deps.startHeartbeat(ctx, "", nil, time.Minute, logger)
	deps.startTaskStatusPush(ctx, "", nil, logger)
	assertLoopStarted(t, log.String(), "hub-heartbeat")
	assertLoopStarted(t, log.String(), "hub-task-status-push")
}

// TestDefaultBootDashboardAPIDepsNamesLoops pins that the install-discovery
// and self-heal tick loops spawn through the guard (#28086). The tick bodies
// are no-ops and ctx is cancelled at cleanup, so the loops park on the
// ticker after their first (discovery only) immediate pass.
func TestDefaultBootDashboardAPIDepsNamesLoops(t *testing.T) {
	log := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	deps := defaultBootDashboardAPIDeps(logger)
	deps.startInstallDiscovery(ctx, func() {})
	deps.startSelfHeal(ctx, func() {})
	assertLoopStarted(t, log.String(), "github-app-install-discovery")
	assertLoopStarted(t, log.String(), "github-app-self-heal")
}

// TestDefaultBootProxyDepsStartLocalLiteLLMNamesLoop pins that the local
// LiteLLM supervisor spawns through the guard (#28086). The context is
// already cancelled, so the supervisor returns before starting any process.
func TestDefaultBootProxyDepsStartLocalLiteLLMNamesLoop(t *testing.T) {
	log := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	defaultBootProxyDeps().startLocalLiteLLM(ctx, logger)
	assertLoopStarted(t, log.String(), "litellm-supervisor")
}

// occupyLoopbackPort holds 127.0.0.1:port open for the test's lifetime so a
// server whose ListenAndServe would bind it fails fast instead of serving
// for the rest of the test binary's life. A port someone else already holds
// needs no occupier: the server's bind fails all the same.
func occupyLoopbackPort(t *testing.T, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return
	}
	t.Cleanup(func() { _ = ln.Close() })
}

// TestDefaultBootProxyDepsStartProxyNamesLoops pins that the GitHub MITM
// listener and the inference translator spawn through the guard (#28086).
// Both fixed loopback ports are occupied, so each loop's bind fails at once
// and it exits through its error log instead of serving.
func TestDefaultBootProxyDepsStartProxyNamesLoops(t *testing.T) {
	log := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	p, err := proxy.NewGitHubProxyEphemeral(logger, "acme", []string{"widgets"})
	if err != nil {
		t.Fatal(err)
	}
	occupyLoopbackPort(t, proxy.InferenceTranslatePort)
	if addr := p.ListenAddr(); addr != "" {
		if ln, err := net.Listen("tcp", addr); err == nil {
			t.Cleanup(func() { _ = ln.Close() })
		}
	}

	defaultBootProxyDeps().startProxy(p, logger)
	assertLoopStarted(t, log.String(), "github-proxy")
	assertLoopStarted(t, log.String(), "inference-translator")
	// Both loops must run their bind to failure before the occupiers close,
	// so the test never leaves a serving listener behind.
	testutil.Eventually(t, 5*time.Second, func() bool {
		out := log.String()
		return strings.Contains(out, "github proxy failed") &&
			strings.Contains(out, "inference translation server failed")
	}, "proxy loops must fail fast on the occupied ports")
}

// TestDefaultBootProxyDepsStartJevNamesLoop pins that the jev decision
// endpoint spawns through the guard (#28086); the occupied port makes its
// bind fail at once.
func TestDefaultBootProxyDepsStartJevNamesLoop(t *testing.T) {
	log := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	occupyLoopbackPort(t, jev.DecidePort)

	defaultBootProxyDeps().startJev(&jev.Server{Logger: logger}, logger)
	assertLoopStarted(t, log.String(), "jev-decision-endpoint")
	testutil.Eventually(t, 5*time.Second, func() bool {
		return strings.Contains(log.String(), "jev decision endpoint failed")
	}, "jev loop must fail fast on the occupied port")
}

// TestDefaultBootProxyDepsStartAdvisorNamesLoop pins that the advisor advise
// endpoint spawns through the guard (#28086); the occupied port makes its
// bind fail at once.
func TestDefaultBootProxyDepsStartAdvisorNamesLoop(t *testing.T) {
	log := &bootLogSink{}
	logger := slog.New(slog.NewTextHandler(log, nil))
	occupyLoopbackPort(t, advisor.AdvisePort)

	defaultBootProxyDeps().startAdvisor(&advisor.Server{Logger: logger}, logger)
	assertLoopStarted(t, log.String(), "advisor-advise-endpoint")
	testutil.Eventually(t, 5*time.Second, func() bool {
		return strings.Contains(log.String(), "advisor advise endpoint failed")
	}, "advisor loop must fail fast on the occupied port")
}
