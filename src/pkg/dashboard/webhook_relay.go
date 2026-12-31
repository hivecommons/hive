package dashboard

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Hub relay signature on relayed GitHub webhooks (hivecommons/hive#17911).
//
// A hosted spoke never holds the GitHub App webhook secret, so the hub signs
// each delivery it relays with this hive's own relay key (delivered over the
// heartbeat; github.WebhookRelayKey). The signature scheme — header names and
// MAC construction — is owned by pkg/github (webhook_relay_signature.go) and
// shared with the hub's signer, so neither side can drift from the other:
//
//	X-Hive-Relay-Timestamp:     <unix seconds at relay time>
//	X-Hive-Relay-Signature-256: sha256=<hex HMAC-SHA256(key, "event:" + X-GitHub-Event + "." + timestamp + "." + X-GitHub-Delivery + "." + raw body)>
//
// The event name is inside the MAC because handleGitHubWebhook dispatches
// on it (hivecommons/hive#29067). While the fleet crosses, a hub that has
// not seen this spoke report webhook_relay_event_bound (or predates it)
// still signs the unbound timestamp + "." + delivery + "." + body shape,
// which is also what a non-GitHub relay (no event name) signs; the spoke
// accepts either (github.VerifyWebhookRelaySignatureCrossing).
//
// After the MAC verifies, a timestamp more than webhookRelayMaxSkew from now
// is rejected as stale, and a delivery ID already accepted inside the replay
// window is rejected as replayed.
//
// Non-GitHub relays (hive-mx mail, hivecommons/hive#18395) carry their
// delivery ID in github.WebhookRelayDeliveryHeader instead of
// X-GitHub-Delivery; when that header is present it is the ID the signature
// is bound to and the one remembered for replay. The replay memory is shared
// between the two headers: the signature covers the bare ID either way, so
// one delivery ID must be one replay entry whichever header carries it.
const (
	webhookRelayMaxSkew = 5 * time.Minute
	// webhookRelayReplayTTL covers every timestamp still inside the skew
	// window, so a captured relay cannot be replayed while it would verify.
	webhookRelayReplayTTL = 2 * webhookRelayMaxSkew
	// webhookRelayReplayMax bounds the remembered delivery IDs; the oldest is
	// dropped when a burst exceeds it.
	webhookRelayReplayMax = 4096
)

// verifyWebhookRelaySignature is the constant-time check of the relay
// signature through the shared pkg/github construction, in the same style as
// verifyGitHubWebhookSignature. event is the X-GitHub-Event the delivery
// arrived under ("" for a non-GitHub relay).
func verifyWebhookRelaySignature(body []byte, timestamp, delivery, event, signature, key string) bool {
	return github.VerifyWebhookRelaySignatureCrossing(body, timestamp, delivery, event, signature, key)
}

// webhookRelayReplayCache remembers recently accepted relay delivery IDs.
// The zero value is ready to use.
type webhookRelayReplayCache struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// firstSeen records id at now and reports whether it was new. Expired
// entries are pruned on the way in.
func (c *webhookRelayReplayCache) firstSeen(id string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = make(map[string]time.Time)
	}
	if at, ok := c.seen[id]; ok && now.Sub(at) < webhookRelayReplayTTL {
		return false
	}
	for k, at := range c.seen {
		if now.Sub(at) >= webhookRelayReplayTTL {
			delete(c.seen, k)
		}
	}
	if len(c.seen) >= webhookRelayReplayMax {
		oldestID, oldestAt := "", now
		for k, at := range c.seen {
			if oldestID == "" || at.Before(oldestAt) {
				oldestID, oldestAt = k, at
			}
		}
		delete(c.seen, oldestID)
	}
	c.seen[id] = now
	return true
}

// verifyWebhookRelay checks a hub-relayed delivery and returns "" when it is
// accepted, otherwise the rejection reason. The delivery ID is remembered
// only once the signature and timestamp verify, so unsigned traffic cannot
// fill the replay cache.
func (s *Server) verifyWebhookRelay(h http.Header, body []byte, key string, now time.Time) string {
	ts := h.Get(github.WebhookRelayTimestampHeader)
	delivery := h.Get("X-GitHub-Delivery")
	if relayed := h.Get(github.WebhookRelayDeliveryHeader); relayed != "" {
		delivery = relayed
	}
	// The replay key is the bare delivery ID, with no per-header namespace:
	// the signature binds timestamp.ID.body whichever header carried the ID,
	// so the same signed delivery must map to ONE remembered key. Namespacing
	// by header kind let a captured signed relay verify a second time inside
	// the window by moving its ID to the other header.
	replayKey := delivery
	// The event the handler dispatches on is bound too (#29067): a relay
	// re-sent under another X-GitHub-Event fails here. The timestamp parse
	// below is part of that guarantee: an event-bound input read as an
	// unbound one needs the non-integer timestamp "event:<name>".
	event := h.Get("X-GitHub-Event")
	if !verifyWebhookRelaySignature(body, ts, delivery, event, h.Get(github.WebhookRelaySignatureHeader), key) {
		return github.WebhookReasonRelaySignatureFailed
	}
	if delivery == "" {
		return github.WebhookReasonRelayDeliveryMissing
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return github.WebhookReasonRelayStale
	}
	if skew := now.Sub(time.Unix(sec, 0)); skew > webhookRelayMaxSkew || skew < -webhookRelayMaxSkew {
		return github.WebhookReasonRelayStale
	}
	if !s.webhookRelaySeen.firstSeen(replayKey, now) {
		return github.WebhookReasonRelayReplayed
	}
	return ""
}

// verifyRelayedRequest authenticates a non-GitHub hub relay (hive-mx mail)
// with this hive's relay key: the X-Hive-Relay-Delivery header is required
// and the same signature, skew and replay rules apply. It returns "" when
// accepted, otherwise the rejection reason.
func (s *Server) verifyRelayedRequest(h http.Header, body []byte, key string, now time.Time) string {
	if key == "" || h.Get(github.WebhookRelaySignatureHeader) == "" {
		return github.WebhookReasonRelaySignatureFailed
	}
	if h.Get(github.WebhookRelayDeliveryHeader) == "" {
		return github.WebhookReasonRelayDeliveryMissing
	}
	return s.verifyWebhookRelay(h, body, key, now)
}
