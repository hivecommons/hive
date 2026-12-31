package serve

import (
	"context"
	"net/http"

	"github.com/hivecommons/hive/crux"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// kickTraceContext extracts W3C trace context from a kick request's headers,
// so the runtime's agent.send_kick span joins the caller's trace across the
// HTTP border, and carries the request's kick id (its body's kick_id field)
// so both halves of one kick keep the same id over the wire
// (hivecommons/hive#28931). A request without traceparent (or a caller with
// tracing disabled) yields the plain request context: the runtime then starts
// a root span, exactly as before, and mints its own id when the body carries
// none. The context carries trace identity only — the runtime's kick path
// never cancels on it.
func kickTraceContext(r *http.Request, kickID string) context.Context {
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	return crux.ContextWithKickID(ctx, kickID)
}
