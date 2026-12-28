package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/deliveryhealth"
	"github.com/hivecommons/hive/pkg/prosefilter"
)

const (
	httpTimeoutSeconds       = 10
	errorDedupeWindowSeconds = 60
	ntfyRateLimitFallback    = time.Minute
	ntfyRateLimitMaxFallback = time.Hour
)

type Notifier struct {
	cfg    config.NotificationsConfig
	hiveID string
	client *http.Client
	logger *slog.Logger

	mu              sync.Mutex
	lastNtfyErr     string
	lastNtfyErrTime time.Time
	ntfyErrCount    int
	ntfyRetryAt     time.Time
	ntfyBackoff     time.Duration

	// webhookLimits holds the per-provider (slack, discord) 429 cooldown,
	// keyed by provider name (hivecommons/hive#24081).
	webhookLimits map[string]*webhookLimit
}

// webhookLimit is one webhook provider's rate-limit state. A 429 starts a
// cooldown (Retry-After, else an exponential fallback) during which sends to
// that provider are dropped instead of hammering it, and the 429 warning is
// logged at most once per errorDedupeWindowSeconds: Discord answers a burst of
// alerts with a 429 per message, and a WARN per 429 surfaced as an
// unclassified_error_repeated selfreport.
type webhookLimit struct {
	retryAt    time.Time
	backoff    time.Duration
	lastWarn   time.Time
	suppressed int
}

func New(cfg config.NotificationsConfig, logger *slog.Logger) *Notifier {
	return &Notifier{
		cfg: cfg,
		client: &http.Client{
			Timeout: httpTimeoutSeconds * time.Second,
		},
		logger: logger,
	}
}

// SetHiveID configures the Hive instance ID to prefix notification titles.
func (n *Notifier) SetHiveID(id string) {
	n.hiveID = id
}

type Priority string

const (
	PriorityHigh    Priority = "high"
	PriorityDefault Priority = "default"
	PriorityLow     Priority = "low"
)

// Outcome reports what one targeted delivery did (#25214).
type Outcome string

const (
	// OutcomeSent means the channel accepted the message.
	OutcomeSent Outcome = "sent"
	// OutcomeRateLimited means the channel's own cooldown held the message
	// back, so it was neither delivered nor rejected.
	OutcomeRateLimited Outcome = "rate_limited"
	// OutcomeFailed means the message was not delivered: the channel is not
	// configured, the request failed, or the channel rejected it.
	OutcomeFailed Outcome = "failed"
)

func (n *Notifier) Send(title, message string, priority Priority) {
	// The one funnel for ntfy, Slack and Discord webhook alerts: the shared
	// outbound dash rule applies here (hivecommons/hive#19103).
	title, message = prosefilter.SanitizeTitle(title), prosefilter.Sanitize(message)
	if n.hiveID != "" {
		title = fmt.Sprintf("[%s] %s", n.hiveID, title)
	}
	// Fan-out ignores each channel's outcome: Send reports nothing and keeps
	// its fire-and-forget behaviour. A targeted caller uses SendTo.
	// A destination whose block exists and is empty (a topic or webhook
	// cleared in Settings) is not configured: nothing is sent and no failed
	// delivery is recorded for it (hivecommons/hive#27678).
	if ntfyConfigured(n.cfg) {
		go func() { _ = recordOutcome("ntfy", n.sendNtfy(title, message, priority)) }()
	}
	if slackWebhookConfigured(n.cfg) {
		go func() { _ = recordOutcome("slack", n.sendSlack(title, message)) }()
	}
	if n.cfg.Discord != nil && n.cfg.Discord.Webhook != "" {
		go func() { _ = recordOutcome("discord", n.sendDiscordWebhook(title, message)) }()
	}
}

// ntfyConfigured reports whether Send has an ntfy topic to post to.
func ntfyConfigured(cfg config.NotificationsConfig) bool {
	return cfg.Ntfy != nil && strings.TrimSpace(cfg.Ntfy.Topic) != ""
}

// slackWebhookConfigured reports whether Send has a Slack webhook to post to.
func slackWebhookConfigured(cfg config.NotificationsConfig) bool {
	return cfg.Slack != nil && strings.TrimSpace(cfg.Slack.Webhook) != ""
}

// recordOutcome counts one delivery in the process-wide delivery health
// registry, so a webhook that keeps failing shows in /metrics and the health
// check rather than only in deduplicated Warn lines (hivecommons/hive#26056).
// An unconfigured channel never reaches it. The reason is fixed text: the
// webhook URL is a secret and is never recorded.
func recordOutcome(channel string, o Outcome) Outcome {
	switch o {
	case OutcomeSent:
		deliveryhealth.RecordSend(deliveryhealth.PathNotify, channel, deliveryhealth.OutcomeSent, "")
	case OutcomeRateLimited:
		deliveryhealth.RecordSend(deliveryhealth.PathNotify, channel, deliveryhealth.OutcomeRateLimited, "")
	default:
		deliveryhealth.RecordSend(deliveryhealth.PathNotify, channel, deliveryhealth.OutcomeDropped, "send failed or rejected by the channel")
	}
	return o
}

// SendTo delivers title and message to one named channel only (#25214).
// kind is one of config.NotifyChannelNtfy, NotifyChannelSlack or
// NotifyChannelDiscord; name distinguishes several channels of one kind and
// is ignored while the hive has a single entry per kind. An unconfigured or
// unknown channel reports OutcomeFailed rather than silently doing nothing.
func (n *Notifier) SendTo(kind, name, title, message string, priority Priority) Outcome {
	// Keep the same outbound dash rule and hive prefix as Send, so a targeted
	// notice reads like a fan-out one.
	title, message = prosefilter.SanitizeTitle(title), prosefilter.Sanitize(message)
	if n.hiveID != "" {
		title = fmt.Sprintf("[%s] %s", n.hiveID, title)
	}
	switch kind {
	case config.NotifyChannelNtfy:
		if n.cfg.Ntfy == nil {
			return OutcomeFailed
		}
		return recordOutcome("ntfy", n.sendNtfy(title, message, priority))
	case config.NotifyChannelSlack:
		if n.cfg.Slack == nil {
			return OutcomeFailed
		}
		return recordOutcome("slack", n.sendSlack(title, message))
	case config.NotifyChannelDiscord:
		if n.cfg.Discord == nil || n.cfg.Discord.Webhook == "" {
			return OutcomeFailed
		}
		return recordOutcome("discord", n.sendDiscordWebhook(title, message))
	default:
		return OutcomeFailed
	}
}

func (n *Notifier) sendNtfy(title, message string, priority Priority) Outcome {
	n.mu.Lock()
	coolingDown := time.Now().Before(n.ntfyRetryAt)
	n.mu.Unlock()
	if coolingDown {
		return OutcomeRateLimited
	}

	url := fmt.Sprintf("%s/%s", n.cfg.Ntfy.Server, n.cfg.Ntfy.Topic)

	req, err := http.NewRequest("POST", url, bytes.NewBufferString(message))
	if err != nil {
		n.logNtfyError("ntfy request creation failed", err.Error())
		return OutcomeFailed
	}

	safeTitle := strings.NewReplacer("\r", "", "\n", " ").Replace(title)
	req.Header.Set("Title", safeTitle)
	req.Header.Set("Priority", string(priority))

	resp, err := n.client.Do(req)
	if err != nil {
		n.logNtfyError("ntfy send failed", err.Error())
		return OutcomeFailed
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusTooManyRequests {
		now := time.Now()
		retryAt, valid := ntfyRetryAfter(resp.Header.Get("Retry-After"), now)
		n.mu.Lock()
		if !valid {
			if n.ntfyBackoff == 0 {
				n.ntfyBackoff = ntfyRateLimitFallback
			} else {
				n.ntfyBackoff = min(n.ntfyBackoff*2, ntfyRateLimitMaxFallback)
			}
			retryAt = now.Add(n.ntfyBackoff)
		}
		// Requests already in flight may also return 429; never shorten the cooldown.
		if retryAt.After(n.ntfyRetryAt) {
			n.ntfyRetryAt = retryAt
		}
		n.mu.Unlock()
	}

	if resp.StatusCode >= 400 {
		n.logNtfyError("ntfy returned error", fmt.Sprintf("status=%d", resp.StatusCode))
		if resp.StatusCode == http.StatusTooManyRequests {
			return OutcomeRateLimited
		}
		return OutcomeFailed
	}

	n.mu.Lock()
	n.ntfyBackoff = 0
	n.mu.Unlock()
	n.logger.Debug("ntfy sent", "title", title)
	return OutcomeSent
}

// ntfyRetryAfter accepts positive delta-seconds or a future HTTP date. The
// result is capped at ntfyRateLimitMaxFallback past now: the header comes
// from the server (the public ntfy.sh by default) or anything on the path,
// and the cooldown is never shortened, so an uncapped value would mute ntfy
// until the process restarts.
func ntfyRetryAfter(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	ceiling := now.Add(ntfyRateLimitMaxFallback)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds > 0 && seconds <= int64((1<<63-1)/time.Second) {
		return minTime(now.Add(time.Duration(seconds)*time.Second), ceiling), true
	}
	if retryAt, err := http.ParseTime(value); err == nil && retryAt.After(now) {
		return minTime(retryAt, ceiling), true
	}
	return time.Time{}, false
}

// webhookRetryAfter is ntfyRetryAfter plus fractional delta-seconds, which
// Discord may send (e.g. "1.5"); the fraction is rounded up.
func webhookRetryAfter(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && !strings.ContainsAny(value, "eEnN") &&
		seconds > 0 && seconds < float64(ntfyRateLimitMaxFallback/time.Second) {
		return now.Add(time.Duration(math.Ceil(seconds)) * time.Second), true
	}
	return ntfyRetryAfter(value, now)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// logNtfyError deduplicates repeated ntfy errors within a window.
// Logs the first occurrence immediately, then a summary when the error
// class changes or the window expires. The summary is logged at INFO level
// (not WARN) because the first occurrence already warned; a WARN per window
// would itself surface as an unclassified_error_repeated selfreport.
func (n *Notifier) logNtfyError(msg, errDetail string) {
	n.mu.Lock()
	defer n.mu.Unlock()

	now := time.Now()
	windowExpired := now.Sub(n.lastNtfyErrTime) > errorDedupeWindowSeconds*time.Second

	if n.lastNtfyErr == msg && !windowExpired {
		n.ntfyErrCount++
		return
	}

	// Flush previous suppressed count
	if n.ntfyErrCount > 0 {
		n.logger.Info("ntfy errors suppressed",
			"message", n.lastNtfyErr,
			"suppressed_count", n.ntfyErrCount,
			"window_seconds", errorDedupeWindowSeconds,
		)
	}

	n.logger.Warn(msg, "error", errDetail)
	n.lastNtfyErr = msg
	n.lastNtfyErrTime = now
	n.ntfyErrCount = 0
}

type webhookRedirectTransport struct {
	base http.RoundTripper
}

func (t webhookRedirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}

	// Without a Location header, net/http returns the redirect status to the caller.
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther:
		// These redirects would turn the webhook POST into a bodyless GET.
		resp.Header.Del("Location")
	case http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		// Keep the redirect status when Location cannot be used as an HTTP URL.
		target, err := req.URL.Parse(resp.Header.Get("Location"))
		if err == nil && target.Port() != "" {
			_, err = strconv.ParseUint(target.Port(), 10, 16)
		}
		if err != nil || target.Hostname() == "" || (target.Scheme != "http" && target.Scheme != "https") ||
			!webhookRedirectStaysOnOrigin(req.URL, target) {
			resp.Header.Del("Location")
		}
	}
	return resp, nil
}

// webhookRedirectStaysOnOrigin reports whether a 307/308 target keeps the
// webhook's host and does not downgrade https to http. Following a redirect to
// another host would hand it the alert payload and, through the Referer
// header, the secret webhook URL.
func webhookRedirectStaysOnOrigin(from, to *url.URL) bool {
	if !strings.EqualFold(from.Host, to.Host) {
		return false
	}
	return from.Scheme != "https" || to.Scheme == "https"
}

func (n *Notifier) postWebhook(provider, webhookURL string, body []byte, sendErrorMessage, statusMessage string) Outcome {
	n.mu.Lock()
	limit := n.webhookLimitLocked(provider)
	if time.Now().Before(limit.retryAt) {
		limit.suppressed++
		n.mu.Unlock()
		return OutcomeRateLimited
	}
	n.mu.Unlock()

	client := *n.client
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = webhookRedirectTransport{base: transport}

	resp, err := client.Post(webhookURL, "application/json", bytes.NewReader(body))
	if resp == nil {
		// Transport errors may include the secret webhook URL, so only the
		// host is logged.
		n.logger.Warn(sendErrorMessage, "provider", provider, "webhook_host", webhookHost(webhookURL))
		return OutcomeFailed
	}
	if err == nil {
		// The client closes the body if its redirect policy returns an error.
		defer func() { _ = resp.Body.Close() }()
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		n.webhookRateLimited(provider, webhookURL, statusMessage, resp.Header.Get("Retry-After"))
		return OutcomeRateLimited
	case resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices:
		n.logger.Warn(statusMessage, "provider", provider, "status", resp.StatusCode, "webhook_host", webhookHost(webhookURL))
		return OutcomeFailed
	default:
		n.webhookDelivered(provider)
		return OutcomeSent
	}
}

// webhookLimitLocked returns provider's rate-limit state; n.mu must be held.
func (n *Notifier) webhookLimitLocked(provider string) *webhookLimit {
	if n.webhookLimits == nil {
		n.webhookLimits = make(map[string]*webhookLimit)
	}
	limit, ok := n.webhookLimits[provider]
	if !ok {
		limit = &webhookLimit{}
		n.webhookLimits[provider] = limit
	}
	return limit
}

// webhookRateLimited starts or extends provider's cooldown after a 429 and
// warns at most once per dedupe window; later 429s and the sends dropped
// during the cooldown are counted and reported in one INFO summary.
func (n *Notifier) webhookRateLimited(provider, webhookURL, statusMessage, retryAfter string) {
	now := time.Now()
	retryAt, valid := webhookRetryAfter(retryAfter, now)

	n.mu.Lock()
	limit := n.webhookLimitLocked(provider)
	if !valid {
		if limit.backoff == 0 {
			limit.backoff = ntfyRateLimitFallback
		} else {
			limit.backoff = min(limit.backoff*2, ntfyRateLimitMaxFallback)
		}
		retryAt = now.Add(limit.backoff)
	}
	// Requests already in flight may also return 429; never shorten the cooldown.
	if retryAt.After(limit.retryAt) {
		limit.retryAt = retryAt
	}
	cooldownUntil := limit.retryAt
	if now.Sub(limit.lastWarn) <= errorDedupeWindowSeconds*time.Second {
		limit.suppressed++
		n.mu.Unlock()
		return
	}
	suppressed := limit.suppressed
	limit.suppressed = 0
	limit.lastWarn = now
	n.mu.Unlock()

	if suppressed > 0 {
		n.logger.Info("webhook rate-limit drops suppressed", "provider", provider, "suppressed_count", suppressed, "webhook_host", webhookHost(webhookURL))
	}
	n.logger.Warn(statusMessage, "provider", provider, "status", http.StatusTooManyRequests,
		"webhook_host", webhookHost(webhookURL), "cooldown_until", cooldownUntil.UTC().Format(time.RFC3339))
}

// webhookDelivered resets provider's fallback backoff after a 2xx and reports
// how many alerts the last cooldown dropped or rate-limited.
func (n *Notifier) webhookDelivered(provider string) {
	n.mu.Lock()
	limit := n.webhookLimitLocked(provider)
	limit.backoff = 0
	suppressed := limit.suppressed
	limit.suppressed = 0
	n.mu.Unlock()
	if suppressed > 0 {
		n.logger.Info("webhook rate-limit drops suppressed", "provider", provider, "suppressed_count", suppressed)
	}
}

func (n *Notifier) sendSlack(title, message string) Outcome {
	if !strings.HasPrefix(n.cfg.Slack.Webhook, "http://") && !strings.HasPrefix(n.cfg.Slack.Webhook, "https://") {
		return OutcomeFailed
	}
	payload := map[string]string{
		"text": fmt.Sprintf("*%s*\n%s", title, message),
	}

	body, err := json.Marshal(payload)
	if err != nil {
		n.logger.Warn("slack payload marshal failed", "error", err)
		return OutcomeFailed
	}
	return n.postWebhook("slack", n.cfg.Slack.Webhook, body, "slack send failed", "slack send returned status")
}

// DiscordSuppressEmbeds is the Discord message flag (1<<2, SUPPRESS_EMBEDS)
// that stops link previews from unfurling under every notification that
// carries a URL. Alerts are one-liners; the preview card only adds noise.
const DiscordSuppressEmbeds = 1 << 2

func (n *Notifier) sendDiscordWebhook(title, message string) Outcome {
	if !strings.HasPrefix(n.cfg.Discord.Webhook, "http://") && !strings.HasPrefix(n.cfg.Discord.Webhook, "https://") {
		return OutcomeFailed
	}
	payload := map[string]any{
		"content":          fmt.Sprintf("**%s**\n%s", title, message),
		"allowed_mentions": map[string]any{"parse": []string{}},
		"flags":            DiscordSuppressEmbeds,
	}

	body, err := json.Marshal(payload)
	if err != nil {
		n.logger.Warn("discord payload marshal failed", "error", err)
		return OutcomeFailed
	}
	return n.postWebhook("discord", n.cfg.Discord.Webhook, body, "discord webhook send failed", "discord webhook send returned status")
}

func webhookLogAttrs(raw string, err error) []any {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return []any{
			"op", urlErr.Op,
			"error", urlErr.Err,
			"webhook_host", webhookHost(firstNonEmpty(urlErr.URL, raw)),
		}
	}
	return []any{"error", err, "webhook_host", webhookHost(raw)}
}

func webhookHost(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "[redacted]"
	}
	return parsed.Host
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
