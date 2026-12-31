package serve

import (
	"context"
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// kickTraceContext extracts W3C trace context from a kick request's headers,
// so the runtime's agent.send_kick span joins the caller's trace across the
// HTTP border (hivecommons/hive#28931). A request without traceparent (or a
// caller with tracing disabled) yields the plain request context: the runtime
// then starts a root span, exactly as before. The context carries trace
// identity only — the runtime's kick path never cancels on it.
func kickTraceContext(r *http.Request) context.Context {
	return otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
}
