package dashboard

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hubRelayedEventsForTest is the hub's relay allowlist (pkg/hub
// handleGitHubWebhook): every event name a hub relays to a spoke.
var hubRelayedEventsForTest = []string{
	"pull_request", "pull_request_review", "pull_request_review_comment",
	"check_suite", "check_run", "workflow_run", "workflow_job", "status",
	"issue_comment", "issues", "push",
}

func eventRelayHeader(key, delivery, event string, ts time.Time, body []byte) http.Header {
	h := http.Header{}
	sec := strconv.FormatInt(ts.Unix(), 10)
	h.Set(github.WebhookRelayTimestampHeader, sec)
	h.Set(github.WebhookRelaySignatureHeader, signWebhookRelayEventForTest(key, sec, delivery, event, body))
	h.Set("X-GitHub-Delivery", delivery)
	h.Set("X-GitHub-Event", event)
	return h
}

// TestHubRelayedWebhookRelabeledEventRejected (hivecommons/hive#29067): a
// relay signed for one X-GitHub-Event and re-dispatched under another is
// rejected with relay_signature_invalid before any handler sees it.
func TestHubRelayedWebhookRelabeledEventRejected(t *testing.T) {
	const key = "relay-key-h1"
	withWebhookRelayKey(t, key)
	s := newGitHubWebhookTestServer(t)

	body := []byte(`{"number":5,"pull_request":{"number":5},"repository":{"full_name":"webhookorg/webhookrepo"}}`)
	now := strconv.FormatInt(time.Now().Unix(), 10)
	sig := signWebhookRelayEventForTest(key, now, "relabel-1", "pull_request", body)

	for _, relabeled := range []string{"issue_comment", "push", "installation", "projects_v2_item"} {
		rec := postRelayedWebhook(s, relabeled, "relabel-1", now, sig, body)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(relayErr(t, rec), github.WebhookReasonRelaySignatureFailed) {
			t.Fatalf("relabeled to %s: %d %s, want 401 %s", relabeled, rec.Code, rec.Body.String(), github.WebhookReasonRelaySignatureFailed)
		}
	}

	// The unaltered delivery still verifies (and only then is remembered).
	rec := postRelayedWebhook(s, "pull_request", "relabel-1", now, sig, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("unaltered event-bound relay: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}

// TestVerifyWebhookRelayEventBoundEveryRelayedEvent: the benign counterpart —
// an unaltered event-bound relay verifies for every event the hub relays,
// as does the unbound shape an older hub still signs during the crossing.
func TestVerifyWebhookRelayEventBoundEveryRelayedEvent(t *testing.T) {
	const key = "relay-key-h1"
	s := &Server{}
	now := time.Now()
	body := []byte(`{"repository":{"full_name":"webhookorg/webhookrepo"}}`)
	for _, event := range hubRelayedEventsForTest {
		if r := s.verifyWebhookRelay(eventRelayHeader(key, "bound-"+event, event, now, body), body, key, now); r != "" {
			t.Fatalf("event-bound %s relay rejected: %q", event, r)
		}
		legacy := relayHeader(key, "unbound-"+event, now, body, false)
		legacy.Set("X-GitHub-Delivery", "unbound-"+event)
		legacy.Set("X-GitHub-Event", event)
		if r := s.verifyWebhookRelay(legacy, body, key, now); r != "" {
			t.Fatalf("unbound %s relay from an older hub rejected: %q", event, r)
		}
	}
	// hive-mx mail carries no event name and still verifies.
	if r := s.verifyRelayedRequest(relayHeader(key, "mail-1", now, body, true), body, key, now); r != "" {
		t.Fatalf("mail relay rejected: %q", r)
	}
}

// TestRelayRejectsEventBoundReshuffle: an event-bound MAC read as an unbound
// one needs the timestamp header "event:<name>" with the real timestamp
// pushed into the delivery ID; the spoke refuses that non-integer timestamp,
// so the reshuffle cannot carry a relabeled event through the crossing arm.
func TestRelayRejectsEventBoundReshuffle(t *testing.T) {
	const key = "relay-key-h1"
	s := &Server{}
	now := time.Now()
	body := []byte(`{}`)
	ts := strconv.FormatInt(now.Unix(), 10)
	sig := signWebhookRelayEventForTest(key, ts, "d1", "push", body)

	h := http.Header{}
	h.Set(github.WebhookRelayTimestampHeader, "event:push")
	h.Set(github.WebhookRelaySignatureHeader, sig)
	h.Set("X-GitHub-Delivery", ts+".d1")
	h.Set("X-GitHub-Event", "issue_comment")
	if r := s.verifyWebhookRelay(h, body, key, now); r == "" {
		t.Fatal("reshuffled event-bound relay must be rejected")
	}
}
