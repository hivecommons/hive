package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Standard OpenTelemetry environment variables consulted to decide whether to
// export at all. The exporters read the full OTEL_EXPORTER_OTLP_* family
// (headers, TLS, timeouts, compression) on their own.
const (
	envEndpoint        = "OTEL_EXPORTER_OTLP_ENDPOINT"
	envTracesEndpoint  = "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"
	envMetricsEndpoint = "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"
	envProtocol        = "OTEL_EXPORTER_OTLP_PROTOCOL"
	envTracesProtocol  = "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"
	envMetricsProtocol = "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL"
	envTracesExporter  = "OTEL_TRACES_EXPORTER"
	envMetricsExporter = "OTEL_METRICS_EXPORTER"
	envSDKDisabled     = "OTEL_SDK_DISABLED"
)

// defaultServiceName is the resource service.name when OTEL_SERVICE_NAME and
// OTEL_RESOURCE_ATTRIBUTES do not name one.
const defaultServiceName = "apiproxy"

// shutdownTimeout bounds the final flush and HTTP drain so a dead collector or
// hanging client cannot hold the process open on exit.
const shutdownTimeout = 5 * time.Second

// telemetryShutdown flushes and stops whatever initTelemetry installed. It is
// safe to call more than once and is a no-op when initTelemetry installed nothing.
type telemetryShutdown func()

func noopTelemetryShutdown() {}

// initTelemetry registers the OTLP/HTTP trace and metric pipelines named by
// the environment and returns the function that flushes them. Mirrors
// crux/telemetry.Init (hivecommons/hive#28159): with no OTEL_EXPORTER_OTLP_*
// endpoint set it changes nothing and the global providers stay the zero-cost
// no-ops. On error nothing is registered, the returned shutdown is a no-op,
// and the caller keeps running with no-op providers.
func initTelemetry(ctx context.Context) (telemetryShutdown, error) {
	return initTelemetryFromEnv(ctx, os.Getenv)
}

func initTelemetryFromEnv(ctx context.Context, getenv func(string) string) (telemetryShutdown, error) {
	traces, metrics := signalsEnabled(getenv)
	if !traces && !metrics {
		return noopTelemetryShutdown, nil
	}
	for _, key := range []string{envProtocol, envTracesProtocol, envMetricsProtocol} {
		// Only OTLP over HTTP is linked in; refuse rather than send
		// protobuf-over-HTTP to a gRPC port.
		if p := strings.TrimSpace(getenv(key)); p != "" && p != "http/protobuf" {
			return noopTelemetryShutdown, fmt.Errorf("%s=%q is not supported (apiproxy exports OTLP over http/protobuf only)", key, p)
		}
	}

	res, err := newTelemetryResource(ctx)
	if err != nil {
		return noopTelemetryShutdown, err
	}

	// Build both pipelines before registering either global, so a failure
	// on the second leaves no provider (and no shut-down provider) behind.
	var (
		tp    *sdktrace.TracerProvider
		mp    *sdkmetric.MeterProvider
		stops []func(context.Context) error
	)
	if traces {
		exp, err := otlptracehttp.New(ctx)
		if err != nil {
			return noopTelemetryShutdown, fmt.Errorf("trace exporter: %w", err)
		}
		tp = sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
		stops = append(stops, tp.Shutdown)
	}
	if metrics {
		exp, err := otlpmetrichttp.New(ctx)
		if err != nil {
			for _, stop := range stops {
				_ = stop(ctx)
			}
			return noopTelemetryShutdown, fmt.Errorf("metric exporter: %w", err)
		}
		mp = sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)), sdkmetric.WithResource(res))
		stops = append(stops, mp.Shutdown)
	}
	if tp != nil {
		otel.SetTracerProvider(tp)
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	}
	if mp != nil {
		otel.SetMeterProvider(mp)
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer cancel()
			var errs []error
			for _, stop := range stops {
				errs = append(errs, stop(sctx))
			}
			if err := errors.Join(errs...); err != nil {
				otel.Handle(err)
			}
		})
	}, nil
}

// signalsEnabled reports which signals the environment asks apiproxy to export:
// a signal is on when the shared or its signal-specific endpoint is set, the
// SDK is not disabled, and its OTEL_*_EXPORTER is not "none".
func signalsEnabled(getenv func(string) string) (traces, metrics bool) {
	if strings.EqualFold(strings.TrimSpace(getenv(envSDKDisabled)), "true") {
		return false, false
	}
	shared := strings.TrimSpace(getenv(envEndpoint)) != ""
	traces = (shared || strings.TrimSpace(getenv(envTracesEndpoint)) != "") && !exporterNone(getenv(envTracesExporter))
	metrics = (shared || strings.TrimSpace(getenv(envMetricsEndpoint)) != "") && !exporterNone(getenv(envMetricsExporter))
	return traces, metrics
}

func exporterNone(v string) bool {
	return strings.EqualFold(strings.TrimSpace(v), "none")
}

// newTelemetryResource identifies this process. The apiproxy default comes
// first so OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES, applied after,
// override it.
func newTelemetryResource(ctx context.Context) (*resource.Resource, error) {
	return resource.New(ctx,
		resource.WithAttributes(attribute.String("service.name", defaultServiceName)),
		resource.WithTelemetrySDK(),
		resource.WithFromEnv(),
	)
}
