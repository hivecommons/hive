package proxy

import (
	"log/slog"
	"net"
	"net/http"

	"github.com/hivecommons/hive/crux/relaystats"
)

// sandboxRelayRefusedMsg is the one stable WARN the relay logs for every
// refusal it sends a Job (407, 403 or 503). The self-report slog feed keys the
// sandbox_relay_refused class on this text, so it must not carry the status or
// the reason; both go in attributes (hivecommons/hive self-report gap: relay
// refusals were answered to the Job but never logged, counted or reported).
const sandboxRelayRefusedMsg = "sandbox read relay: refused Job request"

// noteRelayRefusal counts one refusal and logs it at most once per status per
// throttle gap, carrying the running 407/403/503 totals as diagnostics. A 503
// additionally carries the recorded credential-mint cause: the refusal reason
// is the stable "unavailable" message, and without the cause the
// sandbox_relay_refused self-report could not say why the credential was
// unavailable (hivecommons/hive#25778).
func noteRelayRefusal(status int, reason string) {
	logNow, suppressed := relaystats.Record(status, reason)
	if !logNow {
		return
	}
	n407, n403, n503 := relaystats.Counts()
	attrs := []any{
		"status", status, "reason", reason, "suppressed_since_last_log", suppressed,
		"total_407", n407, "total_403", n403, "total_503", n503,
	}
	if status == http.StatusServiceUnavailable {
		if mint := relaystats.LastMintFailure(); mint != "" {
			attrs = append(attrs, "credential_mint_error", mint)
		}
	}
	slog.Warn(sandboxRelayRefusedMsg, attrs...)
}

func writeRelayStatus(conn net.Conn, status int, msg, extraHeaders string) {
	noteRelayRefusal(status, msg)
	writeRelayStatusRaw(conn, status, msg, extraHeaders)
}

func writeRelayUnavailable(w net.Conn, reason string) {
	noteRelayRefusal(http.StatusServiceUnavailable, reason)
	writeRelayUnavailableRaw(w, reason)
}

func writeRelayRefusal(w net.Conn, reason string) {
	noteRelayRefusal(http.StatusForbidden, reason)
	writeRelayRefusalRaw(w, reason)
}
