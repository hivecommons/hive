package hub

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// postGitHubWebhook delivers body to the hub's GitHub webhook handler under
// event, with delivery as X-GitHub-Delivery ("" omits it) and sig as
// X-Hub-Signature-256.
func postGitHubWebhook(s *HubServer, event, delivery, sig string, body []byte) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/github/webhook", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	if delivery != "" {
		req.Header.Set("X-GitHub-Delivery", delivery)
	}
	req.Header.Set("X-Hub-Signature-256", sig)
	s.handleGitHubWebhook(rec, req)
	return rec
}

func pendingWebhookFor(s *HubServer, org string) bool {
	s.pendingWebhooksMu.Lock()
	defer s.pendingWebhooksMu.Unlock()
	_, ok := s.pendingWebhooks[org]
	return ok
}

func clearPendingWebhooks(s *HubServer) {
	s.pendingWebhooksMu.Lock()
	defer s.pendingWebhooksMu.Unlock()
	s.pendingWebhooks = make(map[string]*pendingWebhookEntry)
}

// TestHandleGitHubWebhookReplayDropped (#29272): a captured GitHub delivery
// replayed to the hub — same X-GitHub-Delivery, same body, same signature —
// is dropped on its second arrival, as is the same body under a rewritten
// delivery ID, event name or re-cased signature (GitHub's HMAC covers only the
// body, so none of those headers can tell a replay from a new delivery).
func TestHandleGitHubWebhookReplayDropped(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)
	s := newWebhookHub()
	body := installationPayload("created", map[string]string{"contents": "read"})
	sig := signWebhook(secret, body)

	if rec := postGitHubWebhook(s, "installation", "delivery-1", sig, body); rec.Code != http.StatusOK || !pendingWebhookFor(s, "acme") {
		t.Fatalf("first delivery: status %d pending %v, want 200 and a pending webhook", rec.Code, pendingWebhookFor(s, "acme"))
	}
	clearPendingWebhooks(s)

	upperSig := "sha256=" + strings.ToUpper(strings.TrimPrefix(sig, "sha256="))
	for _, replay := range []struct{ name, event, delivery, sig string }{
		{"identical", "installation", "delivery-1", sig},
		{"new delivery ID", "installation", "delivery-forged", sig},
		{"no delivery ID", "installation", "", sig},
		{"relabelled event", "installation_repositories", "delivery-1", sig},
		{"re-cased signature", "installation", "delivery-1", upperSig},
	} {
		rec := postGitHubWebhook(s, replay.event, replay.delivery, replay.sig, body)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "duplicate") {
			t.Errorf("%s replay: status %d body %q, want 200 duplicate", replay.name, rec.Code, rec.Body.String())
		}
		if pendingWebhookFor(s, "acme") {
			t.Fatalf("%s replay was re-dispatched", replay.name)
		}
	}
}

// TestHandleGitHubWebhookDistinctDeliveriesProcess: the replay memory only
// drops a delivery already dispatched — a different delivery processes and
// still records its installation grant, a validly signed delivery without an
// X-GitHub-Delivery header is not newly rejected, and a failed signature
// records nothing, so the genuine delivery after it still processes.
func TestHandleGitHubWebhookDistinctDeliveriesProcess(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)
	s := newWebhookHub()

	created := installationPayload("created", map[string]string{"contents": "read"})
	if rec := postGitHubWebhook(s, "installation", "delivery-1", signWebhook("wrong", created), created); rec.Code != http.StatusUnauthorized {
		t.Fatalf("badly signed delivery: status %d, want 401", rec.Code)
	}
	if n := s.webhookDeliveriesSeen.seen.Len(); n != 0 {
		t.Fatalf("an unverified delivery took %d replay slots, want 0", n)
	}
	if rec := postGitHubWebhook(s, "installation", "delivery-1", signWebhook(secret, created), created); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "duplicate") {
		t.Fatalf("genuine delivery after a forged one: status %d body %q, want processed", rec.Code, rec.Body.String())
	}

	accepted := installationPayload("new_permissions_accepted", map[string]string{"contents": "write"})
	if rec := postGitHubWebhook(s, "installation", "", signWebhook(secret, accepted), accepted); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "duplicate") {
		t.Fatalf("second delivery without a delivery ID: status %d body %q, want processed", rec.Code, rec.Body.String())
	}
	if g, ok := s.installationGrantFor(42); !ok || g.Permissions["contents"] != "write" {
		t.Fatalf("grant after the second delivery = %+v (ok=%v), want contents:write", g, ok)
	}

	// Ignored events have no effect, so they take no replay slot.
	before := s.webhookDeliveriesSeen.seen.Len()
	ignored := []byte(`{"zen":"hi"}`)
	for i := 0; i < 2; i++ {
		if rec := postGitHubWebhook(s, "ping", "ping-1", signWebhook(secret, ignored), ignored); rec.Code != http.StatusOK {
			t.Fatalf("ping %d: status %d, want 200", i, rec.Code)
		}
	}
	if n := s.webhookDeliveriesSeen.seen.Len(); n != before {
		t.Fatalf("ignored events grew the replay memory from %d to %d", before, n)
	}
}

// TestRelayWebhookReplayNotReRelayed: the relay path still forwards a new
// delivery to the spoke with a fresh relay signature, a second distinct
// delivery is relayed too, and a replay of the first is not relayed again —
// so the spoke never sees it re-signed with a fresh timestamp.
func TestRelayWebhookReplayNotReRelayed(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)
	allowLoopbackRelay(t)
	useTempSaaSHivesDir(t)
	if err := saveSaaSHive(&SaaSHive{ID: "h1", WebhookRelayKey: "relay-key-h1"}); err != nil {
		t.Fatal(err)
	}
	spokeSrv, got := captureRelaySpoke(t)
	s := newWebhookHub()
	s.registry.Hives = []RegistryEntry{{ID: "h1", Org: "acme", Repos: []string{"widgets"}, DashboardURL: spokeSrv.URL}}

	first := []byte(`{"action":"synchronize","number":7,"repository":{"name":"widgets","full_name":"acme/widgets","owner":{"login":"acme"}}}`)
	second := []byte(`{"action":"synchronize","number":8,"repository":{"name":"widgets","full_name":"acme/widgets","owner":{"login":"acme"}}}`)
	for _, d := range []struct {
		delivery string
		body     []byte
	}{{"delivery-1", first}, {"delivery-2", second}} {
		if rec := postGitHubWebhook(s, "pull_request", d.delivery, signWebhook(secret, d.body), d.body); rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", d.delivery, rec.Code)
		}
		select {
		case r := <-got:
			ts := r.header.Get(github.WebhookRelayTimestampHeader)
			if !bytes.Equal(r.body, d.body) || r.header.Get(github.WebhookRelaySignatureHeader) != github.WebhookRelaySignature("relay-key-h1", ts, d.delivery, "", d.body) {
				t.Fatalf("%s: relayed delivery does not carry a valid relay signature", d.delivery)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s was not relayed to the managing spoke", d.delivery)
		}
	}

	if rec := postGitHubWebhook(s, "pull_request", "delivery-1", signWebhook(secret, first), first); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "duplicate") {
		t.Fatalf("replay: status %d body %q, want 200 duplicate", rec.Code, rec.Body.String())
	}
	select {
	case r := <-got:
		t.Fatalf("replayed delivery was re-relayed to the spoke: %s", r.body)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestHubWebhookReplayMemoryExpires: after hubWebhookReplayTTL a delivery
// processes again, the documented redelivery-as-recovery trade-off.
func TestHubWebhookReplayMemoryExpires(t *testing.T) {
	var c hubWebhookReplayCache
	now := time.Now()
	body := []byte(`{"a":1}`)
	if !c.firstDispatch(body, now) {
		t.Fatal("first dispatch reported as seen")
	}
	if c.firstDispatch(body, now.Add(hubWebhookReplayTTL-time.Second)) {
		t.Fatal("replay inside the TTL must be dropped")
	}
	if !c.firstDispatch(body, now.Add(hubWebhookReplayTTL)) {
		t.Fatal("redelivery after the TTL must process again")
	}
}
