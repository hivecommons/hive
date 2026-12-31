package client

// The context-aware kick path lives in this file so client.go stays under
// the crux file-size ratchet (internal/testutil/crux_file_size_ratchet.txt).

import (
	"context"
	"net/http"

	"github.com/hivecommons/hive/crux/api"
	"go.opentelemetry.io/otel/trace"
)

// ctxFrom bounds ctx with the runtime's delivery timeout unless it already
// carries a deadline. Callers that hand in their own context keep their
// trace identity but not an unbounded wait.
func (r *Runtime) ctxFrom(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	d := r.Timeout
	if d <= 0 {
		d = DefaultTimeout
	}
	return context.WithTimeout(ctx, d)
}

// SendKickWithContext is SendKickWithSource with the caller's trace context:
// the W3C traceparent header rides the POST (see api.Client's request
// builder), so the serving runtime's agent.send_kick span joins the
// caller's trace instead of rooting at Background (#28931). The context
// carries trace identity only: the POST runs under a fresh delivery
// timeout, detached from the caller's cancellation, because a kick keeps
// typing after its caller's request has been answered.
func (r *Runtime) SendKickWithContext(ctx context.Context, name string, message string, source string) error {
	ctx = trace.ContextWithSpanContext(context.Background(), trace.SpanContextFromContext(ctx))
	ctx, cancel := r.ctxFrom(ctx)
	defer cancel()
	return unavailable(r.c.Do(ctx, http.MethodPost, api.KickPath(esc(name)), api.KickRequest{Message: message, Source: source}, nil))
}
