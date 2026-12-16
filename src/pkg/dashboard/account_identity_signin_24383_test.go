package dashboard

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/claude"
)

// The shared .claude.json in identityFixture names account A.
const (
	signInAcctA  = "8f3c-claude-uuid"
	signInEmailA = "owner@example.com"
)

// writeSharedSignIn records a dashboard sign-in for account (and email) on
// the shared credentials, as handleClaudeAuthExchange writes it.
func writeSharedSignIn(t *testing.T, account, email string) {
	t.Helper()
	signIn := map[string]any{"accountUuid": account}
	if email != "" {
		signIn["emailAddress"] = email
	}
	writeIdentityFile(t, claudeCredPath, map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": "sk-ant-oat-SECRET", "refreshToken": "refresh-SECRET", "hiveSignInAccount": signIn}})
}

// #24383: after a sign-in with account B, an oauthAccount still naming
// account A must not be shown for the agent or the anthropic provider.
func TestClaudeIdentitySignInAccountWinsOverStaleOAuthAccount(t *testing.T) {
	s := identityFixture(t)
	writeIdentityFile(t, filepath.Join(claudeAgentHomes(s)["fixer"], ".claude.json"), map[string]any{"oauthAccount": map[string]any{
		"emailAddress": "a@example.com", "accountUuid": "acct-a"}})
	writeSharedSignIn(t, "acct-b", "b@example.com")

	got := s.accountIdentities(context.Background())
	if a := got.Agents["fixer"].Account; a == nil || a.Login != "b@example.com" || a.ID != "acct-b" {
		t.Fatalf("fixer = %+v, want account B", a)
	}
	if p := got.Providers["anthropic"]; p.Login != "b@example.com" || p.ID != "acct-b" {
		t.Fatalf("anthropic = %+v, want account B", p)
	}
}

// A sign-in record with no email (its profile read failed) still hides the
// old account's email: the account id alone is shown.
func TestClaudeIdentitySignInWithoutEmailHidesOldEmail(t *testing.T) {
	s := identityFixture(t)
	writeSharedSignIn(t, "acct-b", "")
	got := s.accountIdentities(context.Background())
	for _, a := range []accountIdentity{got.Providers["anthropic"], derefIdentity(got.Agents["fixer"].Account)} {
		if a.Login == signInEmailA || a.ID != "acct-b" {
			t.Fatalf("identity = %+v, want account B without A's email", a)
		}
	}
}

// The sign-in record naming the same account keeps Claude Code's own record.
func TestClaudeIdentitySameAccountKeepsOAuthAccount(t *testing.T) {
	s := identityFixture(t)
	writeSharedSignIn(t, signInAcctA, "")
	got := s.accountIdentities(context.Background())
	if p := got.Providers["anthropic"]; p.Login != signInEmailA || p.ID != signInAcctA {
		t.Fatalf("anthropic = %+v", p)
	}
}

// An agent on a private credential the CLI rewrote (no sign-in record, a
// different token than the shared one) keeps its own oauthAccount: the
// shared sign-in says nothing about the account that token belongs to.
func TestClaudeIdentityPrivateCredentialNotOverridden(t *testing.T) {
	s := identityFixture(t)
	home := claudeAgentHomes(s)["fixer"]
	writeIdentityFile(t, filepath.Join(home, ".claude.json"), map[string]any{"oauthAccount": map[string]any{
		"emailAddress": "a@example.com", "accountUuid": "acct-a"}})
	writeIdentityFile(t, filepath.Join(home, ".claude", ".credentials.json"), map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": "sk-ant-oat-SECRET-private"}})
	writeSharedSignIn(t, "acct-b", "b@example.com")
	got := s.accountIdentities(context.Background())
	if a := got.Agents["fixer"].Account; a == nil || a.Login != "a@example.com" {
		t.Fatalf("fixer = %+v, want its own record", a)
	}
}

func derefIdentity(a *accountIdentity) accountIdentity {
	if a == nil {
		return accountIdentity{}
	}
	return *a
}

// identitySignIn runs one dashboard sign-in through handleClaudeAuthExchange
// on the identity fixture's server, with the real credentials writer and a
// stubbed exchange and profile.
func identitySignIn(t *testing.T, s *Server, tokens *claude.OAuthTokens, prof claude.Profile) {
	t.Helper()
	origWrite, origExchange, origFetch, origTokenPath := claudeWriteCreds, claudeExchange, claudeFetchProfile, claudeTokenFilePath
	t.Cleanup(func() {
		claudeWriteCreds, claudeExchange, claudeFetchProfile, claudeTokenFilePath = origWrite, origExchange, origFetch, origTokenPath
	})
	claudeWriteCreds = claude.WriteCredentials
	claudeTokenFilePath = filepath.Join(t.TempDir(), "claude-user-token")
	claudeExchange = func(string, string, string) (*claude.OAuthTokens, error) { return tokens, nil }
	claudeFetchProfile = func(context.Context, string) (claude.Profile, error) { return prof, nil }

	s.claudeOAuthFlow.codeVerifier = "verifier"
	s.claudeOAuthFlow.expiresAt = time.Now().Add(10 * time.Minute)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/claude-auth/exchange", strings.NewReader(`{"code":"good-code"}`))
	markOwnerRequest(req)
	s.handleClaudeAuthExchange(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sign-in status = %d, body %s", rec.Code, rec.Body.String())
	}
}

func identitySignInServer(t *testing.T) *Server {
	t.Helper()
	fixture := identityFixture(t)
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	s := NewServer(0, logger)
	s.deps = fixture.deps
	s.deps.Logger = logger
	return s
}

// A sign-in with account B over credentials for account A stores B's email
// on the sign-in record, and the next identity request names B at once,
// without waiting out the identity cache's TTL.
func TestClaudeSignInOtherAccountUpdatesIdentity(t *testing.T) {
	s := identitySignInServer(t)
	writeSharedSignIn(t, signInAcctA, signInEmailA)
	if p := s.accountIdentities(context.Background()).Providers["anthropic"]; p.Login != signInEmailA {
		t.Fatalf("before sign-in anthropic = %+v", p)
	}

	identitySignIn(t, s, &claude.OAuthTokens{
		AccessToken: "at_new", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Scopes: []string{"user:inference"},
		SignInAccount: &claude.SignInAccount{AccountUUID: "acct-b", OrganizationUUID: "org-b"},
	}, claude.Profile{SubscriptionType: "max", AccountUUID: "acct-b", EmailAddress: "b@example.com", DisplayName: "Bea"})

	stored := claude.LoadTokens(claudeCredPath)
	if stored == nil || stored.SignInAccount == nil || stored.SignInAccount.AccountUUID != "acct-b" || stored.SignInAccount.EmailAddress != "b@example.com" {
		t.Fatalf("stored sign-in = %+v", stored)
	}
	got := s.accountIdentities(context.Background())
	if p := got.Providers["anthropic"]; p.Login != "b@example.com" || p.ID != "acct-b" {
		t.Fatalf("after sign-in anthropic = %+v, want account B", p)
	}
	if a := got.Agents["fixer"].Account; a == nil || a.Login != "b@example.com" {
		t.Fatalf("after sign-in fixer = %+v, want account B", a)
	}
}

// Signing in again with the same account leaves the identity unchanged.
func TestClaudeSignInSameAccountKeepsIdentity(t *testing.T) {
	s := identitySignInServer(t)
	writeSharedSignIn(t, signInAcctA, signInEmailA)
	before := s.accountIdentities(context.Background()).Providers["anthropic"]

	identitySignIn(t, s, &claude.OAuthTokens{
		AccessToken: "at_new", ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Scopes: []string{"user:inference"},
		SignInAccount: &claude.SignInAccount{AccountUUID: signInAcctA},
	}, claude.Profile{AccountUUID: signInAcctA, EmailAddress: signInEmailA})

	after := s.accountIdentities(context.Background()).Providers["anthropic"]
	if before != after || after.Login != signInEmailA || after.ID != signInAcctA {
		t.Fatalf("identity changed: before %+v, after %+v", before, after)
	}
}
