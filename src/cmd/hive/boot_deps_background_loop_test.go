package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/datajanitor"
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
	var sb strings.Builder
	deps := defaultBootCollectorsDeps(slog.New(slog.NewTextHandler(&sb, nil)))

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
	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))
	c := tokens.NewCollector(t.TempDir(), logger)
	c.SetPersistPath(filepath.Join(t.TempDir(), "token-summary.json"))
	stop := make(chan struct{})
	defer close(stop)

	defaultBootCollectorsDeps(logger).startTokenCollector(c, stop)
	assertLoopStarted(t, sb.String(), "token-collector")
}

// TestDefaultBootCollectorsDepsDataJanitorNamesLoop pins that the /data
// janitor boot helper spawns through the guard under its own name. The
// janitor is disabled here, so the loop body returns at once.
func TestDefaultBootCollectorsDepsDataJanitorNamesLoop(t *testing.T) {
	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))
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
	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))

	defaultBootKnowledgeDeps(logger).startGitSyncer(context.Background(), knowledge.NewGitSyncer(logger))
	assertLoopStarted(t, sb.String(), "knowledge-git-syncer")
}

// TestDefaultBootKnowledgeDepsConnectorSyncerNamesLoop pins that the
// knowledge connector syncer boot helper spawns through the guard. The
// syncer has no connectors, so Run only waits for ctx.
func TestDefaultBootKnowledgeDepsConnectorSyncerNamesLoop(t *testing.T) {
	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))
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
	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))
	m, err := connector.NewMirror(connector.MirrorOptions{
		Config:    connector.PublishConfig{Connector: "docs", Layers: []string{"org"}, Root: "Hive/Knowledge"},
		Publisher: namingPublisher{},
		VaultDir:  func(string) (string, error) { return t.TempDir(), nil },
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
}

// TestDefaultBootWatchersDepsStartConfigWatcherNamesLoop pins that the
// config watcher boot helper spawns through the guard instead of a bare
// `go w.Start(ctx)`.
func TestDefaultBootWatchersDepsStartConfigWatcherNamesLoop(t *testing.T) {
	var sb strings.Builder
	logger := slog.New(slog.NewTextHandler(&sb, nil))
	w := config.NewWatcher(filepath.Join(t.TempDir(), "hive.yaml"), func(*config.Config) {}, logger)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	defaultBootWatchersDeps(logger).startConfigWatcher(ctx, w)
	assertLoopStarted(t, sb.String(), "config-watcher")
}
