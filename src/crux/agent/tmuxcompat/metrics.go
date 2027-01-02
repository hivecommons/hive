package tmuxcompat

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Session-server instruments (hivecommons/crux#469), following
// agent/sessionbackend/metrics.go and serve/metrics.go: they are created on
// the global MeterProvider, which is OTel's delegating no-op until a host
// registers an SDK provider, so recording costs nothing by default and
// starts exporting once one is set. The crux-tmux server itself registers
// no provider — like its control sockets, the counters stay in the process
// until a host embedding Serve supplies one — so its operational record is
// the slog stream WithLogger directs (client.go serverMain).
//
// Attributes are bounded enums only: the command, resolved onto the fixed
// command table in commands.go with everything else folded onto "other",
// and the backend kind the server itself picked. Never a session id, a
// socket path or a request payload.
const (
	tmuxInstrumentationName = "github.com/hivecommons/hive/crux/agent/tmuxcompat"

	tmuxSessionsCreatedMetric = "crux.tmux.sessions.created"
	tmuxSessionsExitedMetric  = "crux.tmux.sessions.exited"
	tmuxRequestsMetric        = "crux.tmux.requests"
	tmuxRequestFailuresMetric = "crux.tmux.request.failures"
	tmuxAcceptErrorsMetric    = "crux.tmux.accept.errors"

	// tmuxCommandOther is the command attribute for anything the fixed
	// command table does not resolve, so a client cannot invent attribute
	// cardinality.
	tmuxCommandOther = "other"
)

var (
	attrCommand = attribute.Key("command")
	attrBackend = attribute.Key("backend")
)

// tmuxMetrics holds the session-server counters.
type tmuxMetrics struct {
	// sessionsCreated and sessionsExited count the session lifecycle, by
	// backend kind: until crux#469 a session that died left no server-side
	// trace at all.
	sessionsCreated metric.Int64Counter
	sessionsExited  metric.Int64Counter
	// requests counts every command the server attempted to run, by command;
	// requestFailures counts the ones that failed, with the same label, so
	// the two form a ratio.
	requests        metric.Int64Counter
	requestFailures metric.Int64Counter
	// acceptErrors counts Accept failures retried by the serving loop — the
	// retry loop's only metric trace: under fd exhaustion the socket stays
	// bound but refuses every connection, and looks alive.
	acceptErrors metric.Int64Counter
}

func newTmuxMetrics(meter metric.Meter) tmuxMetrics {
	// Instrument constructors only fail on an invalid name or unit; both are
	// constants here, and the returned instrument is a usable no-op either way.
	sessionsCreated, _ := meter.Int64Counter(tmuxSessionsCreatedMetric,
		metric.WithDescription("Sessions the tmux-compatible server created, by backend."))
	sessionsExited, _ := meter.Int64Counter(tmuxSessionsExitedMetric,
		metric.WithDescription("Sessions the tmux-compatible server ended, by backend."))
	requests, _ := meter.Int64Counter(tmuxRequestsMetric,
		metric.WithDescription("Commands the tmux-compatible server attempted, by command."))
	requestFailures, _ := meter.Int64Counter(tmuxRequestFailuresMetric,
		metric.WithDescription("Commands the tmux-compatible server failed to execute, by command."))
	acceptErrors, _ := meter.Int64Counter(tmuxAcceptErrorsMetric,
		metric.WithDescription("Accept failures retried by the tmux-compatible server's serving loop."))
	return tmuxMetrics{
		sessionsCreated: sessionsCreated, sessionsExited: sessionsExited,
		requests: requests, requestFailures: requestFailures, acceptErrors: acceptErrors,
	}
}

var globalTmuxMetrics = sync.OnceValue(func() tmuxMetrics {
	return newTmuxMetrics(otel.Meter(tmuxInstrumentationName))
})

// boundedCommand maps a request's first word onto the fixed command table
// (commands.go) — a name, an alias or an unambiguous prefix resolves to the
// canonical name — and everything else onto other, the way
// serve/metrics.go bounds the HTTP method, so client input never adds a
// series.
func boundedCommand(name string) string {
	if cmd, err := findCommand(name); err == nil {
		return cmd.name
	}
	return tmuxCommandOther
}

// recordRequest counts one attempted command, labelled by its bounded name.
func (m tmuxMetrics) recordRequest(ctx context.Context, command string) {
	m.requests.Add(ctx, 1, metric.WithAttributes(attrCommand.String(boundedCommand(command))))
}

// recordRequestFailure counts one failed command, with the same label as
// recordRequest, so the two counters share a denominator.
func (m tmuxMetrics) recordRequestFailure(ctx context.Context, command string) {
	m.requestFailures.Add(ctx, 1, metric.WithAttributes(attrCommand.String(boundedCommand(command))))
}

// recordSessionCreated and recordSessionExited count the session lifecycle,
// labelled by the backend kind the server picked, never a client value.
func (m tmuxMetrics) recordSessionCreated(ctx context.Context, backend string) {
	m.sessionsCreated.Add(ctx, 1, metric.WithAttributes(attrBackend.String(backend)))
}

func (m tmuxMetrics) recordSessionExited(ctx context.Context, backend string) {
	m.sessionsExited.Add(ctx, 1, metric.WithAttributes(attrBackend.String(backend)))
}

// recordAcceptError counts one retried Accept failure. The counter carries
// no attributes — an accept failure has no bounded identity to attach.
func (m tmuxMetrics) recordAcceptError(ctx context.Context) {
	m.acceptErrors.Add(ctx, 1)
}

// recordTmuxRequest and the wrappers below route the package's recordings
// through the global instruments; the serving paths run on the server's own
// context, not a request context, the way sessionbackend's do.
func recordTmuxRequest(ctx context.Context, command string) {
	globalTmuxMetrics().recordRequest(ctx, command)
}

func recordTmuxRequestFailure(ctx context.Context, command string) {
	globalTmuxMetrics().recordRequestFailure(ctx, command)
}

func recordTmuxSessionCreated(ctx context.Context, backend string) {
	globalTmuxMetrics().recordSessionCreated(ctx, backend)
}

func recordTmuxSessionExited(ctx context.Context, backend string) {
	globalTmuxMetrics().recordSessionExited(ctx, backend)
}

func recordTmuxAcceptError(ctx context.Context) {
	globalTmuxMetrics().recordAcceptError(ctx)
}
