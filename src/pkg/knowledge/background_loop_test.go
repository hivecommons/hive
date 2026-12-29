package knowledge

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

// loopLogBuffer is a mutex-guarded log sink: the loops under test log from
// their own goroutines, so the buffer must be safe for concurrent writes.
type loopLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *loopLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *loopLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestSpawnBackgroundLoopRunsFnAndLogsName pins the observability half of
// the package's loop guard (hivecommons/hive#28086, mirroring the
// daemon-side guard from #26055): a loop started through
// spawnBackgroundLoop logs its name, so a hung or dead loop is attributable
// from the daemon's structured log.
func TestSpawnBackgroundLoopRunsFnAndLogsName(t *testing.T) {
	var sb strings.Builder
	done := make(chan struct{})
	spawnBackgroundLoop(slog.New(slog.NewTextHandler(&sb, nil)), "test-loop", func() { close(done) })

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("spawned loop did not run")
	}
	if out := sb.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "test-loop") {
		t.Fatalf("missing start log naming the loop:\n%s", out)
	}
}

// TestRunBackgroundLoopPanicLogsAndRepanics pins the panic half of the
// guard: the panic is logged with the loop's name, panic value and stack
// through slog, then re-panicked so the process-death policy is unchanged.
func TestRunBackgroundLoopPanicLogsAndRepanics(t *testing.T) {
	var sb strings.Builder
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("runBackgroundLoop must re-panic so the process-death policy is unchanged")
		}
		if r != "boom" {
			t.Fatalf("re-panic value = %v, want the original panic value", r)
		}
		out := sb.String()
		for _, want := range []string{"background loop panicked", "boom-loop", "boom", "stack"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q in panic log:\n%s", want, out)
			}
		}
	}()
	runBackgroundLoop(slog.New(slog.NewTextHandler(&sb, nil)), "boom-loop", func() { panic("boom") })
}

// TestRunBackgroundLoopNilLoggerFallsBackToDefault covers the nil-logger
// fallback: a nil logger must not turn the guard into a second panic.
func TestRunBackgroundLoopNilLoggerFallsBackToDefault(t *testing.T) {
	ran := false
	runBackgroundLoop(nil, "nil-logger-loop", func() { ran = true })
	if !ran {
		t.Fatal("fn did not run with a nil logger")
	}
}

// TestBeadSynthesizerStartBackgroundNamesLoop pins that the synthesizer's
// background loop is started under the named guard (#28086): the start line
// is written synchronously by StartBackground, so it is already in the log
// when the call returns.
func TestBeadSynthesizerStartBackgroundNamesLoop(t *testing.T) {
	srv, _ := newMockWikiServer(t)
	store := newTestStore(t)
	logs := &loopLogBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	api := NewKnowledgeAPI([]LayerConfig{{Type: LayerProject, URL: srv.URL}},
		KnowledgeConfig{Enabled: true, Engine: "llm-wiki"}, logger)
	synth := NewBeadSynthesizer(map[string]*beads.Store{"scanner": store}, api, BeadSynthesizerConfig{
		Schedule:         "hourly",
		MinConfidence:    0.5,
		TargetLayer:      "project",
		MaxFactsPerCycle: 20,
		VaultPath:        t.TempDir(),
	}, logger, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	synth.StartBackground(ctx)
	defer synth.Stop()

	if out := logs.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "knowledge-bead-synthesizer") {
		t.Fatalf("StartBackground must name the loop it starts:\n%s", out)
	}
}

// TestPromotionSchedulerStartBackgroundNamesLoop pins that the promotion
// scheduler's background loop is started under the named guard (#28086).
func TestPromotionSchedulerStartBackgroundNamesLoop(t *testing.T) {
	probe := newPromoteProbe("naming-fact", 0.95, "verified")
	defer probe.close()
	cfg := CuratorConfig{Enabled: boolPtr(true), Schedule: "daily", AutoPromoteThreshold: 0.9}
	logs := &loopLogBuffer{}
	s := NewPromotionScheduler(probe.promoter(cfg), cfg, slog.New(slog.NewTextHandler(logs, nil)))

	s.StartBackground(context.Background())
	defer s.Stop()

	if out := logs.String(); !strings.Contains(out, "background loop started") || !strings.Contains(out, "knowledge-promotion-scheduler") {
		t.Fatalf("StartBackground must name the loop it starts:\n%s", out)
	}
}
