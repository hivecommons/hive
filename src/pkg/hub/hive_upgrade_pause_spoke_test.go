package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSpokeUpgradePauseActsOnlyOnItsOwnHive(t *testing.T) {
	s, _ := scheduleActionFixture(t, AutoUpgradeModeDaily, 17)
	h := loadSaaSHive(scheduleActionHive)
	h.DashboardTokenHash = HashDashboardToken("token-a")
	if err := saveSaaSHive(h); err != nil {
		t.Fatal(err)
	}
	if err := saveSaaSHive(&SaaSHive{ID: "hosted-other", Owner: "bob", AutoUpgrade: true, ClusterID: "dc1", DashboardTokenHash: HashDashboardToken("token-b")}); err != nil {
		t.Fatal(err)
	}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("PUT /api/saas/hives/{id}/upgrade-pause", s.requireAuthOrSpokeSelfService(s.handleHiveUpgradePause))
	s.mux.HandleFunc("DELETE /api/saas/hives/{id}/upgrade-pause", s.requireAuthOrSpokeSelfService(s.handleHiveUpgradePause))
	call := func(method, hive, token, user string) int {
		req := httptest.NewRequest(method, "/api/saas/hives/"+hive+"/upgrade-pause", strings.NewReader(`{"minutes":60}`))
		req.Header.Set("Origin", "https://hive.hivecommons.dev")
		req.Header.Set("X-Hive-Role", saasRoleOwner)
		if user != "" {
			req.Header.Set("X-Hive-User", user)
		}
		req.Header.Set(proxyAuthHeader, token)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := call(http.MethodPut, "hosted-other", "token-a", ""); code != http.StatusUnauthorized {
		t.Fatalf("another hive's token: %d, want 401", code)
	}
	if code := call(http.MethodPut, scheduleActionHive, "token-a", "bob"); code != http.StatusForbidden {
		t.Fatalf("a user who does not own the hive: %d, want 403", code)
	}
	if loadSaaSHive("hosted-other").AutoUpgradePause != nil || loadSaaSHive(scheduleActionHive).AutoUpgradePause != nil {
		t.Fatal("a refused request saved a pause")
	}
	if code := call(http.MethodPut, scheduleActionHive, "token-a", ""); code != http.StatusOK {
		t.Fatalf("pause with the hive's own token: %d, want 200", code)
	}
	if p := loadSaaSHive(scheduleActionHive).AutoUpgradePause; p == nil || p.By != "alice" {
		t.Fatalf("pause = %+v, want one attributed to the registered owner", p)
	}
	if code := call(http.MethodDelete, scheduleActionHive, "token-a", ""); code != http.StatusOK || loadSaaSHive(scheduleActionHive).AutoUpgradePause != nil {
		t.Fatalf("resume: %d, want 200 and no pause", code)
	}
}
