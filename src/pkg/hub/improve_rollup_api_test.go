package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func improveRollupReport(t *testing.T, srv *HubServer) (ImproveRollup, string) {
	t.Helper()
	w := httptest.NewRecorder()
	srv.handleImproveRollup(w, httptest.NewRequest("GET", improveRollupPath, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var got ImproveRollup
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return got, w.Body.String()
}

func TestImproveRollupEndpoint(t *testing.T) {
	srv := newHubServerForTest(t)
	srv.registry.Hives = []RegistryEntry{
		{ID: "a", Improve: &HeartbeatImprove{Open: 2, Filed: 1, Resolved: 3, Themes: []string{"slow replies"},
			Deltas: []HeartbeatImproveDelta{{Theme: "slow replies", RateBefore: 0.4, RateAfter: 0.2, DeltaPts: -20}}}},
		{ID: "b", Improve: &HeartbeatImprove{Open: 1, Themes: []string{"slow replies"}}},
	}
	got, _ := improveRollupReport(t, srv)
	if got.ReportingSpokes != 2 || got.Open != 3 || got.Filed != 1 || got.Resolved != 3 {
		t.Fatalf("totals = %+v", got)
	}
	if len(got.Themes) != 1 || len(got.Themes[0].Hives) != 2 {
		t.Fatalf("themes = %+v", got.Themes)
	}
	if len(got.RecentDeltas) != 1 || got.RecentDeltas[0].HiveID != "a" {
		t.Fatalf("recent deltas = %+v", got.RecentDeltas)
	}
}

func TestImproveRollupEndpointEmpty(t *testing.T) {
	_, body := improveRollupReport(t, newHubServerForTest(t))
	for _, want := range []string{`"reportingSpokes":0`, `"recentDeltas":[]`, `"themes":[]`, `"hives":[]`} {
		if !strings.Contains(body, want) {
			t.Errorf("empty report missing %s: %s", want, body)
		}
	}
}

func TestImproveRollupRouteIsAdminOnly(t *testing.T) {
	srv := newHubServerForTest(t)
	req := httptest.NewRequest("GET", improveRollupPath, nil)
	req.AddCookie(&http.Cookie{Name: "hive_hub_user", Value: "regularuser"})
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-admin status = %d, want 403", w.Code)
	}
}

func TestFleetPageRendersImproveRollup(t *testing.T) {
	html := fleetStaticHTML(t)
	for _, want := range []string{
		`id="improveRollup"`,
		`fetch("` + improveRollupPath + `"`,
		"No hive has reported improvement data yet.",
		"Repeated themes",
		"Recent before/after measurements",
		"loadImproveRollup();",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("fleet static html missing %q", want)
		}
	}
}
