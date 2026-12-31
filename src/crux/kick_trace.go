package crux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// AttrHiveKickID is the span attribute carrying one kick attempt's id on both
// halves of the kick — the governor's agent.kick span and the runtime's
// agent.send_kick span — so the trace, log and audit records for the same
// kick can be joined (hivecommons/hive#28931). It is declared here rather
// than in pkg/tracing because the runtime stamps it and crux depends only on
// the OpenTelemetry API.
const AttrHiveKickID = "hive.kick.id"

// AttrHiveKickSource is the span attribute carrying a kick's delivery trigger
// as its leading slug ("governor-eval", "mention", "action", "send-kick", …)
// on the runtime's agent.send_kick span, so kicks from concurrent sources are
// told apart in a backend by more than agent name and an approximate
// timestamp. Only the slug is stamped, never the full trigger a mention or an
// action dispatch carries (a node id, a repo and CI run id): span attributes
// carry no issue or PR numbers, run ids or free text
// (hivecommons/hive#28931). Declared here for the same reason as
// AttrHiveKickID.
const AttrHiveKickSource = "hive.kick.source"

// NewKickID mints one id for one kick attempt (hivecommons/hive#28931):
// "k-" plus 16 hex chars from crypto/rand. It is the single generator for
// every mint site — the kick queue's records (crux/agent) and the callers
// that stamp an id on a kick's spans and audit records — so ids from either
// source keep the same shape and a backend treats them identically.
func NewKickID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate kick id: %w", err)
	}
	return "k-" + hex.EncodeToString(b), nil
}

// kickIDKey is the context key carrying the current kick's id from the
// dispatch site to the runtime's delivery span.
type kickIDKey struct{}

// ContextWithKickID returns ctx carrying id as the current kick's id. An
// empty id returns ctx unchanged. The value is telemetry metadata: no code
// path branches on it. The one place it is read as data rather than stamped
// is the sandbox queue path, which carries it as the queued record's id when
// it is queue-legal (crux/agent, hivecommons/hive#28931).
func ContextWithKickID(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, kickIDKey{}, id)
}

// KickIDFromContext returns the kick id ContextWithKickID stored, or "".
func KickIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(kickIDKey{}).(string)
	return id
}
