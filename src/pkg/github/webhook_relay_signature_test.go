package github

import "testing"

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
	)
	body := []byte(`{"zen":"Design for failure."}`)

	sig := WebhookRelaySignature(key, ts, delivery, body)
	if len(sig) != 7+64 || sig[:7] != "sha256=" {
		t.Fatalf("signature = %q, want sha256=<64 hex chars>", sig)
	}
	if !VerifyWebhookRelaySignature(body, ts, delivery, sig, key) {
		t.Fatal("signature must verify for the signing key")
	}

	for name, bad := range map[string]struct {
		body, timestamp, delivery, signature, key string
	}{
		"wrong key":        {string(body), ts, delivery, sig, "relay-key-h2"},
		"tampered body":    {`{"zen":"malicious."}`, ts, delivery, sig, key},
		"rebound delivery": {string(body), ts, "delivery-2", sig, key},
		"stale timestamp":  {string(body), "1798600000", delivery, sig, key},
		"empty key":        {string(body), ts, delivery, sig, ""},
		"malformed sig":    {string(body), ts, delivery, "not-a-signature", key},
	} {
		if VerifyWebhookRelaySignature([]byte(bad.body), bad.timestamp, bad.delivery, bad.signature, bad.key) {
			t.Fatalf("%s: signature must not verify", name)
		}
	}
}
