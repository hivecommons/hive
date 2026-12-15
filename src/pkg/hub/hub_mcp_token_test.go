package hub

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHubMCPScopedToken(t *testing.T) {
	defer helperSetupTempDirs(t)()
	old := hubMarketplaceDir
	hubMarketplaceDir = t.TempDir()
	defer func() { hubMarketplaceDir = old }()
	mkUser(t, "alice")
	mkUser(t, "bob")
	for id, owner := range map[string]string{"hosted-a": "alice", "hosted-b": "alice"} {
		if err := saveSaaSHive(&SaaSHive{ID: id, Owner: owner, WebhookRelayKey: "fixture-key-" + id}); err != nil {
			t.Fatal(err)
		}
	}
	s := newHandlerHub()
	var audit bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&audit, nil))

	api := func(method, user, body, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/hub/mcp/tokens"+query, strings.NewReader(body))
		r.Header.Set("Origin", "https://hub.example.com")
		if user != "" {
			r.AddCookie(testAuthCookie(user))
		}
		w := httptest.NewRecorder()
		s.handleHubMCPTokens(w, r)
		return w
	}
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")

	if w := api(http.MethodPost, "", `{"hive":"hosted-a"}`, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous mint: %d", w.Code)
	}
	if w := api(http.MethodPost, "bob", `{"hive":"hosted-a"}`, ""); w.Code != http.StatusForbidden {
		t.Fatalf("non-owner mint: %d", w.Code)
	}
	if w := api(http.MethodPost, "alice", `{"hive":"hosted-a","days":91}`, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("91-day mint: %d", w.Code)
	}
	w := api(http.MethodPost, "alice", `{"hive":"hosted-a"}`, "")
	if w.Code != http.StatusCreated {
		t.Fatalf("owner mint: %d %s", w.Code, w.Body.String())
	}
	var minted struct {
		Token, ID string
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &minted); err != nil || !strings.HasPrefix(minted.Token, hubMCPTokenPrefix) {
		t.Fatalf("mint body: %s", w.Body.String())
	}
	if d := time.Until(minted.ExpiresAt); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Fatalf("default expiry %v", d)
	}
	secret := minted.Token[strings.Index(minted.Token, ".")+1:]
	if raw, _ := os.ReadFile(hubMCPTokenFile()); bytes.Contains(raw, []byte(secret)) {
		t.Fatal("token secret stored in the clear")
	}

	mcp := func(token, body string) *httptest.ResponseRecorder {
		audit.Reset()
		r := httptest.NewRequest(http.MethodPost, "/api/hub/mcp", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.handleHubMCP(w, r)
		return w
	}
	const callList = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_hives"}}`
	const toolsList = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	got := mcp(minted.Token, callList)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "hosted-a") || strings.Contains(got.Body.String(), "hosted-b") {
		t.Fatalf("token must see only its hive: %d %s", got.Code, got.Body.String())
	}
	if !strings.Contains(audit.String(), `"token_id":"`+minted.ID+`"`) {
		t.Fatalf("use not audited by token ID: %s", audit.String())
	}
	if body := mcp(minted.Token, toolsList).Body.String(); strings.Contains(body, "write_preview") || strings.Contains(body, "write_confirm") {
		t.Fatalf("token lists write tools: %s", body)
	}
	if mcp(minted.Token, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_preview","arguments":{}}}`).Code == http.StatusOK && strings.Contains(audit.String(), `"outcome":"ok"`) {
		t.Fatal("token reached a write tool")
	}
	if mcp(minted.Token+"x", callList).Code != http.StatusUnauthorized {
		t.Fatal("tampered token accepted")
	}
	if w := api(http.MethodGet, "alice", "", ""); !strings.Contains(w.Body.String(), minted.ID) || strings.Contains(w.Body.String(), secret) {
		t.Fatalf("list: %s", w.Body.String())
	}
	if w := api(http.MethodDelete, "bob", "", "?id="+minted.ID); w.Code != http.StatusNotFound {
		t.Fatalf("non-minter revoke: %d", w.Code)
	}
	if w := api(http.MethodDelete, "alice", "", "?id="+minted.ID); w.Code != http.StatusOK || !strings.Contains(audit.String(), `"event":"revoke"`) {
		t.Fatalf("revoke: %d %s", w.Code, audit.String())
	}
	if mcp(minted.Token, callList).Code != http.StatusUnauthorized {
		t.Fatal("revoked token accepted")
	}
}

func TestHubMCPTokenExpires(t *testing.T) {
	defer helperSetupTempDirs(t)()
	old := hubMarketplaceDir
	hubMarketplaceDir = t.TempDir()
	defer func() { hubMarketplaceDir = old }()
	var st hubMCPTokenStore
	now := time.Now()
	raw, _, ok := st.mint("alice", "hosted-a", 1, now)
	if !ok {
		t.Fatal("mint failed")
	}
	if _, ok := st.verify(raw, now.Add(time.Hour)); !ok {
		t.Fatal("live token rejected")
	}
	if _, ok := st.verify(raw, now.Add(25*time.Hour)); ok {
		t.Fatal("expired token accepted")
	}
}

func TestHubMCPTokenOwnerOnlyAndOwnershipLoss(t *testing.T) {
	defer helperSetupTempDirs(t)()
	old := hubMarketplaceDir
	hubMarketplaceDir = t.TempDir()
	defer func() { hubMarketplaceDir = old }()
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	t.Setenv("HIVE_HUB_ADMINS", "admin")
	for _, u := range []string{"alice", "admin", "rw", "granted", "expired"} {
		mkUser(t, u)
	}
	if err := saveSaaSHive(&SaaSHive{ID: "hosted-a", Owner: "alice", WebhookRelayKey: "fixture-key-a"}); err != nil {
		t.Fatal(err)
	}
	setUser := func(name string, hives, expiry map[string]string) {
		if err := saveSaaSUser(&SaaSUser{GitHubUsername: name, Hives: hives, HiveExpiry: expiry}); err != nil {
			t.Fatal(err)
		}
	}
	setUser("rw", map[string]string{"hosted-a": "read-write"}, nil)
	setUser("granted", map[string]string{"hosted-a": roleOwner, "self-x": roleOwner}, nil)
	setUser("expired", map[string]string{"hosted-a": roleOwner}, map[string]string{"hosted-a": time.Now().Add(-time.Hour).Format(time.RFC3339)})
	s := newHandlerHub()
	var audit bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&audit, nil))

	mint := func(user, hive string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/hub/mcp/tokens", strings.NewReader(`{"hive":"`+hive+`"}`))
		r.Header.Set("Origin", "https://hub.example.com")
		r.AddCookie(testAuthCookie(user))
		w := httptest.NewRecorder()
		s.handleHubMCPTokens(w, r)
		return w
	}
	for _, c := range []struct{ user, hive string }{
		{"admin", "hosted-a"},   // hub admin is not an owner
		{"rw", "hosted-a"},      // read-write is not an owner
		{"expired", "hosted-a"}, // expired owner grant
		{"granted", "self-x"},   // owner grant on a hive fleet_health would not report
	} {
		if w := mint(c.user, c.hive); w.Code != http.StatusForbidden {
			t.Fatalf("%s minting %s: %d", c.user, c.hive, w.Code)
		}
	}
	if w := mint("granted", "hosted-a"); w.Code != http.StatusCreated {
		t.Fatalf("unexpired owner grant mint: %d %s", w.Code, w.Body.String())
	}

	w := mint("alice", "hosted-a")
	var minted struct{ Token string }
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &minted) != nil {
		t.Fatalf("owner mint: %d", w.Code)
	}
	call := func() int {
		r := httptest.NewRequest(http.MethodPost, "/api/hub/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_hives"}}`))
		r.Header.Set("Authorization", "Bearer "+minted.Token)
		w := httptest.NewRecorder()
		s.handleHubMCP(w, r)
		return w.Code
	}
	if call() != http.StatusOK {
		t.Fatal("owner's token rejected")
	}
	// Ownership removed after the mint: the token must stop working.
	if err := saveSaaSHive(&SaaSHive{ID: "hosted-a", Owner: "someone-else", WebhookRelayKey: "fixture-key-a"}); err != nil {
		t.Fatal(err)
	}
	if call() != http.StatusUnauthorized {
		t.Fatal("token survived loss of ownership")
	}
}

func TestHubMCPTokenStoreFailsClosedOnCorruptFile(t *testing.T) {
	defer helperSetupTempDirs(t)()
	old := hubMarketplaceDir
	hubMarketplaceDir = t.TempDir()
	defer func() { hubMarketplaceDir = old }()
	var st hubMCPTokenStore
	now := time.Now()
	raw, _, ok := st.mint("alice", "hosted-a", 1, now)
	if !ok {
		t.Fatal("mint failed")
	}
	if err := os.WriteFile(hubMCPTokenFile(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := st.mint("alice", "hosted-a", 1, now); ok {
		t.Fatal("mint over a corrupt store would drop every live token")
	}
	if _, ok := st.verify(raw, now); ok {
		t.Fatal("verify accepted a token from a corrupt store")
	}
	if got, _ := os.ReadFile(hubMCPTokenFile()); string(got) != "{not json" {
		t.Fatal("corrupt store was overwritten")
	}
}
