package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Red team, surface S06 (webhook and relay authentication): a captured
// hive-mx mail relay re-posted to the GitHub webhook endpoint.
//
// The hub signs every mail delivery with the UNBOUND relay MAC (no event
// name: mail is not dispatched on X-GitHub-Event, pkg/hub relayMailOnce),
// and while the fleet crosses to the event-bound shape the spoke's GitHub
// webhook receiver still accepts that unbound shape
// (github.VerifyWebhookRelaySignatureCrossing). So for such a re-dispatch
// the X-GitHub-Event is the re-sender's choice, not the hub's — the event
// binding of hivecommons/hive#29067 covers only relays the hub signed for
// an event.
//
// What keeps the spoke safe today is isolation by payload shape, in two
// layers: a mail delivery (pkg/mailin/wire Delivery) does not decode as a
// GitHub event payload at all — its id is a string where the GitHub payload
// decoder reads a number, so GHClient.HandleWebhookEvent refuses the
// delivery (400 invalid webhook payload) before any dispatch — and the
// paths that read the body with their own narrower reader (the installation
// allowlist, the projects v2 work source) find nothing in it they act on:
// a mail delivery names no repository, no installation and no projects v2
// item. This test pins that end-to-end property: whatever event name the
// re-dispatch carries, no GitHub handler effect — no PR-cache invalidation,
// no claimed issue, no projects patch, no tracker refresh — may result. It
// must keep holding if the relay check is later tightened to refuse unbound
// MACs on this endpoint (the crossing's documented end state: a 401 is an
// equally valid no-effect outcome here), and it fails the moment a
// wire.Delivery field starts colliding with a GitHub payload path a handler
// reads — a delivery that decoded and named a managed repository would
// answer with handler effects, not a refusal.
func TestCapturedMailRelayRedispatchedAsGitHubWebhookHasNoEffect(t *testing.T) {
	const key = "relay-key-mail-cross"
	withWebhookRelayKey(t, key)
	s := newGitHubWebhookTestServer(t)

	// One hive-mx files delivery exactly as the hub relays it to
	// /api/inbox/email: unbound MAC, delivery id in X-Hive-Relay-Delivery,
	// no X-GitHub-Event and no X-Hub-Signature-256.
	body := []byte(`{"id":"0123456789abcdef0123456789abcdef","kind":"files",` +
		`"recipient":"hive@example.com","files":{"notes":"text the sender wrote"}}`)
	now := strconv.FormatInt(time.Now().Unix(), 10)

	// One forged event name per fresh captured relay: a second re-dispatch
	// of the same captured relay is a replay (pinned end-to-end below), so
	// each dispatch path gets its own delivery.
	post := func(event, delivery string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, githubWebhookPath, bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set(github.WebhookRelayTimestampHeader, now)
		req.Header.Set(github.WebhookRelaySignatureHeader, signWebhookRelayForTest(key, now, delivery, body))
		req.Header.Set(github.WebhookRelayDeliveryHeader, delivery)
		rec := httptest.NewRecorder()
		s.handleGitHubWebhook(rec, req)
		return rec
	}

	for _, event := range []string{"pull_request", "issue_comment", "push", "installation", "projects_v2_item"} {
		rec := post(event, "mail-cross-"+event)
		// Effect-free, whichever layer produces it: a tightened relay check
		// refuses the delivery outright (401); the payload decode refuses it
		// as not a GitHub event payload (400 invalid webhook payload — a
		// wire.Delivery id is a string where the GitHub payload decoder
		// reads a number); or the dispatch finds nothing to act on and
		// answers ignored (projects_v2_item with no work source). The pin is
		// no handler effect, not which layer refuses.
		if rec.Code == http.StatusUnauthorized {
			continue
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: response not JSON: %d %s", event, rec.Code, rec.Body.String())
		}
		switch {
		case rec.Code == http.StatusBadRequest:
			// The only reachable 400 on this path is the payload decode
			// refusal; a 400 with any other error means something else
			// handled (or mishandled) the delivery.
			if reason, _ := resp["error"].(string); reason != "invalid webhook payload" {
				t.Fatalf("%s: re-dispatched mail relay answered 400 %q, want invalid webhook payload",
					event, reason)
			}
		default:
			if status, _ := resp["status"].(string); status != "ignored" {
				t.Fatalf("%s: re-dispatched mail relay answered %d %s, want status ignored (or a 401/400 refusal)",
					event, rec.Code, rec.Body.String())
			}
		}
		if effects := githubHandlerEffects(resp); len(effects) > 0 {
			t.Fatalf("%s: re-dispatched mail relay had handler effects %v", event, effects)
		}
	}

	// The same captured relay again, under any event name, is a replay: one
	// capture buys at most one dispatch at this endpoint, exactly as at the
	// mail endpoints (the replay memory is shared, keyed on the bare
	// delivery id).
	if rec := post("pull_request", "mail-cross-pull_request"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("second re-dispatch of the same captured relay: status = %d, want 401 (%s)",
			rec.Code, rec.Body.String())
	}
}

// githubHandlerEffects lists the response keys handleGitHubWebhook sets only
// when a delivery actually reached a handler: a cache invalidation, a
// claimed issue, a review dispatch, a projects patch, a targeted tracker
// refresh, a sentinel handoff, a wake, a PR-gate move or a queue nudge.
func githubHandlerEffects(resp map[string]any) []string {
	var effects []string
	for _, k := range []string{"claimed_issues", "review_dispatch", "tracker_refresh",
		"sentinel", "wake", "pr_gate", "clanker_requested", "contributor_waiting",
		"outcome_counted", "queue_label_nudge", "train_admission", "ci_failure"} {
		if _, ok := resp[k]; ok {
			effects = append(effects, k)
		}
	}
	if v, ok := resp["invalidated"].([]any); ok && len(v) > 0 {
		effects = append(effects, "invalidated")
	}
	if patch, ok := resp["projects_patch"].(map[string]any); ok {
		if applied, _ := patch["applied"].(bool); applied {
			effects = append(effects, "projects_patch.applied")
		}
	}
	return effects
}
