package crux

import "context"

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

// kickIDKey is the context key carrying the current kick's id from the
// dispatch site to the runtime's delivery span.
type kickIDKey struct{}

// ContextWithKickID returns ctx carrying id as the current kick's id. An
// empty id returns ctx unchanged. The value is trace metadata only: no code
// path may select behaviour on it.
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
