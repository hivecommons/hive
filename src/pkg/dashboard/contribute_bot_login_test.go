package dashboard

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestIsBotOrTestLogin pins the bot/app/test login predicate. The tricky cases
// are the real-person logins that merely CONTAIN a bot/test token — they must
// stay allowed, while a renamed/cloned bot such as the one that reached the
// live store ("kubestellar-bot-zz1") must not.
func TestIsBotOrTestLogin(t *testing.T) {
	t.Setenv(contributorLoginAllowlistEnv, "")
	cases := map[string]bool{
		// Bot / app identities.
		"kubestellar-bot-zz1": true, // the live record: renamed/cloned bot
		"kubestellar-bot":     true,
		"renovate-bot":        true,
		"my_bot":              true,
		"dependabot[bot]":     true, // GitHub App suffix
		"github-actions[bot]": true,
		// Synthetic test/probe identities.
		"zzz-probe-xyz-1138": true,
		"seed-user":          true,
		"dummy":              true,
		"":                   true,
		// Real humans whose names merely contain a token.
		"talbot":       false,
		"attested":     false,
		"testuser123":  false,
		"newhuman42":   false,
		"abot":         false,
		"bobby-botson": false, // "botson" is not the whole segment "bot"
	}
	for login, want := range cases {
		if got := isBotOrTestLogin(login); got != want {
			t.Errorf("isBotOrTestLogin(%q) = %v, want %v", login, got, want)
		}
	}
}

// TestIsBotOrTestLoginAllowlistOverride confirms an operator can un-block a
// real login whose name trips the heuristic without a code change.
func TestIsBotOrTestLoginAllowlistOverride(t *testing.T) {
	t.Setenv(contributorLoginAllowlistEnv, "someone-else, Renovate-Bot ")
	if isBotOrTestLogin("renovate-bot") {
		t.Fatal("allowlisted login should not be treated as a bot")
	}
	if !isBotOrTestLogin("kubestellar-bot-zz1") {
		t.Fatal("non-allowlisted bot login must still be rejected")
	}
}

// TestContributeRegisterRejectsBotIdentities proves neither a bot/app identity
// nor a renamed duplicate ever becomes a newcomer contributor record.
func TestContributeRegisterRejectsBotIdentities(t *testing.T) {
	for _, username := range []string{
		"kubestellar-bot-zz1", // renamed/cloned bot — the live record
		"renovate-bot",
		"zzz-probe-xyz-1138",
	} {
		t.Run(username, func(t *testing.T) {
			setupContributeEnv(t)
			s := NewServer(0, slog.Default())
			s.registerContributeRoutes()

			body, _ := json.Marshal(map[string]string{"github_username": username})
			req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", bytes.NewBuffer(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for %q, got %d: %s", username, w.Code, w.Body.String())
			}
			if _, err := os.Stat(filepath.Join(getContributorsDir(), username+".json")); !os.IsNotExist(err) {
				t.Fatalf("bot identity %q must not create a profile file (stat err=%v)", username, err)
			}
			for _, p := range listContributorProfiles() {
				if p.GitHubUsername == username {
					t.Fatalf("bot identity %q must not appear as a contributor", username)
				}
			}
		})
	}
}

// TestContributeRegisterAcceptsLegitHuman proves the guard does not block a
// real new human from registering as a newcomer.
func TestContributeRegisterAcceptsLegitHuman(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	body := `{"github_username":"newhuman42"}`
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for a real human, got %d: %s", w.Code, w.Body.String())
	}
	p, err := loadContributorProfile("newhuman42")
	if err != nil || p == nil {
		t.Fatalf("expected a stored profile, got %v (err=%v)", p, err)
	}
	if p.TrustTier != "newcomer" {
		t.Errorf("trust tier = %q, want newcomer", p.TrustTier)
	}
}

// TestQuarantineBotContributorProfiles is the cleanup path for records that
// predate the guard. It moves a bot profile into quarantine/ (never deletes),
// leaves a real human untouched, and is idempotent.
func TestQuarantineBotContributorProfiles(t *testing.T) {
	setupContributeEnv(t)

	bot := &ContributorProfile{GitHubUsername: "kubestellar-bot-zz1", ContributorID: "c-bot", TrustTier: "newcomer"}
	human := &ContributorProfile{GitHubUsername: "realperson", ContributorID: "c-human", TrustTier: "newcomer"}
	for _, p := range []*ContributorProfile{bot, human} {
		if err := saveContributorProfile(p); err != nil {
			t.Fatalf("save %s: %v", p.GitHubUsername, err)
		}
	}

	moved, err := quarantineBotContributorProfiles()
	if err != nil {
		t.Fatalf("quarantine: %v", err)
	}
	if len(moved) != 1 || moved[0] != "kubestellar-bot-zz1" {
		t.Fatalf("moved = %v, want [kubestellar-bot-zz1]", moved)
	}

	// The quarantined profile's bytes are preserved under quarantine/.
	qpath := filepath.Join(getContributorsDir(), contributorQuarantineDir, "kubestellar-bot-zz1.json")
	if _, err := os.Stat(qpath); err != nil {
		t.Fatalf("quarantined file missing: %v", err)
	}
	// And it no longer appears in the live store, while the real human remains.
	foundHuman := false
	for _, p := range listContributorProfiles() {
		if p.GitHubUsername == "kubestellar-bot-zz1" {
			t.Fatal("quarantined bot must not be listed as a contributor")
		}
		if p.GitHubUsername == "realperson" {
			foundHuman = true
		}
	}
	if !foundHuman {
		t.Fatal("real human profile must remain in the live store")
	}

	// Idempotent: a second run moves nothing.
	moved2, err := quarantineBotContributorProfiles()
	if err != nil {
		t.Fatalf("second quarantine: %v", err)
	}
	if len(moved2) != 0 {
		t.Fatalf("second run moved = %v, want none", moved2)
	}
}
