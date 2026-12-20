package dashboard

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestUpgradePauseRelaysToHubWithSpokeProof(t *testing.T) {
	const token = "spoke-dashboard-token"
	for _, tc := range []struct {
		name, method, body, wantBody string
		hubStatus                    int
	}{
		{"pause", http.MethodPut, `{"minutes":60}`, `{"minutes":60}`, http.StatusOK},
		{"resume", http.MethodDelete, "", "", http.StatusOK},
		{"hub refusal comes back", http.MethodPut, `{"minutes":60}`, `{"minutes":60}`, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const answer = `{"status":"x","message":"from the hub"}`
			var got *http.Request
			var gotBody string
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				got, gotBody = r, string(body)
				w.WriteHeader(tc.hubStatus)
				_, _ = w.Write([]byte(answer))
			}))
			defer hub.Close()

			srv := NewServerWithAuth(0, token, slog.Default())
			srv.deps = &Dependencies{Config: &config.Config{Hub: config.HubConfig{URL: hub.URL + "/"}, HiveID: "hosted-test"}, Logger: slog.Default()}
			req := httptest.NewRequest(tc.method, "/api/upgrade-pause", strings.NewReader(tc.body))
			req.Header.Set("X-Hive-User", dashboardInternalActorUser)
			req.Header.Set("X-Hive-Role", config.RoleOwner)
			req.Header.Set(ownerRoleVerifiedHeader, "true")
			w := httptest.NewRecorder()
			srv.handleUpgradePause(w, req)

			if w.Code != tc.hubStatus || w.Body.String() != answer {
				t.Fatalf("answer = %d %s, want the hub's %d", w.Code, w.Body, tc.hubStatus)
			}
			if got == nil || got.Method != tc.method || got.URL.Path != "/api/saas/hives/hosted-test/upgrade-pause" || gotBody != tc.wantBody {
				t.Fatalf("hub saw %+v, body %q", got, gotBody)
			}
			if got.Header.Get(proxyAuthHeader) != token || got.Header.Get("X-Hive-Role") != "owner" || got.Header.Get("X-Hive-User") != "" {
				t.Fatalf("hub auth headers = %v", got.Header)
			}
		})
	}
}
