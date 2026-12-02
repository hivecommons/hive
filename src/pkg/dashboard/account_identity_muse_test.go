package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	museTestAccess  = "muse-test-access-SECRET"
	museTestRefresh = "muse-test-refresh-SECRET"
	museTestKey     = "muse-test-key-SECRET"
)

func museOAuthFixture(email, fullName string) map[string]any {
	return map[string]any{
		"mechanism": "oauth", "record_version": 1, "obtained_via": "login", "expires_at": 4102444800,
		"access_token": museTestAccess, "refresh_token": museTestRefresh,
		"user_email": email, "user_full_name": fullName,
	}
}

func writeMuseIdentity(t *testing.T, path string, meta map[string]any) {
	t.Helper()
	writeIdentityFile(t, path, map[string]any{"schema_version": 1, "providers": map[string]any{"meta": meta}})
}

func TestMuseAgentIdentityWriteTierAndTTL(t *testing.T) {
	s := identityFixture(t)
	s.deps.Config.Agents["muse-agent"] = config.AgentConfig{Enabled: true, Backend: "muse"}
	path := filepath.Join(accountIdentityHome(), ".config", "muse", "auth.json")
	writeMuseIdentity(t, path, museOAuthFixture("muse@example.invalid", "Muse User"))

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	oldNow := accountIdentityNow
	t.Cleanup(func() { accountIdentityNow = oldNow })
	accountIdentityNow = func() time.Time { return now }
	check := func(headers map[string]string, allowed bool, want accountIdentity) {
		t.Helper()
		rec := identityRequest(s, "/api/agents/identity", headers)
		if rec.Code != http.StatusOK {
			t.Fatalf("identity returned status %d", rec.Code)
		}
		body := rec.Body.String()
		assertNoSecrets(t, body)
		for _, secret := range []string{museTestAccess, museTestRefresh, museTestKey} {
			if strings.Contains(body, secret) {
				t.Fatal("identity response contains Muse credential material")
			}
		}
		if !allowed {
			if strings.TrimSpace(body) != "{}" {
				t.Fatalf("non-write viewer received identity: %s", body)
			}
			return
		}
		var got accountIdentityResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if _, ok := got.Providers["muse"]; ok {
			t.Fatal("Muse has no measured plan; account belongs on the agent card only")
		}
		if a := got.Agents["muse-agent"]; a.Provider != "muse" || a.Account == nil || *a.Account != want {
			t.Errorf("Muse agent identity = %s; want %+v", body, want)
		}
	}
	login := accountIdentity{Login: "muse@example.invalid"}
	for _, v := range identityViewers {
		t.Run(v.name, func(t *testing.T) { check(v.headers, v.allowed, login) })
	}
	writeMuseIdentity(t, path, map[string]any{"api_key": museTestKey})
	writeViewer := map[string]string{"X-Hive-Role": config.RoleReadWrite}
	now = now.Add(accountIdentityTTL - time.Second)
	check(writeViewer, true, login)
	now = now.Add(time.Second)
	check(writeViewer, true, accountIdentity{Method: accountMethodAPIKey})
}

func TestMuseAccountIdentityConservativeFallbacks(t *testing.T) {
	identityFixture(t)
	configHome := t.TempDir()
	env := map[string]string{"XDG_CONFIG_HOME": configHome}
	accountIdentityGetenv = func(name string) string { return env[name] }
	path := filepath.Join(configHome, "muse", "auth.json")
	writeMuseIdentity(t, filepath.Join(accountIdentityHome(), ".config", "muse", "auth.json"), museOAuthFixture("ignored@example.invalid", ""))
	if got := museAccountIdentity(); !got.empty() {
		t.Errorf("missing XDG record: got %+v", got)
	}
	for _, tc := range []struct {
		name string
		meta map[string]any
		want accountIdentity
	}{
		{"display name", museOAuthFixture("", "Muse User"), accountIdentity{Login: "Muse User"}},
		{"OAuth without display fields", museOAuthFixture("", ""), accountIdentity{}},
		{"empty key", map[string]any{"api_key": ""}, accountIdentity{}},
		{"malformed key field", map[string]any{"api_key": []string{museTestKey}}, accountIdentity{}},
		{"unknown mechanism", map[string]any{"mechanism": "future", "api_key": museTestKey}, accountIdentity{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeMuseIdentity(t, path, tc.meta)
			if got := museAccountIdentity(); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
	writeMuseIdentity(t, path, museOAuthFixture("muse@example.invalid", "Muse User"))
	env["META_API_KEY"] = museTestKey
	if got := museAccountIdentity(); got != (accountIdentity{Method: accountMethodAPIKey}) {
		t.Errorf("env key did not override stored login: %+v", got)
	}
	delete(env, "META_API_KEY")
	if err := os.WriteFile(path, []byte(`{"schema_version":1,`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := museAccountIdentity(); !got.empty() {
		t.Errorf("malformed JSON: got %+v", got)
	}
}
