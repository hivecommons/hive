package crux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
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
	// KickSourceAttrKey is the span attribute carrying a kick's source
	// class ("governor-eval", "mention", "action"), so kicks from
	// concurrent sources are distinguishable in the backend. It carries
	// KickSourceClass of the trigger, never the trigger itself.
	KickSourceAttrKey = "kick.source"

	// kickIDRandomBytes is the random tail of a minted kick id. Four bytes
	// make a same-millisecond collision negligible (about one in four
	// billion per pair) — probabilistic, like any random id, not a
	// guarantee.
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
// same-millisecond uniqueness. It never returns empty and never fails: the
// id is telemetry metadata, not a delivery precondition, so a crypto/rand
// failure degrades the tail to the process id and a counter (kickIDFallback)
// instead of taking the kick down with it.
func NewKickID() string {
	var b [kickIDRandomBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return kickIDFallback()
	}
	return fmt.Sprintf("kick-%x-%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

// kickIDSeq numbers the fallback ids minted inside one process; with the
// process id it keeps fallback ids distinct without a CSPRNG.
var kickIDSeq atomic.Uint64

// kickIDFallback mints the id NewKickID falls back to when crypto/rand
// fails: same shape and ordering, a weaker but still process-unique tail.
func kickIDFallback() string {
	return fmt.Sprintf("kick-%x-p%d-%d", time.Now().UnixMilli(), os.Getpid(), kickIDSeq.Add(1))
}

// kickSourceClassMax bounds the value KickSourceClass returns. The known
// classes ("canary-refusal-retry" is the longest) fit; anything longer is
// not a class but a source string that followed no known shape, and an
// attribute is not where it belongs.
const kickSourceClassMax = 24

// KickSourceClass reduces a kick trigger to the bounded value stamped as
// KickSourceAttrKey: the class before the trigger's first colon. Full
// triggers carry high-cardinality join parts after that colon —
// "mention:<GitHub node id>", "action:<repo>:<run id>:<attempt>" — and node
// ids, run ids, repo names and free text never become span attributes (see
// crux-cli.md, Telemetry). The full trigger keeps flowing where it is the
// join key: the audit log, prompt history and delivery bookkeeping. A
// trigger without a colon ("governor-eval", "send-kick") is its own class;
// the cap keeps a source that followed no known shape (`crux serve` accepts
// any Source in its kick POST) from landing unbounded text on a span.
func KickSourceClass(trigger string) string {
	class, _, _ := strings.Cut(trigger, ":")
	if len(class) > kickSourceClassMax {
		class = class[:kickSourceClassMax]
		// Back off to a rune boundary: a byte-count cut can split a
		// multi-byte character, and an attribute must not hold invalid
		// UTF-8.
		for len(class) > 0 && !utf8.ValidString(class) {
			class = class[:len(class)-1]
		}
	}
	return class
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
