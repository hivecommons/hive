package lanes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/api"
	"github.com/hivecommons/hive/crux/internal/testutil"
	"github.com/nats-io/nats-server/v2/server"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// useTestLaneMetrics swaps the package's global instruments for a manual
// reader, the same way serve's metrics tests do.
func useTestLaneMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m := newLaneMetrics(mp.Meter(lanesInstrumentationName))
	prev := globalLaneMetrics
	globalLaneMetrics = func() laneMetrics { return m }
	t.Cleanup(func() {
		globalLaneMetrics = prev
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

// laneOpCounts collects the operations counter keyed by "lane.operation" (dot-joined attribute values).
func laneOpCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != laneOpsMetric {
				continue
			}
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, dp := range sum.DataPoints {
					lane, _ := dp.Attributes.Value(attrLane)
					operation, _ := dp.Attributes.Value(attrLaneOp)
					out[lane.AsString()+"."+operation.AsString()] = dp.Value
				}
			}
		}
	}
	return out
}

func TestLaneOperationsCounted(t *testing.T) {
	reader := useTestLaneMetrics(t)
	b := testBroker(t, nil)
	ctx := context.Background()
	publish(t, b, "work", api.LaneWork)
	claimed := claim(t, b, "atlas", "workers")
	if err := b.Ack(ctx, "atlas", "shared", "workers", receipt(claimed)); err != nil {
		t.Fatal(err)
	}
	counts := laneOpCounts(t, reader)
	want := map[string]int64{"shared.claim": 1, "shared.ack": 1}
	if len(counts) != len(want) {
		t.Fatalf("operations = %v, want exactly %v", counts, want)
	}
	for key, value := range want {
		if counts[key] != value {
			t.Fatalf("operation %s counted %d, want %d (all: %v)", key, counts[key], value, counts)
		}
	}
}

func TestLaneClaimRetryAndNackCounted(t *testing.T) {
	reader := useTestLaneMetrics(t)
	b := testBroker(t, func(c *Config) { c.RetryDelay, c.MaxRetryDelay = MinRetryDelay, MinRetryDelay })
	ctx := context.Background()
	publish(t, b, "poison", api.LaneWork)
	claimed := claim(t, b, "atlas", "workers")
	if err := b.Nack(ctx, "atlas", "shared", "workers", receipt(claimed)); err != nil {
		t.Fatal(err)
	}
	// Advance the clock past the retry delay, as the rotation tests do across
	// a restart, so the nacked delivery is claimable again.
	clock := claimed.Expires.Add(DefaultPollForRetryTest)
	cfg := b.Config()
	b.Close()
	restarted, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	restarted.now = func() time.Time { return clock }
	retry := claim(t, restarted, "atlas", "workers")
	if retry.Sequence != claimed.Sequence || retry.Attempt != 2 {
		t.Fatalf("retry claim %+v, want sequence %d attempt 2", retry, claimed.Sequence)
	}
	counts := laneOpCounts(t, reader)
	if counts["shared.claim"] != 1 || counts["shared.claim_retry"] != 1 || counts["shared.nack"] != 1 {
		t.Fatalf("operations = %v, want claim, claim_retry and nack counted once each", counts)
	}
}

func TestClaimCapacityRejectionCountedAndLogged(t *testing.T) {
	reader := useTestLaneMetrics(t)
	b := testBroker(t, func(c *Config) { c.MaxPending, c.MaxLedger = 1, 1 })
	logs := &logBuffer{}
	b.SetLogger(slog.New(slog.NewTextHandler(logs, nil)))
	ctx := context.Background()
	publish(t, b, "work", api.LaneWork)
	claim(t, b, "atlas", "workers")
	if _, err := b.Claim(ctx, "atlas", "shared", "workers"); !errors.Is(err, ErrCapacity) {
		t.Fatalf("second claim: %v, want capacity rejection", err)
	}
	if counts := laneOpCounts(t, reader); counts["shared.capacity_rejected"] != 1 {
		t.Fatalf("operations = %v, want one capacity_rejected", counts)
	}
	if !strings.Contains(logs.String(), "group capacity exhausted") {
		t.Fatalf("capacity rejection not logged: %s", logs)
	}
}

func TestConnectionStateReportsLifecycle(t *testing.T) {
	b := testBroker(t, nil)
	if state, connected := b.ConnectionState(); !connected || state != "connected" {
		t.Fatalf("connection state %q connected=%v, want connected", state, connected)
	}
	b.Close()
	if state, connected := b.ConnectionState(); connected || state != "closed" {
		t.Fatalf("connection state after close %q connected=%v, want closed", state, connected)
	}
}

func TestBrokerLogsConnectionStatusChanges(t *testing.T) {
	s := startServer(t, &server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoLog: true, NoSigs: true})
	port := s.Addr().(*net.TCPAddr).Port
	cfg := testConfig(fmt.Sprintf("nats://127.0.0.1:%d", port))
	cfg.Timeout = MaxTimeout
	b, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	logs := &logBuffer{}
	b.SetLogger(slog.New(slog.NewTextHandler(logs, nil)))
	// Shutting the broker's server down must surface as a logged disconnect,
	// not a silent reconnect loop.
	s.Shutdown()
	s.WaitForShutdown()
	testutil.Eventually(t, testWait, func() bool { return strings.Contains(logs.String(), "broker connection lost") },
		"disconnect not logged: %s", logs)
	// A server back on the same port lets the infinite reconnect succeed;
	// that too must be visible.
	restart := startServer(t, &server.Options{Host: "127.0.0.1", Port: port, JetStream: true, StoreDir: t.TempDir(), NoLog: true, NoSigs: true})
	defer func() {
		restart.Shutdown()
		restart.WaitForShutdown()
	}()
	testutil.Eventually(t, testWait, func() bool { return strings.Contains(logs.String(), "broker connection reestablished") },
		"reconnect not logged: %s", logs)
	if state, connected := b.ConnectionState(); !connected || state != "connected" {
		t.Fatalf("connection state after reconnect %q connected=%v", state, connected)
	}
}

// logBuffer is a mutex-guarded buffer a test logger writes to concurrently.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestLaneRenewCounted(t *testing.T) {
	reader := useTestLaneMetrics(t)
	b := testBroker(t, nil)
	publish(t, b, "work", api.LaneWork)
	claimed := claim(t, b, "atlas", "workers")
	if _, err := b.Renew(context.Background(), "atlas", "shared", "workers", receipt(claimed)); err != nil {
		t.Fatal(err)
	}
	counts := laneOpCounts(t, reader)
	if counts["shared.renew"] != 1 || counts["shared.claim"] != 1 {
		t.Fatalf("operations = %v, want one claim and one renew", counts)
	}
}
