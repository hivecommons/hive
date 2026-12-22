package dashboard

import (
	"fmt"
	"time"
)

// Chat and notification delivery health (hivecommons/hive#26056).
//
// A dead transport used to leave every signal green: the Discord poll loop
// logs one Error and then Debug lines forever once its token is revoked, a
// dropped chat chunk and a full queue produce single Warns, and a failing
// webhook notifier dedupes its errors — so /api/health, /metrics and the
// dashboard pill all stayed "ok" while nothing reached a human. The deep
// health check and the /metrics series below restore that signal without
// touching the log-dedup designs (they exist to avoid ~17k lines/day).
//
// The status types are defined here rather than in pkg/chat / pkg/notify
// because pkg/chat's own tests import this package; the composition root
// adapts the packages' snapshots into these consumer-defined shapes (the
// same pattern the provider gateways use).

// ChatDeliveryStatus is one chat backend's delivery health as the deep-health
// check and /metrics report it.
type ChatDeliveryStatus struct {
	Backend string `json:"backend"`
	// SentTotal counts chunks the transport accepted.
	SentTotal int64 `json:"sent_total"`
	// RetriedTotal counts sends that failed at least once and were retried.
	RetriedTotal int64 `json:"retried_total"`
	// DroppedTotal counts chunks dropped after exhausting retries or on a
	// non-retryable error.
	DroppedTotal int64 `json:"dropped_total"`
	// QueueDroppedTotal counts messages dropped at enqueue on a full queue.
	QueueDroppedTotal int64 `json:"queue_dropped_total"`
	// PollFailureTotal counts inbound poll errors of any kind;
	// PollAuthFailureTotal the subset the transport reported as an
	// authorization rejection (bad token, missing permissions).
	PollFailureTotal     int64 `json:"poll_failure_total"`
	PollAuthFailureTotal int64 `json:"poll_auth_failure_total"`
	// ConsecutiveSendFailures / ConsecutivePollFailures are the live
	// streaks; they reset on the next success.
	ConsecutiveSendFailures int `json:"consecutive_send_failures"`
	ConsecutivePollFailures int `json:"consecutive_poll_failures"`
	// PollAuthRejected reports that the most recent poll failure was an
	// authorization rejection and no poll has succeeded since.
	PollAuthRejected bool `json:"poll_auth_rejected"`
	// LastSendSuccess / LastPollSuccess are zero when never.
	LastSendSuccess time.Time `json:"last_send_success"`
	LastPollSuccess time.Time `json:"last_poll_success"`
}

// NotifyChannelStatus is one notification channel's (ntfy, slack, discord
// webhook) outcome tally as the deep-health check and /metrics report it.
type NotifyChannelStatus struct {
	// Channel is the channel name: ntfy, slack or discord.
	Channel string `json:"channel"`
	// Sent / Failed / RateLimited are cumulative since process start.
	Sent        int64 `json:"sent"`
	Failed      int64 `json:"failed"`
	RateLimited int64 `json:"rate_limited"`
	// ConsecutiveFailed is the failure streak since the last accepted send.
	ConsecutiveFailed int `json:"consecutive_failed"`
	// LastSent is zero when the channel never accepted a send.
	LastSent time.Time `json:"last_sent"`
}

const (
	// healthCheckChatDelivery names the chat part of the delivery check.
	healthCheckChatDelivery = "chat_delivery"
	// healthCheckNotifyDelivery names the webhook-notifier part.
	healthCheckNotifyDelivery = "notify_delivery"
	// deliveryStreakWarn is the consecutive-failure count at which a
	// delivery check warns. Three matches the chat spine's maxSendAttempts:
	// by then a whole chunk has been dropped (or a poll has failed through
	// the same budget), which is exactly "sustained" and not a lone blip.
	deliveryStreakWarn = 3
)

// chatDeliverySnapshot reads both delivery surfaces through the deps. Nil
// deps or unwired funcs report nothing, which omits the checks entirely: a
// hive with no chat transport and no notifier configured has no delivery to
// lose.
func (s *Server) chatDeliverySnapshot() (chatStatuses []ChatDeliveryStatus, notifyStatuses []NotifyChannelStatus) {
	if s.deps == nil {
		return nil, nil
	}
	if s.deps.ChatDeliveryStatus != nil {
		chatStatuses = s.deps.ChatDeliveryStatus()
	}
	if s.deps.NotifyChannelStatus != nil {
		notifyStatuses = s.deps.NotifyChannelStatus()
	}
	return chatStatuses, notifyStatuses
}

// chatBackendCheck scores one chat backend for the deep-health check. A poll
// authorization rejection fails (a bad token or missing permissions never
// clears on its own — the dead-bot case this check exists for); send or poll
// streaks warn.
func chatBackendCheck(st ChatDeliveryStatus, now time.Time) map[string]any {
	c := map[string]any{
		"sent_total":              st.SentTotal,
		"retried_total":           st.RetriedTotal,
		"dropped_total":           st.DroppedTotal,
		"queue_dropped_total":     st.QueueDroppedTotal,
		"poll_failure_total":      st.PollFailureTotal,
		"poll_auth_failure_total": st.PollAuthFailureTotal,
	}
	status := "pass"
	switch {
	case st.PollAuthRejected:
		status = "fail"
		c["detail"] = "inbound poll authorization rejected (check bot token / channel permissions); no successful poll since"
	case st.ConsecutiveSendFailures >= deliveryStreakWarn:
		status = "warn"
		c["detail"] = fmt.Sprintf("%d consecutive chat sends dropped; messages are not being delivered", st.ConsecutiveSendFailures)
	case st.ConsecutivePollFailures >= deliveryStreakWarn:
		status = "warn"
		c["detail"] = fmt.Sprintf("%d consecutive inbound poll failures", st.ConsecutivePollFailures)
	}
	if !st.LastSendSuccess.IsZero() {
		c["last_send_success"] = st.LastSendSuccess.UTC().Format(time.RFC3339)
		c["last_send_success_age"] = now.Sub(st.LastSendSuccess).Round(time.Second).String()
	}
	if !st.LastPollSuccess.IsZero() {
		c["last_poll_success"] = st.LastPollSuccess.UTC().Format(time.RFC3339)
		c["last_poll_success_age"] = now.Sub(st.LastPollSuccess).Round(time.Second).String()
	}
	c["status"] = status
	return c
}

// notifyChannelCheck scores one notification channel for the deep-health
// check. A failure streak warns; there is no fail tier because a webhook
// outage mutes alerts but does not stop the hive itself from working.
func notifyChannelCheck(st NotifyChannelStatus, now time.Time) map[string]any {
	c := map[string]any{
		"sent_total":         st.Sent,
		"failed_total":       st.Failed,
		"rate_limited_total": st.RateLimited,
	}
	status := "pass"
	if st.ConsecutiveFailed >= deliveryStreakWarn {
		status = "warn"
		c["detail"] = fmt.Sprintf("%d consecutive failed sends; notifications are not being delivered", st.ConsecutiveFailed)
	}
	if !st.LastSent.IsZero() {
		c["last_sent"] = st.LastSent.UTC().Format(time.RFC3339)
		c["last_sent_age"] = now.Sub(st.LastSent).Round(time.Second).String()
	}
	c["status"] = status
	return c
}

// deliveryHealthSummary aggregates both surfaces into the one-line verdict
// the status payload's health summary (dashboard pill, hub alert) carries.
// The detail names every failing or warning backend/channel so the operator
// does not have to open /api/health/deep to find which one is dead.
func deliveryHealthSummary(chatStatuses []ChatDeliveryStatus, notifyStatuses []NotifyChannelStatus) (status, detail string) {
	status = "pass"
	var problems []string
	for _, st := range chatStatuses {
		switch {
		case st.PollAuthRejected:
			status = "fail"
			problems = append(problems, fmt.Sprintf("%s: poll authorization rejected (check bot token / channel permissions)", st.Backend))
		case st.ConsecutiveSendFailures >= deliveryStreakWarn:
			if status != "fail" {
				status = "warn"
			}
			problems = append(problems, fmt.Sprintf("%s: %d consecutive chat sends dropped", st.Backend, st.ConsecutiveSendFailures))
		case st.ConsecutivePollFailures >= deliveryStreakWarn:
			if status != "fail" {
				status = "warn"
			}
			problems = append(problems, fmt.Sprintf("%s: %d consecutive poll failures", st.Backend, st.ConsecutivePollFailures))
		}
	}
	for _, st := range notifyStatuses {
		if st.ConsecutiveFailed < deliveryStreakWarn {
			continue
		}
		if status != "fail" {
			status = "warn"
		}
		problems = append(problems, fmt.Sprintf("%s: %d consecutive failed notification sends", st.Channel, st.ConsecutiveFailed))
	}
	for i, p := range problems {
		detail += p
		if i < len(problems)-1 {
			detail += "; "
		}
	}
	if detail == "" {
		detail = fmt.Sprintf("%d chat backends, %d notification channels delivering", len(chatStatuses), len(notifyStatuses))
	}
	return status, detail
}
