package hub

// A deferred installation webhook the hub discards is logged and counted
// (#29018).

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestPendingWebhookDropIsLoggedAndCounted(t *testing.T) {
	for _, tc := range []struct {
		name, hiveID string
		age          time.Duration
		reason       string
		logged       []string
	}{
		{"expired", "h1", 2 * pendingWebhookExpiry, "expired",
			[]string{"level=WARN", "org=Acme", "installation_id=200", "age="}},
		{"no hive", "does-not-exist", 0, "no_hive",
			[]string{"level=WARN", "org=Acme", "installation_id=200", "hive_id=does-not-exist"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := useTestHubMetrics(t)
			var logs bytes.Buffer
			s := newWebhookHub()
			s.logger = slog.New(slog.NewTextHandler(&logs, nil))
			s.pendingWebhooks["acme"] = &pendingWebhookEntry{
				Org:            "Acme",
				AppID:          100,
				InstallationID: 200,
				ReceivedAt:     time.Now().Add(-tc.age),
			}

			// The spoke keeps asking; one delivery is one drop.
			s.checkPendingWebhookMatch("acme", tc.hiveID)
			s.checkPendingWebhookMatch("acme", tc.hiveID)

			if _, ok := s.pendingWebhooks["acme"]; ok {
				t.Error("dropped entry is still in the map")
			}
			for _, want := range tc.logged {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("log lacks %q: %s", want, logs.String())
				}
			}
			if got := strings.Count(logs.String(), "level=WARN"); got != 1 {
				t.Errorf("warnings = %d, want 1: %s", got, logs.String())
			}

			var rm metricdata.ResourceMetrics
			if err := reader.Collect(context.Background(), &rm); err != nil {
				t.Fatalf("Collect: %v", err)
			}
			counts := map[string]int64{}
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					if m.Name != MetricHubPendingWebhookDropped {
						continue
					}
					sum, ok := m.Data.(metricdata.Sum[int64])
					if !ok {
						t.Fatalf("%s data type = %T, want Sum[int64]", m.Name, m.Data)
					}
					for _, dp := range sum.DataPoints {
						if dp.Attributes.Len() != 1 {
							t.Errorf("attributes = %v, want exactly reason", dp.Attributes)
						}
						reason, _ := dp.Attributes.Value(attrHubReason)
						counts[reason.AsString()] += dp.Value
					}
				}
			}
			if len(counts) != 1 || counts[tc.reason] != 1 {
				t.Errorf("drop counts = %v, want {%s: 1}", counts, tc.reason)
			}
		})
	}
}
