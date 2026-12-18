package hub

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const (
	testOAuthClientID     = "Iv1.testclientid20474"
	testOAuthClientSecret = "test-secret-20474-do-not-log"
	testOAuthCode         = "testonetimecode20474"
)

// #20474: a transport-level failure of the GitHub token exchange must not
// write the client secret or the one-time code into the hub log. Before the
// fix both rode in the URL query, and *url.Error prints the whole URL.
func TestGitHubTokenExchangeTransportFailureDoesNotLogSecret(t *testing.T) {
	t.Setenv("HIVE_HUB_OAUTH_CLIENT_ID", testOAuthClientID)
	t.Setenv("HIVE_HUB_OAUTH_CLIENT_SECRET", testOAuthClientSecret)

	// A server closed before use makes client.Do fail at the transport level.
	tok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	tokURL := tok.URL
	tok.Close()
	oldTok := defaultGHTokenURL
	defaultGHTokenURL = tokURL
	defer func() { defaultGHTokenURL = oldTok }()

	var logs bytes.Buffer
	s := &HubServer{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	rec := httptest.NewRecorder()
	s.handleOAuthCallback(rec, newCallbackRequestWithState(t, testOAuthCode))

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
	out := logs.String()
	if !strings.Contains(out, "OAuth token exchange failed") {
		t.Fatalf("expected the token exchange failure to be logged, got: %s", out)
	}
	if strings.Contains(out, testOAuthClientSecret) {
		t.Error("hub log contains the OAuth client secret")
	}
	if strings.Contains(out, testOAuthCode) {
		t.Error("hub log contains the OAuth one-time code")
	}
}

// The token exchange must send the credentials as a form body, not in the URL.
func TestGitHubTokenExchangeSendsCredentialsInBody(t *testing.T) {
	t.Setenv("HIVE_HUB_OAUTH_CLIENT_ID", testOAuthClientID)
	t.Setenv("HIVE_HUB_OAUTH_CLIENT_SECRET", testOAuthClientSecret)

	var gotQuery, gotContentType, gotAccept string
	var gotForm url.Values
	tok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		gotContentType = r.Header.Get("Content-Type")
		gotAccept = r.Header.Get("Accept")
		body, _ := io.ReadAll(r.Body)
		gotForm, _ = url.ParseQuery(string(body))
		_, _ = w.Write([]byte(`{"access_token":""}`))
	}))
	defer tok.Close()
	oldTok := defaultGHTokenURL
	defaultGHTokenURL = tok.URL
	defer func() { defaultGHTokenURL = oldTok }()

	s := &HubServer{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	s.handleOAuthCallback(rec, newCallbackRequestWithState(t, testOAuthCode))

	if gotQuery != "" {
		t.Errorf("token request URL query = %q, want empty", gotQuery)
	}
	if gotContentType != "application/x-www-form-urlencoded" {
		t.Errorf("Content-Type = %q, want application/x-www-form-urlencoded", gotContentType)
	}
	if gotAccept != "application/json" {
		t.Errorf("Accept = %q, want application/json", gotAccept)
	}
	if gotForm.Get("client_id") != testOAuthClientID || gotForm.Get("client_secret") != testOAuthClientSecret || gotForm.Get("code") != testOAuthCode {
		t.Errorf("form body missing expected credentials: keys=%v", oauthFormKeys(gotForm))
	}
}

func oauthFormKeys(v url.Values) []string {
	out := make([]string, 0, len(v))
	for k := range v {
		out = append(out, k)
	}
	return out
}
