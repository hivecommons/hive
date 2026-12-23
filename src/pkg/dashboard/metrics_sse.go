package dashboard

import (
	"fmt"
	"strings"
)

// writeSSEMetrics appends the contribute SSE live-activity stream series
// (hivecommons/hive#26075) to the /metrics exposition:
//
//	hive_sse_subscribers{hive_id}            — live subscribers (gauge)
//	hive_sse_events_dropped_total{hive_id}   — events discarded for a full subscriber buffer
//	hive_sse_streams_ended_total{hive_id,reason} — streams ended, by close reason
//
// All three are PROCESS-LOCAL state on the sseRegistry (unlike the file-backed
// counters elsewhere on this endpoint): a subscriber gauge is inherently
// runtime state, and the dropped/ended counters describe this process's own
// streams, so they reset on restart by design — a scraper derives rates the
// usual way and an alert on the gauge survives the reset. Labels stay bounded:
// the close reason is the fixed sseEnd* enum; there are no per-client or
// per-session labels.
//
// Nil-safe: a hub built without an SSE registry (nil contributeHub on a
// metrics-only server) simply emits nothing, like the other optional series.
func writeSSEMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), hub *ContributeWSHub) {
	if hub == nil || hub.sse == nil {
		return
	}
	reg := hub.sse

	writeHeader("hive_sse_subscribers",
		"Current subscribers to the contribute SSE live-activity stream (/api/contribute/events).", "gauge")
	fmt.Fprintf(b, "hive_sse_subscribers{hive_id=%s} %d\n", promQuote(hiveID), reg.count())

	writeHeader("hive_sse_events_dropped_total",
		"Events discarded because a contribute SSE subscriber's buffer was full, since process start.", "counter")
	fmt.Fprintf(b, "hive_sse_events_dropped_total{hive_id=%s} %d\n", promQuote(hiveID), reg.droppedEvents())

	writeHeader("hive_sse_streams_ended_total",
		"Contribute SSE streams ended since process start, by close reason (client_disconnect, write_error, registry_closed).", "counter")
	// Every reason in the fixed enum is emitted, including at 0: an operator
	// alerting on hive_sse_streams_ended_total{reason="write_error"} must see a
	// 0 series on a healthy hive, not an absent one.
	for _, reason := range sseEndReasons {
		fmt.Fprintf(b, "hive_sse_streams_ended_total{hive_id=%s,reason=%s} %d\n",
			promQuote(hiveID), promQuote(reason), reg.endCount(reason))
	}
}
