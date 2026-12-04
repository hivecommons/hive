package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func TestForgeClaimGate(t *testing.T) {
	issue := `{"number":42,"state":"open","user":{"login":"reporter"},"labels":[],"assignees":[]}`
	pulls := `[]`
	pull := `{"number":7,"state":"open","title":"fix","body":"Fixes #42"}`
	comments := `[]`
	failPath := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == failPath {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/api/v1/repos/acme/widgets/issues/42":
			_, _ = w.Write([]byte(issue))
		case "/api/v1/repos/acme/widgets/pulls":
			_, _ = w.Write([]byte(pulls))
		case "/api/v1/repos/acme/widgets/pulls/7":
			_, _ = w.Write([]byte(pull))
		case "/api/v1/repos/acme/widgets/issues/42/comments":
			_, _ = w.Write([]byte(comments))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	cfg := forgejoOnlyConfig(server.URL)
	cfg.Forgejo.Integration = &config.ForgejoIntegrationConfig{
		ContributorLogin: "relay-bot",
		ContributorIdentities: map[string]config.ForgejoContributorIdentityConfig{
			"alice": {Login: "alice-forgejo", Audiences: map[string]string{"acme/widgets": "alice-aud"}},
		},
	}
	gate := contributeForgeClaimGate(cfg)
	check := func(fresh bool) (string, error) {
		return gate(context.Background(), "acme/widgets", 42, "worker", fresh, true)
	}
	if reason, err := check(true); err != nil || reason != "" {
		t.Fatalf("unclaimed issue = %q, %v", reason, err)
	}
	pulls = `[{"number":7,"state":"open","user":{"login":"alice"}}]`
	if reason, err := check(true); err != nil || !strings.HasPrefix(reason, github.ClaimBlockReasonOpenPRPrefix) {
		t.Fatalf("linked pull = %q, %v", reason, err)
	}
	if reason, err := check(false); err != nil || reason != "" {
		t.Fatalf("renewal blocked by own pull = %q, %v", reason, err)
	}
	failPath = "/api/v1/repos/acme/widgets/pulls/7"
	if _, err := check(true); err == nil {
		t.Fatal("failed pull read admitted claim")
	}
	failPath = ""
	pulls = `[]`
	issue = `{"number":42,"state":"open","labels":[],"assignees":[{"login":"someone"}]}`
	if reason, err := check(false); err != nil || reason == "" {
		t.Fatalf("external assignee = %q, %v", reason, err)
	}
	issue = `{"number":42,"state":"open","labels":[],"assignees":[{"login":"worker"}]}`
	if reason, err := check(false); err != nil || reason == "" {
		t.Fatalf("assignee matching GitHub holder = %q, %v", reason, err)
	}
	issue = `{"number":42,"state":"open","labels":[],"assignees":[]}`
	comments = `[{"id":1,"user":{"login":"WORKER"},"body":"/claim"}]`
	if reason, err := check(false); err != nil || reason == "" {
		t.Fatalf("commenter matching GitHub holder = %q, %v", reason, err)
	}
	comments = `[{"id":1,"user":{"login":"WORKER"},"body":"/claim"},{"id":2,"user":{"login":"worker"},"body":"/unclaim"}]`
	if reason, err := check(false); err != nil || reason != "" {
		t.Fatalf("withdrawn matching claim = %q, %v", reason, err)
	}
	// The shared contributor user's assignment or /claim is any
	// contributor's, so it cannot block the issue for the others.
	issue = `{"number":42,"state":"open","labels":[],"assignees":[{"login":"Relay-Bot"}]}`
	comments = `[{"id":1,"user":{"login":"relay-bot"},"body":"/claim"}]`
	if reason, err := check(false); err != nil || reason != "" {
		t.Fatalf("shared contributor user's claim blocked the issue: %q, %v", reason, err)
	}
	// A per-contributor identity names one person, so their assignment or
	// /claim counts (#21125).
	issue = `{"number":42,"state":"open","labels":[],"assignees":[{"login":"alice-forgejo"}]}`
	comments = `[]`
	if reason, err := check(false); err != nil || !strings.Contains(reason, "alice-forgejo") {
		t.Fatalf("mapped contributor's assignee = %q, %v; want it to count as a claim", reason, err)
	}
	issue = `{"number":42,"state":"open","labels":[],"assignees":[]}`
	comments = `[{"id":1,"user":{"login":"alice-forgejo"},"body":"/claim"}]`
	if reason, err := check(false); err != nil || !strings.Contains(reason, "alice-forgejo") {
		t.Fatalf("mapped contributor's /claim = %q, %v; want it to count as a claim", reason, err)
	}
	issue = `{"number":42,"state":"open","labels":[],"assignees":[]}`
	comments = `[{"id":1,"user":{"login":"alice"},"body":"/claim"}]`
	if reason, err := check(false); err != nil || reason == "" {
		t.Fatalf("external claim = %q, %v", reason, err)
	}
	comments = `[{"id":1,"user":{"login":"alice"},"body":"/claim"},{"id":2,"user":{"login":"alice"},"body":"/unclaim"}]`
	if reason, err := check(false); err != nil || reason != "" {
		t.Fatalf("withdrawn claim = %q, %v", reason, err)
	}
	failPath = "/api/v1/repos/acme/widgets/issues/42/comments"
	if _, err := check(false); err == nil {
		t.Fatal("failed human claim read admitted claim")
	}
}
