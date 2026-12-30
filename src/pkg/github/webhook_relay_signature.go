package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
//	X-Hive-Relay-Signature-256: sha256=<hex HMAC-SHA256(key, timestamp + "." + X-GitHub-Delivery + "." + raw body)>
//
// The timestamp and delivery ID are inside the MAC so the spoke can reject
// stale relays and replayed delivery IDs without trusting unsigned headers.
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

// WebhookRelaySignature computes the relay MAC described above: the
// "sha256=<hex>" HMAC-SHA256 over key of timestamp + "." + delivery + "." +
// body. The hub signs with it (pkg/hub signWebhookRelayHeaders) and the
// spoke verifies against it (pkg/dashboard verifyWebhookRelaySignature), so
// the construction lives once instead of being mirrored on both sides.
func WebhookRelaySignature(key, timestamp, delivery string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write([]byte(delivery))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhookRelaySignature reports whether signature is the relay MAC
// WebhookRelaySignature computes for body under key, compared in constant
// time. Fails closed on every mismatch: empty key, malformed signature, wrong
// MAC. Timestamp freshness and delivery replay are the caller's checks (the
// spoke's verifyWebhookRelay), not the MAC's.
func VerifyWebhookRelaySignature(body []byte, timestamp, delivery, signature, key string) bool {
	if key == "" {
		return false
	}
	expected := WebhookRelaySignature(key, timestamp, delivery, body)
	return hmac.Equal([]byte(signature), []byte(expected))
}
