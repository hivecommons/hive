package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
)

func TestContributeForgeIssueGate(t *testing.T) {
	var body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/acme/widgets/issues/42" {
			t.Errorf("unexpected forge request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "token "+forgejoTestToken {
			t.Errorf("missing forge token")
		}
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	cfg := forgejoOnlyConfig(server.URL)
	cfg.Project.IssueFilter.RequireLabels = nil
	enabled := true
	cfg.Project.IssueFilter.ReporterTrust.Enabled = &enabled
	cfg.Project.IssueFilter.ReporterTrust.TrustedLogins = []string{"trusted"}
	cfg.Governor.Claims.NeverClaimLabels = []string{"umbrella"}
	gate := contributeIssueGate(cfg, func() *github.Client { return nil })
	for _, tc := range []struct {
		name, state, author, label string
		want                       string
		held, triage               bool
	}{
		{"open", "open", "trusted", "", "", false, false},
		{"closed", "closed", "trusted", "", github.ClaimBlockReasonIssueClosed, false, false},
		{"hold", "open", "trusted", "hold", github.ClaimBlockReasonHold, true, false},
		{"never claim", "open", "trusted", "umbrella", github.ClaimBlockReasonNeverClaimPrefix, false, false},
		{"parked", "open", "trusted", "stage/045-needs-decision", github.ClaimBlockReasonParkedPrefix, false, false},
		{"blocked", "open", "trusted", "blocked", "blocked", false, false},
		{"untrusted", "open", "stranger", "", forgeGateReporterTriage, false, true},
		{"triaged", "open", "stranger", config.DefaultUntrustedRequireLabels[0], "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels := []map[string]string{}
			if tc.label != "" {
				labels = append(labels, map[string]string{"name": tc.label})
			}
			data, err := json.Marshal(map[string]any{"number": 42, "state": tc.state, "user": map[string]string{"login": tc.author}, "labels": labels})
			if err != nil {
				t.Fatal(err)
			}
			body = string(data)
			got, err := gate(context.Background(), "acme/widgets", 42)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(got.Reason, tc.want) || (tc.want == "" && got.Reason != "") || got.Held != tc.held || got.AwaitingTriage != tc.triage {
				t.Fatalf("gate = %+v, want reason %q held=%v triage=%v", got, tc.want, tc.held, tc.triage)
			}
		})
	}
	body = `{"number":42,"state":""}`
	if _, err := gate(context.Background(), "acme/widgets", 42); err == nil {
		t.Fatal("unknown state admitted")
	}
}

func TestContributeForgeIssueGateReadFailureDoesNotFallBackToGitHub(t *testing.T) {
	forgeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer forgeServer.Close()
	githubRequests := 0
	githubServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		githubRequests++
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	defer githubServer.Close()
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	cfg := forgejoOnlyConfig(forgeServer.URL)
	gh := github.NewClientForTest(githubServer.URL, "acme", []string{"widgets"}, nil)
	if _, err := contributeIssueGate(cfg, func() *github.Client { return gh })(context.Background(), "acme/widgets", 42); err == nil {
		t.Fatal("failed forge read admitted")
	}
	if githubRequests != 0 {
		t.Fatalf("Forgejo lookup made %d GitHub requests", githubRequests)
	}
}

func TestContributeIssueGateResolvesGitHubClientPerCall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/issues/42" {
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"number":42,"state":"closed","labels":[]}`))
	}))
	defer server.Close()

	var client *github.Client
	gate := contributeIssueGate(&config.Config{}, func() *github.Client { return client })
	if _, err := gate(context.Background(), "acme/widgets", 42); !errors.Is(err, github.ErrNoGitHubClient) {
		t.Fatalf("missing GitHub client error = %v, want ErrNoGitHubClient", err)
	}
	client = github.NewClientForTest(server.URL, "acme", []string{"widgets"}, nil)
	got, err := gate(context.Background(), "acme/widgets", 42)
	if err != nil || got.Reason != github.ClaimBlockReasonIssueClosed || !got.Closed {
		t.Fatalf("gate = %+v, %v; want closed issue after client initialization", got, err)
	}
}

// TestVerifyForgejoContributorCredentialAdapter: the composition root's check
// passes the dashboard's request through to the forge check unchanged, so a
// contributor_login naming the hive is refused before any request.
func TestVerifyForgejoContributorCredentialAdapter(t *testing.T) {
	err := verifyForgejoContributorCredential(context.Background(), dashboard.ForgejoContributorCredentialCheck{
		BaseURL: "https://forge.example", Token: "jwt", Repo: "acme/widgets",
		HiveLogin: "hive-bot", ContributorLogin: "Hive-Bot", ProbeRepos: []string{"acme/other"},
	})
	if !errors.Is(err, forge.ErrForgejoContributorIsHive) {
		t.Fatalf("err = %v, want ErrForgejoContributorIsHive", err)
	}
	err = verifyForgejoContributorCredential(context.Background(), dashboard.ForgejoContributorCredentialCheck{
		BaseURL: "http://forge.example", Token: "jwt", Repo: "acme/widgets",
		HiveLogin: "hive-bot", ContributorLogin: "relay-bot", ProbeRepos: []string{"acme/other"},
	})
	if err == nil {
		t.Fatal("http forge accepted")
	}
}
