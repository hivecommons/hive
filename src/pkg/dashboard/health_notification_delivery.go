package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/deliveryhealth"
)

// Notification and chat delivery health (hivecommons/hive#26056).
//
// A Discord bot whose token was revoked logged one Error and then Debug lines
// forever, and a chat chunk dropped after its retries left one Warn: /api/health,
// /api/health/deep and /metrics stayed green while every notification and chat
// command silently stopped. The chat drain loop, the Discord poll loop and the
// webhook notifier now record into pkg/deliveryhealth; this file turns that
// registry into a health check and Prometheus series.
//
// A sustained 401/403 on the bot's poll fails the check (nothing gets through
// until an operator fixes the token); a streak of dropped sends or failed
// polls warns. The check is omitted until some channel has recorded a send or
// poll, so a hive with no channel configured is not reported.

const healthCheckNotificationDelivery = "notification_delivery"

// deliveryHealthSnapshotFn is a test seam; nil ⇒ deliveryhealth.Snapshot.
var deliveryHealthSnapshotFn func() []deliveryhealth.Backend

func currentDeliveryHealth() []deliveryhealth.Backend {
	if deliveryHealthSnapshotFn != nil {
		return deliveryHealthSnapshotFn()
	}
	return deliveryhealth.Snapshot()
}

// notificationDeliveryCheck grades every recorded channel into one check.
func notificationDeliveryCheck() (status, detail string, ok bool) {
	return deliveryhealth.Check(currentDeliveryHealth())
}

// deliveryOutcomes is the fixed outcome order for the counter series, so
// every backend exports the same label values (zero included) and a rate()
// over a series that has never failed is 0 rather than absent.
var deliveryOutcomes = []string{
	deliveryhealth.OutcomeSent,
	deliveryhealth.OutcomeDropped,
	deliveryhealth.OutcomeQueueFull,
	deliveryhealth.OutcomeRateLimited,
	deliveryhealth.OutcomePollFailed,
	deliveryhealth.OutcomePollAuthRejected,
}

// writeDeliveryHealthMetrics appends the delivery series:
//
//	hive_notification_delivery_total{hive_id,path,backend,outcome}
//	hive_notification_last_success_timestamp_seconds{hive_id,path,backend,direction}
//	hive_notification_auth_rejected{hive_id,path,backend}
//
// Nothing is written when no channel has recorded anything.
func writeDeliveryHealthMetrics(b *strings.Builder, hiveID string, writeHeader func(name, help, typ string), snap []deliveryhealth.Backend) {
	if len(snap) == 0 {
		return
	}
	writeHeader("hive_notification_delivery_total",
		"Chat and notification deliveries per channel and outcome since process start (sent, dropped, queue_full, rate_limited, poll_failed, poll_auth_rejected).", "counter")
	for _, be := range snap {
		for _, o := range deliveryOutcomes {
			fmt.Fprintf(b, "hive_notification_delivery_total{hive_id=%s,path=%s,backend=%s,outcome=%s} %d\n",
				promQuote(hiveID), promQuote(be.Path), promQuote(be.Backend), promQuote(o), be.Counts[o])
		}
	}
	writeHeader("hive_notification_last_success_timestamp_seconds",
		"Unix time of the last successful outbound send or inbound poll per channel; absent until the first success.", "gauge")
	for _, be := range snap {
		writeDeliveryTimestamp(b, hiveID, be, "send", be.LastSent)
		writeDeliveryTimestamp(b, hiveID, be, "poll", be.LastPollOK)
	}
	writeHeader("hive_notification_auth_rejected",
		"1 while the channel's transport answers 401/403 (bad token or missing permissions), else 0.", "gauge")
	for _, be := range snap {
		v := 0
		if !be.AuthRejectedSince.IsZero() {
			v = 1
		}
		fmt.Fprintf(b, "hive_notification_auth_rejected{hive_id=%s,path=%s,backend=%s} %d\n",
			promQuote(hiveID), promQuote(be.Path), promQuote(be.Backend), v)
	}
}

func writeDeliveryTimestamp(b *strings.Builder, hiveID string, be deliveryhealth.Backend, direction string, t time.Time) {
	if t.IsZero() {
		return
	}
	fmt.Fprintf(b, "hive_notification_last_success_timestamp_seconds{hive_id=%s,path=%s,backend=%s,direction=%s} %d\n",
		promQuote(hiveID), promQuote(be.Path), promQuote(be.Backend), promQuote(direction), t.Unix())
}
