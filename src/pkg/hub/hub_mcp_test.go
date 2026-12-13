package hub

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHubMCPVisibilityAndAudit(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	mkUser(t, "alice")
	mkUser(t, "bob")
	if err := saveSaaSHive(&SaaSHive{ID: "hosted-private", Owner: "bob", WebhookRelayKey: "private-fixture-key"}); err != nil {
		t.Fatal(err)
	}
	s := newHandlerHub()
	var audit bytes.Buffer
	s.logger = slog.New(slog.NewJSONHandler(&audit, nil))
	s.registry.Hives = []RegistryEntry{
		{ID: "byo-public", HiveType: SelfServiceHiveType, IsPublic: true, LastHeartbeat: time.Now().Add(-time.Minute).Format(time.RFC3339), DashboardURL: "https://spoke.example.com/?token=fixture-secret"},
		{ID: "hosted-private", HiveType: "hosted", LastHeartbeat: time.Now().Add(-10 * time.Minute).Format(time.RFC3339)},
	}
	post := func(user, body string, status int, tool, outcome string) string {
		t.Helper()
		audit.Reset()
		r := httptest.NewRequest(http.MethodPost, "/api/hub/mcp", strings.NewReader(body))
		r.Header.Set("Origin", "https://hub.example.com")
		if user != "" {
			r.AddCookie(testAuthCookie(user))
		}
		w := httptest.NewRecorder()
		s.handleHubMCP(w, r)
		if w.Code != status {
			t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
		}
		var event map[string]any
		if err := json.Unmarshal(audit.Bytes(), &event); err != nil || event["actor"] != user || event["tool"] != tool || event["outcome"] != outcome {
			t.Fatalf("want one audit record for %q %q %q; got %s", user, tool, outcome, audit.String())
		}
		return w.Body.String()
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_hives"}}`
	post("", list, http.StatusUnauthorized, "", "unauthenticated")
	catalog := post("alice", list, http.StatusOK, "tools/list", "ok")
	if !strings.Contains(catalog, `"name":"list_hives"`) || strings.Contains(catalog, "write_preview") {
		t.Fatalf("unexpected tool catalogue: %s", catalog)
	}
	for _, tc := range []struct {
		user string
		want int
	}{{"alice", 1}, {"bob", 2}} {
		body := post(tc.user, call, http.StatusOK, "list_hives", "ok")
		var resp struct {
			Result struct {
				Content []struct{ Text string }
			}
		}
		if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.Result.Content) != 1 {
			t.Fatalf("invalid response: %s", body)
		}
		var envelope struct {
			Data struct{ Hives []map[string]any }
		}
		text := resp.Result.Content[0].Text
		if err := json.Unmarshal([]byte(text), &envelope); err != nil || len(envelope.Data.Hives) != tc.want {
			t.Fatalf("%s got %s, want %d hives", tc.user, text, tc.want)
		}
		for i, hive := range envelope.Data.Hives {
			wantID := []string{"byo-public", "hosted-private"}[i]
			age, ok := hive["heartbeat_age_seconds"].(float64)
			if len(hive) != 5 || hive["id"] != wantID || hive["online"] != (i == 0) || !ok || age < float64(60+540*i) {
				t.Fatalf("unexpected row for %s: %#v", tc.user, hive)
			}
		}
		if strings.Contains(text, "token") || strings.Contains(text, "fixture") {
			t.Fatalf("credential-shaped data in answer: %s", text)
		}
	}
	post("alice", strings.Replace(call, "list_hives", "write_preview", 1), http.StatusOK, "tools/call", "invalid_params")
}
