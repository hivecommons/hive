package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Hub-signed webhook relay signature (hivecommons/hive#17911).
//
// A hosted spoke must be able to verify a delivery the hub relays to it, but
// it must never hold the GitHub App webhook secret: that one secret
// authenticates GitHub deliveries for the whole App, so any spoke holding it
// could forge deliveries to every other spoke's public /api/webhook/github.
// Instead every hosted hive gets its OWN random relay key, stored on its hub
// record (SaaSHive.WebhookRelayKey) and delivered over its per-hive
// authenticated heartbeat. The hub signs each relay with the target hive's
// key; a key held by one spoke cannot sign anything another spoke accepts.
// The key itself is held and reported by fingerprint through this package
// (webhook_relay_key.go); this file owns the signature scheme both sides
// share, so a change to a header name or the MAC input cannot be CI-green on
// one side only (hivecommons/hive#28450):
//
//	X-Hive-Relay-Timestamp:     <unix seconds at relay time>
//	X-Hive-Relay-Signature-256: sha256=<hex HMAC-SHA256(key, input)>
//
// where input is, for a relay that carries an event name (every GitHub
// relay, X-GitHub-Event):
//
//	"event:" + X-GitHub-Event + "." + timestamp + "." + X-GitHub-Delivery + "." + raw body
//
// and, for a relay with no event name (hive-mx mail), the original shape:
//
//	timestamp + "." + delivery + "." + raw body
//
// The timestamp and delivery ID are inside the MAC so the spoke can reject
// stale relays and replayed delivery IDs without trusting unsigned headers.
// The event name is inside it because the spoke dispatches on it: without
// it a captured relay re-sent under another X-GitHub-Event still verified
// and reached a handler the hub never routed it to (hivecommons/hive#29067).
// Every header the spoke dispatches or policy-gates on belongs in the MAC.
//
// The event-bound input opens with "event:", which is never the start of an
// unbound input (that starts with the decimal timestamp, and the spoke
// rejects a non-integer timestamp), so no event-bound MAC verifies as an
// unbound one under any choice of headers. An event name containing "." is
// refused, so the event an input binds is exactly the text between "event:"
// and the first ".".
//
// Fleet crossing: a hub signs the event-bound shape only for a spoke whose
// heartbeat reports webhook_relay_event_bound (pkg/hub
// signWebhookRelayHeaders), so a spoke that predates this change keeps
// receiving the unbound shape it verifies. A current spoke accepts both
// (VerifyWebhookRelaySignatureCrossing) until every hub signs bound; an
// event-bound relay whose event was changed fails both checks.
// GitHub's own headers (X-Hub-Signature-256 included) are forwarded
// unchanged next to these, so a self-hosted spoke is unaffected.
//
// Non-GitHub relays (hive-mx mail, hivecommons/hive#18395) carry their
// delivery ID in WebhookRelayDeliveryHeader instead of X-GitHub-Delivery;
// when that header is present it is the ID the signature is bound to.
const (
	// WebhookRelaySignatureHeader carries the relay MAC on every relayed
	// delivery.
	WebhookRelaySignatureHeader = "X-Hive-Relay-Signature-256"
	// WebhookRelayTimestampHeader carries the unix seconds the relay was
	// signed at; the spoke rejects one outside its skew window.
	WebhookRelayTimestampHeader = "X-Hive-Relay-Timestamp"
	// WebhookRelayDeliveryHeader carries a non-GitHub relay's delivery ID
	// (hive-mx mail) in place of X-GitHub-Delivery.
	WebhookRelayDeliveryHeader = "X-Hive-Relay-Delivery"
)

// webhookRelayEventPrefix opens the MAC input of an event-bound relay.
const webhookRelayEventPrefix = "event:"

// WebhookRelaySignature computes the relay MAC described above: the
// "sha256=<hex>" HMAC-SHA256 over key of "event:" + event + "." + timestamp
// + "." + delivery + "." + body, or of timestamp + "." + delivery + "." +
// body when event is empty (a non-GitHub relay, or a spoke that has not
// reported it verifies the bound shape). The hub signs with it (pkg/hub
// signWebhookRelayHeaders) and the spoke verifies against it (pkg/dashboard
// verifyWebhookRelaySignature), so the construction lives once instead of
// being mirrored on both sides.
func WebhookRelaySignature(key, timestamp, delivery, event string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	if event != "" {
		mac.Write([]byte(webhookRelayEventPrefix))
		mac.Write([]byte(event))
		mac.Write([]byte("."))
	}
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write([]byte(delivery))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhookRelaySignature reports whether signature is the relay MAC
// WebhookRelaySignature computes for body and event under key, compared in
// constant time. Fails closed on every mismatch: empty key, malformed
// signature, wrong MAC, an event name containing ".". Timestamp freshness
// and delivery replay are the caller's checks (the spoke's
// verifyWebhookRelay), not the MAC's.
func VerifyWebhookRelaySignature(body []byte, timestamp, delivery, event, signature, key string) bool {
	if key == "" || strings.Contains(event, ".") {
		return false
	}
	expected := WebhookRelaySignature(key, timestamp, delivery, event, body)
	return hmac.Equal([]byte(signature), []byte(expected))
}

// VerifyWebhookRelaySignatureCrossing is the spoke's check while the fleet
// crosses to the event-bound shape: signature verifies when it is the
// event-bound MAC for event, or the unbound MAC a hub that has not yet seen
// this spoke report webhook_relay_event_bound (or one that predates it)
// still signs. A relay signed bound and re-sent under another event fails
// both: the bound check sees the new event, and no bound MAC is ever an
// unbound one. Drop the unbound arm once every hub signs bound.
func VerifyWebhookRelaySignatureCrossing(body []byte, timestamp, delivery, event, signature, key string) bool {
	if VerifyWebhookRelaySignature(body, timestamp, delivery, event, signature, key) {
		return true
	}
	return event != "" && VerifyWebhookRelaySignature(body, timestamp, delivery, "", signature, key)
}
