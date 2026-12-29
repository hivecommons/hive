package main

import (
	"context"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/hivecommons/hive/pkg/tracing"
)

// TestDefaultInitTracing_ArmsPrometheus: the real boot dependency, shared by
// hub and spoke, arms the /metrics reader only when metrics are enabled and a
// token is configured (hivecommons/hive#28204).
func TestDefaultInitTracing_ArmsPrometheus(t *testing.T) {
	for _, tc := range []struct {
		name, enabled, token string
		want                 bool
	}{
		{"off", "", "s3cret", false},
		{"no token", "1", "", false},
		{"on", "1", "s3cret", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HIVE_METRICS_ENABLED", tc.enabled)
			t.Setenv("HIVE_METRICS_TOKEN", tc.token)
			otel.SetMeterProvider(metricnoop.NewMeterProvider())
			t.Cleanup(func() { otel.SetMeterProvider(metricnoop.NewMeterProvider()) })

			ctx := context.Background()
			shutdown, err := defaultBootConfigDeps().initTracing(ctx, tracing.Config{})
			if err != nil {
				t.Fatalf("initTracing: %v", err)
			}
			t.Cleanup(func() { _ = shutdown(ctx) })
			counter, err := otel.GetMeterProvider().Meter("test").Int64Counter("hub.requests")
			if err != nil {
				t.Fatal(err)
			}
			counter.Add(ctx, 1)
			var b strings.Builder
			if err := tracing.WritePrometheus(ctx, &b, "h"); err != nil {
				t.Fatalf("WritePrometheus: %v", err)
			}
			if got := strings.Contains(b.String(), "hive_hub_requests_total"); got != tc.want {
				t.Errorf("request metrics exposed = %v, want %v:\n%s", got, tc.want, b.String())
			}
		})
	}
}
