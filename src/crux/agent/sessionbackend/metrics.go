package sessionbackend

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Control-socket instruments (hivecommons/crux#441), following
// serve/metrics.go and checkout/metrics.go: they are created on the global
// MeterProvider, which is OTel's delegating no-op until a host registers an
// SDK provider (crux/telemetry for the crux and crux-session binaries), so
// recording costs nothing by default and starts exporting once one is set.
//
// Attributes are bounded enums only: the request's op, mapped onto the
// protocol's fixed set with everything else folded onto "other". Never a
// session id, path or request text.
const (
	controlInstrumentationName = "github.com/hivecommons/hive/crux/agent/sessionbackend"

	controlRequestsMetric     = "crux.session.control.requests"
	controlAcceptErrorsMetric = "crux.session.control.accept.errors"

	// controlOpOther is the op attribute for anything that is not one of
	// the protocol's ops, so a client cannot invent attribute cardinality.
	controlOpOther = "other"
)

var attrOp = attribute.Key("op")

// controlMetrics holds the control-socket counters.
type controlMetrics struct {
	// requests counts every request line that parsed, by op.
	requests metric.Int64Counter
	// acceptErrors counts Accept failures on a served control socket — the
	// retry loop's only metric trace: under fd exhaustion the socket stays
	// bound but refuses every connection, and looks alive.
	acceptErrors metric.Int64Counter
}

func newControlMetrics(meter metric.Meter) controlMetrics {
	// Instrument constructors only fail on an invalid name or unit; both are
	// constants here, and the returned instrument is a usable no-op either way.
	requests, _ := meter.Int64Counter(controlRequestsMetric,
		metric.WithDescription("Control-socket requests a session served, by op."))
	acceptErrors, _ := meter.Int64Counter(controlAcceptErrorsMetric,
		metric.WithDescription("Control-socket Accept failures retried by a session's serving loop."))
	return controlMetrics{requests: requests, acceptErrors: acceptErrors}
}

var globalControlMetrics = sync.OnceValue(func() controlMetrics {
	return newControlMetrics(otel.Meter(controlInstrumentationName))
})

// boundedOp maps a client-supplied op onto the protocol's fixed set, and
// everything else onto other, the way serve/metrics.go bounds the HTTP
// method.
func boundedOp(op string) string {
	switch op {
	case "info", "type", "keys", "capture", "pipe", "attach":
		return op
	default:
		return controlOpOther
	}
}

// recordRequest counts one parsed request, labelled by its bounded op.
func (m controlMetrics) recordRequest(ctx context.Context, op string) {
	m.requests.Add(ctx, 1, metric.WithAttributes(attrOp.String(boundedOp(op))))
}

// recordAcceptError counts one retried Accept failure. The counter carries no
// attributes — an accept failure has no bounded identity to attach.
func (m controlMetrics) recordAcceptError(ctx context.Context) {
	m.acceptErrors.Add(ctx, 1)
}

// recordControlRequest and recordControlAcceptError route the package's
// recordings through the global instruments; accept runs on the serving
// goroutine with no request context, so it hands the control's own context.
func recordControlRequest(ctx context.Context, op string) {
	globalControlMetrics().recordRequest(ctx, op)
}

func recordControlAcceptError(ctx context.Context) {
	globalControlMetrics().recordAcceptError(ctx)
}
