package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// TestWebhookRelaySignatureWireValues pins the relay signature wire format
// (hivecommons/hive#17911, #28450): these exact header names and the
// "sha256=<hex>" MAC shape are what every deployed hub signs with and every
// spoke verifier reads, so an accidental rename must fail here rather than
// strand the fleet's relayed webhooks.
func TestWebhookRelaySignatureWireValues(t *testing.T) {
	if got, want := WebhookRelaySignatureHeader, "X-Hive-Relay-Signature-256"; got != want {
		t.Fatalf("WebhookRelaySignatureHeader = %q, want %q", got, want)
	}
	if got, want := WebhookRelayTimestampHeader, "X-Hive-Relay-Timestamp"; got != want {
		t.Fatalf("WebhookRelayTimestampHeader = %q, want %q", got, want)
	}
	if got, want := WebhookRelayDeliveryHeader, "X-Hive-Relay-Delivery"; got != want {
		t.Fatalf("WebhookRelayDeliveryHeader = %q, want %q", got, want)
	}
}

// TestWebhookRelaySignatureRoundTrip signs a delivery the way the hub does
// and verifies it the way the spoke does — through the same shared
// construction, so the two cannot drift.
func TestWebhookRelaySignatureRoundTrip(t *testing.T) {
	const (
		key      = "relay-key-h1"
		ts       = "1798607945"
		delivery = "delivery-1"
		event    = "pull_request"
	)
	body := []byte(`{"zen":"Design for failure."}`)

	sig := WebhookRelaySignature(key, ts, delivery, event, body)
	if len(sig) != 7+64 || sig[:7] != "sha256=" {
		t.Fatalf("signature = %q, want sha256=<64 hex chars>", sig)
	}
	if !VerifyWebhookRelaySignature(body, ts, delivery, event, sig, key) {
		t.Fatal("signature must verify for the signing key")
	}

	for name, bad := range map[string]struct {
		body, timestamp, delivery, event, signature, key string
	}{
		"wrong key":        {string(body), ts, delivery, event, sig, "relay-key-h2"},
		"tampered body":    {`{"zen":"malicious."}`, ts, delivery, event, sig, key},
		"rebound delivery": {string(body), ts, "delivery-2", event, sig, key},
		"stale timestamp":  {string(body), "1798600000", delivery, event, sig, key},
		"empty key":        {string(body), ts, delivery, event, sig, ""},
		"malformed sig":    {string(body), ts, delivery, event, "not-a-signature", key},
		// hivecommons/hive#29067: the same signed body re-dispatched under
		// another X-GitHub-Event must not verify, nor with the event dropped.
		"relabeled event": {string(body), ts, delivery, "issue_comment", sig, key},
		"dropped event":   {string(body), ts, delivery, "", sig, key},
	} {
		if VerifyWebhookRelaySignature([]byte(bad.body), bad.timestamp, bad.delivery, bad.event, bad.signature, bad.key) {
			t.Fatalf("%s: signature must not verify", name)
		}
	}
}

// TestWebhookRelaySignatureUnboundShape pins the no-event (hive-mx mail and
// pre-#29067) input byte for byte: timestamp + "." + delivery + "." + body.
// Spokes and hubs that predate the event-bound shape compute exactly this,
// so a change here strands them.
func TestWebhookRelaySignatureUnboundShape(t *testing.T) {
	const key, ts, delivery = "relay-key-h1", "1798607945", "delivery-1"
	body := []byte(`{"zen":"Design for failure."}`)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(ts + "." + delivery + "."))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := WebhookRelaySignature(key, ts, delivery, "", body); got != want {
		t.Fatalf("unbound signature = %q, want %q", got, want)
	}
	if !VerifyWebhookRelaySignature(body, ts, delivery, "", want, key) {
		t.Fatal("unbound signature must verify with no event")
	}

	bound := hmac.New(sha256.New, []byte(key))
	bound.Write([]byte("event:push." + ts + "." + delivery + "."))
	bound.Write(body)
	if got, want := WebhookRelaySignature(key, ts, delivery, "push", body), "sha256="+hex.EncodeToString(bound.Sum(nil)); got != want {
		t.Fatalf("event-bound signature = %q, want %q", got, want)
	}
}

// TestWebhookRelaySignatureCrossing pins the fleet-crossing check
// (hivecommons/hive#29067): a current spoke accepts the event-bound shape
// and the unbound shape an older or not-yet-informed hub still signs, but a
// bound relay re-sent under another event, or with its event dropped, is
// refused.
func TestWebhookRelaySignatureCrossing(t *testing.T) {
	const key, ts, delivery = "relay-key-h1", "1798607945", "delivery-1"
	body := []byte(`{"zen":"Design for failure."}`)

	bound := WebhookRelaySignature(key, ts, delivery, "push", body)
	unbound := WebhookRelaySignature(key, ts, delivery, "", body)
	if bound == unbound {
		t.Fatal("bound and unbound signatures must differ")
	}
	if !VerifyWebhookRelaySignatureCrossing(body, ts, delivery, "push", bound, key) {
		t.Fatal("event-bound relay must verify")
	}
	if !VerifyWebhookRelaySignatureCrossing(body, ts, delivery, "push", unbound, key) {
		t.Fatal("unbound relay from an older hub must still verify during the crossing")
	}
	if !VerifyWebhookRelaySignatureCrossing(body, ts, delivery, "", unbound, key) {
		t.Fatal("no-event relay (hive-mx mail) must verify")
	}
	if VerifyWebhookRelaySignatureCrossing(body, ts, delivery, "issue_comment", bound, key) {
		t.Fatal("event-bound relay re-sent under another event must not verify")
	}
	if VerifyWebhookRelaySignatureCrossing(body, ts, delivery, "", bound, key) {
		t.Fatal("event-bound relay with its event dropped must not verify")
	}
	// An event name with a "." is refused, so the event a bound input binds
	// cannot be shifted into the timestamp or delivery. (Reading a bound
	// input as an unbound one needs timestamp "event:<event>", which the
	// spoke rejects as non-integer: TestRelayRejectsEventBoundReshuffle.)
	if VerifyWebhookRelaySignature(body, ts, delivery, "push.x", WebhookRelaySignature(key, ts, delivery, "push.x", body), key) {
		t.Fatal("an event name containing '.' must not verify")
	}
}
