package dashboard

import (
	"fmt"
	"strings"
	"time"
)

// /metrics series for chat and notification delivery
// (hivecommons/hive#26056).
//
// Exposed series (labels: hive_id, plus backend/channel and a fixed outcome
// vocabulary — never per-user or per-channel-instance, so the label sets
// cannot grow with traffic):
//
//	hive_chat_delivery_sent_total{hive_id,backend}               — chunks the transport accepted
//	hive_chat_delivery_retried_total{hive_id,backend}            — sends retried after a failure
//	hive_chat_delivery_dropped_total{hive_id,backend,reason}     — chunks never delivered (send_failed | queue_full)
//	hive_chat_poll_failures_total{hive_id,backend,reason}        — inbound poll failures (auth_rejected | error)
//	hive_chat_delivery_last_success_timestamp_seconds{hive_id,backend,kind} — unix time of the last accepted send/poll (kind: send | poll); omitted while never successful
//	hive_notify_delivery_total{hive_id,channel,outcome}          — webhook notification outcomes (sent | failed | rate_limited)
//	hive_notify_delivery_last_success_timestamp_seconds{hive_id,channel}    — unix time of the last accepted notification; omitted while never successful
//
// All counters are cumulative since process start, matching the other
// hive_* series. A scraper derives the dead-bot condition the issue
// describes from rate()/increase(): hive_chat_poll_failures_total{reason="auth_rejected"}
// climbing while hive_chat_delivery_last_success_timestamp_seconds{kind="poll"}
// stops moving.

// writeChatDeliveryMetrics emits the chat spine's per-backend delivery
// series. Nothing is written when no backend is wired.
func writeChatDeliveryMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), statuses []ChatDeliveryStatus) {
	if len(statuses) == 0 {
		return
	}
	writeHeader("hive_chat_delivery_sent_total",
		"Chat chunks the transport accepted since process start, by backend.", "counter")
	for _, st := range statuses {
		fmt.Fprintf(b, "hive_chat_delivery_sent_total{hive_id=%s,backend=%s} %d\n",
			promQuote(hiveID), promQuote(st.Backend), st.SentTotal)
	}
	writeHeader("hive_chat_delivery_retried_total",
		"Chat sends that failed and were retried since process start, by backend.", "counter")
	for _, st := range statuses {
		fmt.Fprintf(b, "hive_chat_delivery_retried_total{hive_id=%s,backend=%s} %d\n",
			promQuote(hiveID), promQuote(st.Backend), st.RetriedTotal)
	}
	writeHeader("hive_chat_delivery_dropped_total",
		"Chat messages never delivered since process start, by backend and reason (send_failed: retries exhausted or non-retryable; queue_full: dropped at enqueue).", "counter")
	for _, st := range statuses {
		fmt.Fprintf(b, "hive_chat_delivery_dropped_total{hive_id=%s,backend=%s,reason=%s} %d\n",
			promQuote(hiveID), promQuote(st.Backend), promQuote("send_failed"), st.DroppedTotal)
		fmt.Fprintf(b, "hive_chat_delivery_dropped_total{hive_id=%s,backend=%s,reason=%s} %d\n",
			promQuote(hiveID), promQuote(st.Backend), promQuote("queue_full"), st.QueueDroppedTotal)
	}
	writeHeader("hive_chat_poll_failures_total",
		"Inbound chat poll failures since process start, by backend and reason (auth_rejected: bad token or missing permissions; error: anything else).", "counter")
	for _, st := range statuses {
		fmt.Fprintf(b, "hive_chat_poll_failures_total{hive_id=%s,backend=%s,reason=%s} %d\n",
			promQuote(hiveID), promQuote(st.Backend), promQuote("error"), st.PollFailureTotal)
		fmt.Fprintf(b, "hive_chat_poll_failures_total{hive_id=%s,backend=%s,reason=%s} %d\n",
			promQuote(hiveID), promQuote(st.Backend), promQuote("auth_rejected"), st.PollAuthFailureTotal)
	}
	writeChatLastSuccessMetrics(b, hiveID, writeHeader, statuses)
}

// writeChatLastSuccessMetrics emits the last-success gauges. Rows for a
// backend that never succeeded are omitted rather than written as 0: a zero
// would read as "last success at the epoch", not "never".
func writeChatLastSuccessMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), statuses []ChatDeliveryStatus) {
	var wroteHeader bool
	for _, st := range statuses {
		for _, kind := range []struct {
			label string
			at    time.Time
		}{{"send", st.LastSendSuccess}, {"poll", st.LastPollSuccess}} {
			if kind.at.IsZero() {
				continue
			}
			if !wroteHeader {
				writeHeader("hive_chat_delivery_last_success_timestamp_seconds",
					"Unix time of the last chat send/poll the transport accepted, by backend and kind; omitted while a kind has never succeeded.", "gauge")
				wroteHeader = true
			}
			fmt.Fprintf(b, "hive_chat_delivery_last_success_timestamp_seconds{hive_id=%s,backend=%s,kind=%s} %d\n",
				promQuote(hiveID), promQuote(st.Backend), promQuote(kind.label), kind.at.Unix())
		}
	}
}

// writeNotifyDeliveryMetrics emits the webhook notifier's per-channel
// outcome series. Nothing is written when no channel is wired.
func writeNotifyDeliveryMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), statuses []NotifyChannelStatus) {
	if len(statuses) == 0 {
		return
	}
	writeHeader("hive_notify_delivery_total",
		"Webhook notification outcomes since process start, by channel and outcome (sent | failed | rate_limited; rate_limited counts sends the channel's cooldown held back).", "counter")
	for _, st := range statuses {
		for _, out := range []struct {
			label string
			v     int64
		}{{"sent", st.Sent}, {"failed", st.Failed}, {"rate_limited", st.RateLimited}} {
			fmt.Fprintf(b, "hive_notify_delivery_total{hive_id=%s,channel=%s,outcome=%s} %d\n",
				promQuote(hiveID), promQuote(st.Channel), promQuote(out.label), out.v)
		}
	}
	var wroteHeader bool
	for _, st := range statuses {
		if st.LastSent.IsZero() {
			continue
		}
		if !wroteHeader {
			writeHeader("hive_notify_delivery_last_success_timestamp_seconds",
				"Unix time of the last notification the channel accepted; omitted while the channel has never accepted one.", "gauge")
			wroteHeader = true
		}
		fmt.Fprintf(b, "hive_notify_delivery_last_success_timestamp_seconds{hive_id=%s,channel=%s} %d\n",
			promQuote(hiveID), promQuote(st.Channel), st.LastSent.Unix())
	}
}
