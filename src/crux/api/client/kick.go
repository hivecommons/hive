package client

import (
	"context"
	"net/http"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/api"
)

// ctxFrom bounds one call like ctx() but keeps the caller's trace identity:
// the span context is a context value, which WithoutCancel preserves, so the
// request carries traceparent without inheriting the caller's cancellation
// (hivecommons/hive#28931).
func (r *Runtime) ctxFrom(ctx context.Context) (context.Context, context.CancelFunc) {
	d := r.Timeout
	if d <= 0 {
		d = DefaultTimeout
	}
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

// SendKickWithContext is SendKickWithSource carrying the caller's trace
// context: the POST carries a W3C traceparent header when ctx holds a span,
// so a remote runtime joins the caller's trace
// (hivecommons/hive#28931). Like the in-process manager path, the context
// carries trace identity only — the caller cancelling ctx does not abort the
// delivery, which stays bounded by the same timeout as every other kick.
func (r *Runtime) SendKickWithContext(ctx context.Context, name string, message string, source string) error {
	ctx, cancel := r.ctxFrom(ctx)
	defer cancel()
	return unavailable(r.c.Do(ctx, http.MethodPost, api.KickPath(esc(name)), api.KickRequest{Message: message, Source: source}, nil))
}

var _ crux.ContextKicker = (*Runtime)(nil)
