package dashboard

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func TestForgejoTaskTokenRepositoryIsolation(t *testing.T) {
	s, in := keyListServer(t, false)
	s.deps.Config.Project.Forge = config.ForgeForgejo
	s.deps.Config.Forgejo.URL = "https://forge.example"
	s.deps.Config.Forgejo.Login = "hive-bot"
	in.ContributorLogin = "relay-bot"
	in.ContributorAudiences = map[string]string{"org/one": "one-audience", "org/two": "two-audience"}
	s.deps.ForgejoContributorCheck = func(_ context.Context, in ForgejoContributorCredentialCheck) error {
		return nil
	}
	h := &ContributeWSHub{server: s}
	for _, tc := range []struct{ repo, audience, tier string }{
		{"org/one", "one-audience", "contributor"},
		{"org/two", "two-audience", "trusted"},
		{"org/one", "one-audience", "merger"},
	} {
		tok, err := h.mintTaskToken("forgejo", tc.tier, tc.repo, "")
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			t.Fatal("not a JWT")
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatal(err)
		}
		var claims struct {
			Iss string `json:"iss"`
			Aud string `json:"aud"`
			Sub string `json:"sub"`
			Exp int64  `json:"exp"`
		}
		if err := json.Unmarshal(payload, &claims); err != nil {
			t.Fatal(err)
		}
		if claims.Iss != testKeyListIssuer || claims.Aud != tc.audience || claims.Sub != "hive:relay-contributor" || claims.Exp <= time.Now().Unix() || claims.Exp > time.Now().Add(time.Hour+time.Second).Unix() {
			t.Fatalf("unexpected claims: %+v", claims)
		}
		keyPEM, err := os.ReadFile(in.KeyFile)
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(keyPEM)
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(&key.(*rsa.PrivateKey).PublicKey, crypto.SHA256, digest[:], sig); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ forge, tier, repo string }{
		{"forgejo", "newcomer", "org/one"}, {"forgejo", "advisor", "org/one"},
		{"forgejo", "", "org/one"}, {"forgejo", "contributor", "org/missing"},
		{"forgejo", "contributor", ""}, {"gitlab", "contributor", "org/one"},
	} {
		if tok, err := h.mintTaskToken(tc.forge, tc.tier, tc.repo, ""); err == nil || tok != "" {
			t.Fatalf("unexpected credential for %+v", tc)
		}
	}
	for _, forge := range []string{"", "github"} {
		if tok, err := h.mintTaskToken(forge, "contributor", "org/one", ""); err == nil || !strings.Contains(err.Error(), "does not match configured forge") || tok != "" {
			t.Fatalf("forge mismatch %q: token %q, error %v", forge, tok, err)
		}
	}
	for _, login := range []string{"", "HIVE-BOT", " hive-bot "} {
		in.ContributorLogin = login
		if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
			t.Fatalf("invalid contributor login %q accepted", login)
		}
	}
	in.ContributorLogin = "relay-bot"
	s.deps.Config.Forgejo.Login = ""
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("missing hive login accepted")
	}
	s.deps.Config.Forgejo.Login = "hive-bot"
	for _, u := range []string{"https://forge.example/path", "https://forge.example?x=1", "https://forge.example#fragment", "https://forge.example:443"} {
		s.deps.Config.Forgejo.URL = u
		if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
			t.Fatalf("invalid forge URL %q accepted", u)
		}
	}
	s.deps.Config.Forgejo.URL = "https://forge.example"
	for _, u := range []string{"https://forge.example/path", "https://forge.example?x=1", "https://forge.example#fragment", "https://forge.example:443"} {
		s.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: "org/one", ForgeURL: u}}
		if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
			t.Fatalf("invalid repo URL %q accepted", u)
		}
	}
	s.deps.Config.Project.RepoPolicies = nil
	s.deps.Config.Forgejo.URL = "http://forge.example"
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("HTTP forge accepted")
	}
	s.deps.Config.Forgejo.URL = "https://forge.example"
	s.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: "org/one", ForgeURL: "http://forge.example"}}
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("HTTP repo override accepted")
	}
	s.deps.Config.Project.RepoPolicies[0].ForgeURL = "https://other.example"
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("foreign repo host accepted")
	}
	s.deps.Config.Project.RepoPolicies = nil
	keyFile := in.KeyFile
	in.KeyFile = "/nonexistent/forgejo-test-key.pem"
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("missing signing key accepted")
	}
	in.KeyFile = keyFile
	in.ContributorAudiences["org/two"] = "one-audience"
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", ""); err == nil || tok != "" {
		t.Fatal("shared audience accepted")
	}
}

// TestForgejoTaskTokenPerContributorIdentity covers #20827: a mapped
// contributor's token is minted for that identity's audience and checked
// against its own login; an unmapped contributor keeps the shared identity.
func TestForgejoTaskTokenPerContributorIdentity(t *testing.T) {
	s, in := keyListServer(t, false)
	s.deps.Config.Project.Forge = config.ForgeForgejo
	s.deps.Config.Forgejo.URL = "https://forge.example"
	s.deps.Config.Forgejo.Login = "hive-bot"
	in.ContributorLogin = "relay-bot"
	in.ContributorAudiences = map[string]string{"org/one": "shared-audience"}
	in.ContributorIdentities = map[string]config.ForgejoContributorIdentityConfig{
		"alice": {Login: "alice-forgejo", Audiences: map[string]string{"org/one": "alice-audience"}},
	}
	var checks []ForgejoContributorCredentialCheck
	s.deps.ForgejoContributorCheck = func(_ context.Context, c ForgejoContributorCredentialCheck) error {
		checks = append(checks, c)
		return nil
	}
	h := &ContributeWSHub{server: s}

	decodeAud := func(tok string) string {
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			t.Fatalf("not a JWT: %q", tok)
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			t.Fatal(err)
		}
		var claims struct {
			Aud string `json:"aud"`
		}
		if err := json.Unmarshal(payload, &claims); err != nil {
			t.Fatal(err)
		}
		return claims.Aud
	}

	tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", "alice")
	if err != nil {
		t.Fatalf("mapped contributor mint: %v", err)
	}
	if got := decodeAud(tok); got != "alice-audience" {
		t.Fatalf("mapped contributor token audience = %q", got)
	}
	if len(checks) != 1 || checks[0].ContributorLogin != "alice-forgejo" {
		t.Fatalf("identity check = %+v, want alice-forgejo", checks)
	}

	tok, err = h.mintTaskToken("forgejo", "contributor", "org/one", "bob")
	if err != nil {
		t.Fatalf("unmapped contributor mint: %v", err)
	}
	if got := decodeAud(tok); got != "shared-audience" {
		t.Fatalf("unmapped contributor token audience = %q", got)
	}
	if len(checks) != 2 || checks[1].ContributorLogin != "relay-bot" {
		t.Fatalf("shared fallback check = %+v, want relay-bot", checks)
	}

	// Attribution follows the same resolution: the relay credits a PR to the
	// per-contributor user when one is mapped, and to the shared user when not.
	if got := forgejoContributorLogin(h, "forgejo", "org/one", "alice"); got != "alice-forgejo" {
		t.Fatalf("mapped attribution login = %q", got)
	}
	if got := forgejoContributorLogin(h, "forgejo", "org/one", "bob"); got != "relay-bot" {
		t.Fatalf("shared attribution login = %q", got)
	}
	if got := forgejoContributorLogin(h, "github", "org/one", "alice"); got != "" {
		t.Fatalf("GitHub attribution login = %q, want empty", got)
	}

	// A mapped contributor without an audience for this repository is refused
	// instead of silently falling back to the shared identity.
	in.ContributorAudiences["org/two"] = "shared-two"
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/two", "alice"); err == nil || tok != "" {
		t.Fatalf("mapped contributor without a repository audience: token %q, err %v", tok, err)
	}
	delete(in.ContributorAudiences, "org/two")

	// require_contributor_identity refuses an unmapped contributor rather than
	// handing out the shared credential.
	in.RequireContributorIdentity = true
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", "bob"); err == nil || tok != "" {
		t.Fatalf("unmapped contributor with require_contributor_identity: token %q, err %v", tok, err)
	}
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", "alice"); err != nil || tok == "" {
		t.Fatalf("mapped contributor with require_contributor_identity: err %v", err)
	}

	// A repository with only per-contributor audiences is still eligible: the
	// catalog is contributor-independent, and each person's mint resolves their
	// own audience.
	delete(in.ContributorAudiences, "org/one")
	if err := forgejoTaskRepoEligible(s.deps.Config, "org/one"); err != nil {
		t.Fatalf("identity-only repository eligibility: %v", err)
	}
	if tok, err := h.mintTaskToken("forgejo", "contributor", "org/one", "alice"); err != nil || tok == "" {
		t.Fatalf("identity-only repository mint: err %v", err)
	}
}

func TestForgejoTaskRefreshUsesServerAssignment(t *testing.T) {
	c := &ContributorConnection{profile: &ContributorProfile{TrustTier: "contributor"}, currentTask: &WSTaskAssign{Repo: "org/one", Forge: "forgejo"}, tokenMintedAt: time.Now().Add(-2 * wsTokenRefreshPeriod)}
	tier, repo, forge, due := tokenRefreshTask(c, time.Now())
	if !due || tier != "contributor" || repo != "org/one" || forge != "forgejo" {
		t.Fatalf("refresh = %q %q %q %v", tier, repo, forge, due)
	}
}

func TestForgejoLeasePersistsForge(t *testing.T) {
	hub, _ := covK2Hub(t)
	if err := hub.recordLeaseForKeyStage("clanker-forge", "forge-task", "org/one", 42, "", "contributor", "", 17, time.Now(), "forgejo"); err != nil {
		t.Fatal(err)
	}
	restored := restartedHub(t).lookupLease("clanker-forge", "forge-task", "org/one", 42, 17, time.Now())
	if restored == nil || restored.forge != "forgejo" {
		t.Fatalf("restored lease = %+v", restored)
	}
}

func TestTaskCredentialDeliveryFencesTaskAndGeneration(t *testing.T) {
	server, client := wsPair(t)
	h := &ContributeWSHub{logger: slog.Default()}
	c := &ContributorConnection{
		ws: server, profile: &ContributorProfile{TrustTier: "contributor"},
		currentTask:    &WSTaskAssign{TaskID: "new-task", Repo: "org/two", Forge: "forgejo"},
		currentTaskGen: 2,
	}
	// Reject both a heartbeat's old task and a resumed lease's old generation.
	oldTask := taskCredentialFence{taskID: "old-task", generation: 1, repo: "org/one", forge: "forgejo"}
	oldGeneration := taskCredentialFence{taskID: "new-task", generation: 1, repo: "org/two", forge: "forgejo"}
	for _, f := range []taskCredentialFence{oldTask, oldGeneration} {
		if err := h.sendTokenRefresh(c, "old-secret", f); err == nil {
			t.Fatal("stale credential delivered")
		}
		if !c.tokenMintedAt.IsZero() {
			t.Fatal("stale delivery rearmed refresh")
		}
	}
	current := taskCredentialFence{taskID: "new-task", generation: 2, repo: "org/two", forge: "forgejo"}
	if err := h.sendTokenRefresh(c, "new-secret", current); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, data, err := client.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	var msg WSMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Type != "token_refresh" || msg.GitHubToken != "new-secret" {
		t.Fatalf("unexpected delivered frame: %q", msg.Type)
	}
}
