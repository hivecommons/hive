package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Tests for the clanker-requested webhook intake (hivecommons/hive#23935):
// which deliveries reach the worker, what the worker is told, and when the
// policy ignores a delivery. The worker itself is tested in cmd/hive.

func clankerWebhookTestServer(t *testing.T, clankerOn bool, hook func(repo string, number int, event, sender string) bool) *Server {
	t.Helper()
	on := clankerOn
	cfg := &config.Config{}
	cfg.Project.IssueFilter.ReporterTrust.ClankerRequested = &on
	return &Server{deps: &Dependencies{Config: cfg, ClankerPREvent: hook}}
}

const clankerOpenedPayload = `{
  "action": "opened",
  "number": 42,
  "repository": {"full_name": "example-org/example-repo"},
  "sender": {"login": "stranger", "type": "User"},
  "pull_request": {
    "number": 42,
    "user": {"id": 4242, "login": "stranger", "type": "User"},
    "author_association": "NONE",
    "draft": false
  }
}`

func TestObserveClankerRequestedEvent_SchedulesOpened(t *testing.T) {
	var gotRepo, gotEvent, gotSender string
	var gotNumber int
	s := clankerWebhookTestServer(t, true, func(repo string, number int, event, sender string) bool {
		gotRepo, gotNumber, gotEvent, gotSender = repo, number, event, sender
		return true
	})
	if out := s.observeClankerRequestedEvent("pull_request", []byte(clankerOpenedPayload)); out != "scheduled" {
		t.Fatalf("outcome = %q, want scheduled", out)
	}
	if gotRepo != "example-org/example-repo" || gotNumber != 42 || gotEvent != "opened" || gotSender != "stranger" {
		t.Fatalf("worker told %s#%d event=%q sender=%q", gotRepo, gotNumber, gotEvent, gotSender)
	}
}

func TestObserveClankerRequestedEvent_ReopenCarriesSender(t *testing.T) {
	var gotEvent, gotSender string
	s := clankerWebhookTestServer(t, true, func(_ string, _ int, event, sender string) bool {
		gotEvent, gotSender = event, sender
		return true
	})
	body := []byte(`{"action":"reopened","number":7,"repository":{"full_name":"o/r"},
		"sender":{"login":"maintainer","type":"User"},"pull_request":{"number":7,"user":{"id":9,"login":"stranger","type":"User"}}}`)
	if out := s.observeClankerRequestedEvent("pull_request", body); out != "scheduled" {
		t.Fatalf("outcome = %q, want scheduled", out)
	}
	if gotEvent != "reopened" || gotSender != "maintainer" {
		t.Fatalf("event=%q sender=%q, want reopened/maintainer", gotEvent, gotSender)
	}
}

func TestObserveClankerRequestedEvent_IgnoresOtherActionsAndEvents(t *testing.T) {
	called := false
	s := clankerWebhookTestServer(t, true, func(string, int, string, string) bool { called = true; return true })
	// A synchronize action is not a new or reopened PR.
	body := []byte(`{"action":"synchronize","number":42,"repository":{"full_name":"o/r"},"pull_request":{"number":42,"user":{"login":"stranger"}}}`)
	if out := s.observeClankerRequestedEvent("pull_request", body); out != "" {
		t.Fatalf("synchronize outcome = %q, want ignored", out)
	}
	// A non-pull_request delivery is never this consumer's.
	if out := s.observeClankerRequestedEvent("issues", []byte(clankerOpenedPayload)); out != "" {
		t.Fatalf("issues outcome = %q, want ignored", out)
	}
	if called {
		t.Fatal("worker was called for an ignored delivery")
	}
}

func TestObserveClankerRequestedEvent_IgnoresPolicyOffRepository(t *testing.T) {
	called := false
	s := clankerWebhookTestServer(t, false, func(string, int, string, string) bool { called = true; return true })
	if out := s.observeClankerRequestedEvent("pull_request", []byte(clankerOpenedPayload)); out != "" {
		t.Fatalf("outcome = %q, want ignored", out)
	}
	if called {
		t.Fatal("worker was called for a repository where the policy is off")
	}
}

func TestObserveClankerRequestedEvent_ReportsDroppedQueue(t *testing.T) {
	s := clankerWebhookTestServer(t, true, func(string, int, string, string) bool { return false })
	if out := s.observeClankerRequestedEvent("pull_request", []byte(clankerOpenedPayload)); out != "dropped" {
		t.Fatalf("outcome = %q, want dropped", out)
	}
}
