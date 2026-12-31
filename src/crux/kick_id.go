package crux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"
)

// One kick, one id (#28931). A kick crosses two borders — governor to
// manager in-process, hive to `crux serve` over HTTP — and each side records
// it independently: the governor's agent.kick span and audit log line on one
// side, the manager's agent.send_kick span on the other. The id and the
// attribute keys here are the shared vocabulary: both sides stamp
// KickIDAttrKey, so log, span and audit records of the same kick join
// without guessing by agent name plus an approximate timestamp.

const (
	// KickIDAttrKey is the span attribute carrying a kick's id. Both the
	// governor's agent.kick span and the manager's agent.send_kick span
	// stamp it for the same kick.
	KickIDAttrKey = "kick.id"
	// KickSourceAttrKey is the span attribute carrying a kick's trigger
	// ("governor-eval", a mention source, a hook name), so kicks from
	// concurrent sources are distinguishable in the backend.
	KickSourceAttrKey = "kick.source"

	// kickIDRandomBytes is the random tail of a minted kick id: enough that
	// two kicks minted in the same millisecond never collide.
	kickIDRandomBytes = 4
)

// kickIDKey is the unexported context key type for WithKickID. A struct type
// keeps the value invisible to any other package.
type kickIDKey struct{}

// WithKickID returns ctx carrying id, so a runtime delivering the kick can
// stamp the same id on its agent.send_kick span the dispatcher stamped on
// its agent.kick span and logged. The id is metadata only: like the trace
// context it travels with, it never changes delivery behaviour.
func WithKickID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, kickIDKey{}, id)
}

// KickIDFromContext returns the kick id WithKickID put on ctx, or "".
func KickIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(kickIDKey{}).(string)
	return id
}

// NewKickID mints a kick id: a millisecond timestamp, so ids sort
// chronologically in logs and span backends, plus random bytes for
// same-millisecond uniqueness. It never returns empty and never fails;
// crypto/rand panics only on unsupported platforms.
func NewKickID() string {
	var b [kickIDRandomBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("crux: crypto/rand: %v", err))
	}
	return fmt.Sprintf("kick-%x-%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

// ContextKicker is implemented by runtimes that can parent the delivery
// span to the caller's trace (#28931): the in-process agent manager, the
// sidecar API client (which carries the W3C traceparent header over the
// wire) and the test recorder. It is deliberately not part of Runtime:
// every runtime keeps its context-less SendKick/SendKickWithSource, and
// callers route through SendKickWithContext so a runtime without the
// method (a third-party Runtime) is unchanged.
type ContextKicker interface {
	// SendKickWithContext is SendKickWithSource with the caller's context.
	// The context carries trace identity and a kick id only; it does not
	// cancel the delivery.
	SendKickWithContext(ctx context.Context, name string, message string, source string) error
}

// SendKickWithContext delivers a kick through rt with ctx's trace context
// when rt supports it, falling back to the context-less calls otherwise.
// An empty source keeps the fallback on SendKick — its per-runtime default
// source is the caller's business, not this helper's.
func SendKickWithContext(ctx context.Context, rt Runtime, name, message, source string) error {
	if ck, ok := rt.(ContextKicker); ok {
		return ck.SendKickWithContext(ctx, name, message, source)
	}
	if source == "" {
		return rt.SendKick(name, message)
	}
	return rt.SendKickWithSource(name, message, source)
}
