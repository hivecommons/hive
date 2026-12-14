package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Linux widget keys (#23679): named, hash-only, individually revocable keys
// kept apart from the macOS/iPhone widget token.

func isolateWidgetKeysFile(t *testing.T) {
	t.Helper()
	old := widgetKeysPath
	widgetKeysPath = filepath.Join(t.TempDir(), "widget-keys.json")
	t.Cleanup(func() { widgetKeysPath = old })
}

// serverWithWidgetKeys is serverWithWidgetToken with the Linux key store
// isolated too, so both stores live in temp dirs.
func serverWithWidgetKeys(t *testing.T) *Server {
	t.Helper()
	s := serverWithWidgetToken(t)
	isolateWidgetKeysFile(t)
	return s
}

func createTestWidgetKeys(t *testing.T, n int, target string) []widgetKeyCreated {
	t.Helper()
	specs := make([]widgetKeySpec, 0, n)
	for i := 0; i < n; i++ {
		specs = append(specs, widgetKeySpec{Name: "test · cost", Target: target, Widget: "cost"})
	}
	created, err := createWidgetKeys(specs, "owner", time.Now())
	if err != nil {
		t.Fatalf("createWidgetKeys: %v", err)
	}
	return created
}

func widgetGet(h http.Handler, path, token string) int {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set(widgetTokenHeader, token)
	}
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestLinuxWidgetKeysCoexistWithTheLegacyToken(t *testing.T) {
	s := serverWithWidgetKeys(t)
	h := s.Handler()
	legacy := mintWidgetTokenAsOwner(t, s)["token"].(string)
	keys := append(createTestWidgetKeys(t, 2, "kde"), createTestWidgetKeys(t, 1, "gnome")...)

	for _, path := range []string{widgetSummaryPath, widgetSkinPath, widgetCostPath, widgetGovernorPath} {
		if code := widgetGet(h, path, legacy); code != http.StatusOK {
			t.Errorf("legacy token on %s = %d, want 200", path, code)
		}
		for i, k := range keys {
			if code := widgetGet(h, path, k.Token); code != http.StatusOK {
				t.Errorf("linux key %d on %s = %d, want 200", i, path, code)
			}
		}
	}
}

func TestLinuxWidgetKeysAndLegacyTokenNeverDisconnectEachOther(t *testing.T) {
	s := serverWithWidgetKeys(t)
	h := s.Handler()
	legacy := mintWidgetTokenAsOwner(t, s)["token"].(string)
	keys := createTestWidgetKeys(t, 3, "kde")

	// Creating and revoking a Linux key leaves the legacy token working.
	more := createTestWidgetKeys(t, 1, "gnome")
	if ok, err := revokeWidgetKey(more[0].Record.ID); err != nil || !ok {
		t.Fatalf("revoke = %v, %v", ok, err)
	}
	if code := widgetGet(h, widgetSummaryPath, legacy); code != http.StatusOK {
		t.Fatalf("legacy token after Linux create+revoke = %d, want 200", code)
	}

	// Revoking one Linux key stops only that key.
	if ok, err := revokeWidgetKey(keys[0].Record.ID); err != nil || !ok {
		t.Fatalf("revoke = %v, %v", ok, err)
	}
	if code := widgetGet(h, widgetCostPath, keys[0].Token); code != http.StatusUnauthorized {
		t.Errorf("revoked key = %d, want 401", code)
	}
	for _, k := range keys[1:] {
		if code := widgetGet(h, widgetCostPath, k.Token); code != http.StatusOK {
			t.Errorf("other Linux key after a revoke = %d, want 200", code)
		}
	}

	// Replacing (re-minting) and revoking the legacy token leaves every Linux key working.
	mintWidgetTokenAsOwner(t, s)
	if _, err := revokeWidgetToken(); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys[1:] {
		if code := widgetGet(h, widgetCostPath, k.Token); code != http.StatusOK {
			t.Errorf("Linux key after the legacy token was replaced and revoked = %d, want 200", code)
		}
	}
	// The legacy store never learned about Linux keys.
	raw, _ := os.ReadFile(widgetTokenFile())
	for _, k := range keys {
		if strings.Contains(string(raw), k.Record.Hash) {
			t.Error("the legacy token file must never hold a Linux key")
		}
	}
}

func TestLinuxWidgetKeyIsAdmittedOnlyOnReadOnlyWidgetPaths(t *testing.T) {
	s := serverWithWidgetKeys(t)
	h := s.Handler()
	key := createTestWidgetKeys(t, 1, "kde")[0].Token

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/status"},
		{http.MethodGet, "/api/status/summary"},
		{http.MethodGet, "/api/widget"},
		{http.MethodGet, "/api/widget/token"},
		{http.MethodGet, "/api/widget/keys"},
		{http.MethodGet, "/api/widget/export"},
		{http.MethodDelete, "/api/widget/keys/x"},
		{http.MethodPost, "/api/pause"},
		{http.MethodPost, widgetSummaryPath},
		{http.MethodPut, widgetCostPath},
		{http.MethodDelete, widgetGovernorPath},
	} {
		for _, viaAuthorization := range []bool{false, true} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if viaAuthorization {
				req.Header.Set("Authorization", "Bearer "+key)
			} else {
				req.Header.Set(widgetTokenHeader, key)
			}
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with a Linux key (authorization=%v) = %d, want 401", tc.method, tc.path, viaAuthorization, rec.Code)
			}
		}
	}
	// In Authorization the key is refused on a widget path too.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, widgetCostPath, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("Linux key in Authorization = %d, want 401", rec.Code)
	}
	// HEAD is a read.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodHead, widgetCostPath, nil)
	req.Header.Set(widgetTokenHeader, key)
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusUnauthorized {
		t.Errorf("HEAD %s with a Linux key = 401, want it admitted", widgetCostPath)
	}
}

func TestLinuxWidgetKeyGateSetsAReadIdentity(t *testing.T) {
	isolateWidgetKeysFile(t)
	c := createTestWidgetKeys(t, 1, "gnome")[0]
	req := httptest.NewRequest(http.MethodGet, widgetCostPath, nil)
	req.Header.Set(widgetTokenHeader, c.Token)
	if !linuxWidgetKeyAuthenticates(req) {
		t.Fatal("a valid key on a widget path must authenticate")
	}
	if got := req.Header.Get("X-Hive-Role"); got != "read" {
		t.Errorf("role = %q, want read", got)
	}
	if got := req.Header.Get("X-Hive-User"); got != widgetKeyActorPrefix+c.Record.ID {
		t.Errorf("user = %q", got)
	}
	// The legacy prefix is never checked against the Linux store.
	req = httptest.NewRequest(http.MethodGet, widgetCostPath, nil)
	req.Header.Set(widgetTokenHeader, widgetTokenPrefix+strings.TrimPrefix(c.Token, widgetKeyPrefix))
	if linuxWidgetKeyAuthenticates(req) {
		t.Error("an hwt_ value must not authenticate as a Linux key")
	}
}

func TestLinuxWidgetKeyStoreHoldsOnlyHashesAtMode600(t *testing.T) {
	isolateWidgetKeysFile(t)
	created := createTestWidgetKeys(t, 3, "kde")
	raw, err := os.ReadFile(widgetKeysPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range created {
		if !strings.HasPrefix(c.Token, widgetKeyPrefix) || len(c.Token) != len(widgetKeyPrefix)+2*widgetKeyBytes {
			t.Errorf("token = %q, want %s + %d hex", c.Token, widgetKeyPrefix, 2*widgetKeyBytes)
		}
		if strings.Contains(string(raw), c.Token) || strings.Contains(string(raw), strings.TrimPrefix(c.Token, widgetKeyPrefix)) {
			t.Fatal("the key store must not contain key plaintext")
		}
		if !strings.Contains(string(raw), sha256Hex(c.Token)) {
			t.Fatal("the key store must contain each key's hash")
		}
	}
	info, err := os.Stat(widgetKeysPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("key store mode = %o, want 600", info.Mode().Perm())
	}
}

func TestLinuxWidgetKeyCapRefusesWithoutWriting(t *testing.T) {
	isolateWidgetKeysFile(t)
	createTestWidgetKeys(t, maxWidgetKeys-1, "kde")
	before, _ := os.ReadFile(widgetKeysPath)
	_, err := createWidgetKeys([]widgetKeySpec{{Name: "a", Target: "kde", Widget: "cost"}, {Name: "b", Target: "kde", Widget: "governor"}}, "owner", time.Now())
	if err != errWidgetKeyCap {
		t.Fatalf("two keys past %d = %v, want errWidgetKeyCap", maxWidgetKeys-1, err)
	}
	after, _ := os.ReadFile(widgetKeysPath)
	if string(before) != string(after) {
		t.Fatal("a refused create must leave the store unchanged")
	}
	// Exactly the cap is allowed; one more is not.
	createTestWidgetKeys(t, 1, "gnome")
	if n, _ := widgetKeyCount(); n != maxWidgetKeys {
		t.Fatalf("count = %d, want %d", n, maxWidgetKeys)
	}
	if _, err := createWidgetKeys([]widgetKeySpec{{Name: "c", Target: "kde", Widget: "cost"}}, "owner", time.Now()); err != errWidgetKeyCap {
		t.Fatalf("the 21st key = %v, want errWidgetKeyCap", err)
	}
}

func TestLinuxWidgetKeyRevokeIsIdempotentAndNeverResurrects(t *testing.T) {
	isolateWidgetKeysFile(t)
	c := createTestWidgetKeys(t, 1, "kde")[0]
	if ok, err := revokeWidgetKey(c.Record.ID); err != nil || !ok {
		t.Fatalf("first revoke = %v, %v", ok, err)
	}
	if ok, err := revokeWidgetKey(c.Record.ID); err != nil || ok {
		t.Fatalf("second revoke = %v, %v, want false, nil", ok, err)
	}
	// A late last-used write for the revoked key must not bring it back.
	touchWidgetKey(c.Record.ID, c.Record.Hash, time.Now().Add(time.Hour))
	if _, ok := validWidgetKey(c.Token, time.Now()); ok {
		t.Fatal("a revoked key must stay revoked")
	}
	if n, _ := widgetKeyCount(); n != 0 {
		t.Fatalf("count = %d, want 0", n)
	}
}

func TestLinuxWidgetKeyLastUseIsRecordedAndThrottled(t *testing.T) {
	isolateWidgetKeysFile(t)
	c := createTestWidgetKeys(t, 1, "kde")[0]
	now := time.Now()
	if _, ok := validWidgetKey(c.Token, now); !ok {
		t.Fatal("valid key refused")
	}
	recs, _ := listWidgetKeys()
	first := recs[0].LastUsedAt
	if first == "" {
		t.Fatal("lastUsedAt not recorded")
	}
	validWidgetKey(c.Token, now.Add(time.Minute))
	recs, _ = listWidgetKeys()
	if recs[0].LastUsedAt != first {
		t.Error("lastUsedAt must be throttled")
	}
	validWidgetKey(c.Token, now.Add(widgetTokenTouchInterval+time.Minute))
	recs, _ = listWidgetKeys()
	if recs[0].LastUsedAt == first {
		t.Error("lastUsedAt must advance after the throttle interval")
	}
}

func TestLinuxWidgetKeyCorruptStoreFailsClosed(t *testing.T) {
	isolateWidgetKeysFile(t)
	c := createTestWidgetKeys(t, 1, "kde")[0]
	if err := os.WriteFile(widgetKeysPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := validWidgetKey(c.Token, time.Now()); ok {
		t.Fatal("a corrupt store must refuse every key")
	}
	if _, err := createWidgetKeys([]widgetKeySpec{{Name: "x", Target: "kde", Widget: "cost"}}, "owner", time.Now()); err == nil {
		t.Fatal("a corrupt store must refuse to create keys rather than overwrite it")
	}
	if _, err := listWidgetKeys(); err == nil {
		t.Fatal("a corrupt store must not list as empty")
	}
}

func TestWidgetKeysListAndRevokeAreOwnerOnly(t *testing.T) {
	s := serverWithWidgetKeys(t)
	c := createTestWidgetKeys(t, 1, "kde")[0]
	for _, role := range []string{"", "read", "readwrite", "merger"} {
		for _, tc := range []struct {
			method string
			h      http.HandlerFunc
		}{{http.MethodGet, s.handleWidgetKeysList}, {http.MethodDelete, s.handleWidgetKeyRevoke}} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, "/api/widget/keys/"+c.Record.ID, nil)
			req.SetPathValue("id", c.Record.ID)
			if role != "" {
				req.Header.Set("X-Hive-Role", role)
			}
			tc.h(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("role %q %s = %d, want 403", role, tc.method, rec.Code)
			}
		}
	}
	if n, _ := widgetKeyCount(); n != 1 {
		t.Fatal("a non-owner revoke must not remove a key")
	}
}

func TestWidgetKeysListShowsMetadataButNoKeyValues(t *testing.T) {
	s := serverWithWidgetKeys(t)
	created := append(createTestWidgetKeys(t, 2, "kde"), createTestWidgetKeys(t, 1, "gnome")...)
	validWidgetKey(created[0].Token, time.Now())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/widget/keys", nil)
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner list = %d: %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	body := rec.Body.String()
	for _, c := range created {
		if strings.Contains(body, c.Token) || strings.Contains(body, c.Record.Hash) {
			t.Fatal("the key list must never contain a key value or hash")
		}
	}
	var resp struct {
		OK   bool `json:"ok"`
		Max  int  `json:"max"`
		Keys []struct {
			ID, Name, Target, Widget, CreatedAt, LastUsedAt string
		} `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK || resp.Max != maxWidgetKeys || len(resp.Keys) != 3 {
		t.Fatalf("list = %+v", resp)
	}
	targets := map[string]int{}
	used := 0
	for _, k := range resp.Keys {
		if k.ID == "" || k.Name == "" || k.Widget == "" || k.CreatedAt == "" {
			t.Errorf("incomplete key row %+v", k)
		}
		targets[k.Target]++
		if k.LastUsedAt != "" {
			used++
		}
	}
	if targets["kde"] != 2 || targets["gnome"] != 1 || used != 1 {
		t.Errorf("targets = %v, used = %d", targets, used)
	}

	// Revoke one through the route; only it goes.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/widget/keys/"+created[1].Record.ID, nil)
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revoked":true`) {
		t.Fatalf("owner revoke = %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), created[1].Token) {
		t.Fatal("the revoke response must not contain the key value")
	}
	recs, _ := listWidgetKeys()
	if len(recs) != 2 {
		t.Fatalf("after revoke %d keys, want 2", len(recs))
	}
	for _, r := range recs {
		if r.ID == created[1].Record.ID {
			t.Fatal("the revoked key is still listed")
		}
	}
	// Unknown ids are a no-op.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/widget/keys/wk_nope", nil)
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revoked":false`) {
		t.Fatalf("unknown revoke = %d %s", rec.Code, rec.Body.String())
	}
}
