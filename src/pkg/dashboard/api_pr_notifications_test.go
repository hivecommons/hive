package dashboard

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/prnotice"
)

// prNotificationTestServer wires a dashboard over a temp PR notice store and
// a monitored project, so the new routes can be exercised end to end.
func prNotificationTestServer(t *testing.T) (*Server, *prnotice.Store) {
	t.Helper()
	s, deps := apiServer(t)
	writableConfig(t, deps.Config)
	deps.Config.Project = config.ProjectConfig{Org: "acme", Repos: []string{"hive", "docs"}}
	store := prnotice.OpenStore(filepath.Join(t.TempDir(), "pr-notices.json"), slog.Default())
	deps.PRNoticeStore = func() *prnotice.Store { return store }
	prev := operatorActionsPath
	operatorActionsPath = filepath.Join(t.TempDir(), "operator-actions.json")
	t.Cleanup(func() { operatorActionsPath = prev })
	return s, store
}

// prnDo issues a request as user/role. A verified owner carries the
// server-only marker requireOwnerRole demands; every other tier does not.
func prnDo(t *testing.T, s *Server, method, path, user, role string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	if role != "" {
		req.Header.Set("X-Hive-Role", role)
	}
	if role == config.RoleOwner {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func decodePRN(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decoding %q: %v", rec.Body.String(), err)
	}
	return out
}

// TestPRNotificationEventsOwnerOnly pins the owner gate on the hive-wide
// switch: only a verified owner may read or change it, and a refused write
// changes nothing.
func TestPRNotificationEventsOwnerOnly(t *testing.T) {
	const path = "/api/notifications/pr-events"
	cases := []struct {
		name string
		role string
	}{
		{"read", config.RoleRead},
		{"read-write", config.RoleReadWrite},
		{"merger", config.RoleMerger},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := prNotificationTestServer(t)
			if rec := prnDo(t, s, http.MethodGet, path, "ops", tc.role, nil); rec.Code != http.StatusForbidden {
				t.Fatalf("GET status = %d, want 403 (%s)", rec.Code, rec.Body.String())
			}
			rec := prnDo(t, s, http.MethodPut, path, "ops", tc.role, map[string]any{"enabled": true})
			if rec.Code != http.StatusForbidden {
				t.Fatalf("PUT status = %d, want 403 (%s)", rec.Code, rec.Body.String())
			}
			if s.deps.Config.Notifications.PREvents.Enabled {
				t.Fatal("a refused PUT changed notifications.pr_events")
			}
		})
	}

	s, _ := prNotificationTestServer(t)
	rec := prnDo(t, s, http.MethodPut, path, "owner", config.RoleOwner, map[string]any{
		"enabled":             true,
		"settleWindowSeconds": 90,
		"burstThreshold":      3,
		"burstPeriodSeconds":  60,
		"allowedChannels":     []string{"ntfy", "slack", "slack"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("owner PUT status = %d (%s)", rec.Code, rec.Body.String())
	}
	pe := s.deps.Config.Notifications.PREvents
	if !pe.Enabled || pe.SettleWindow.Seconds() != 90 || pe.BurstThreshold != 3 || pe.BurstPeriod.Seconds() != 60 {
		t.Fatalf("pr_events = %+v", pe)
	}
	if len(pe.AllowedChannels) != 2 || pe.AllowedChannels[0] != "ntfy" || pe.AllowedChannels[1] != "slack" {
		t.Fatalf("allowed channels = %v, want [ntfy slack]", pe.AllowedChannels)
	}
	// Enabling the switch must also arm the managed PR hooks.
	found := false
	for _, h := range s.deps.Config.Hooks {
		if h.Name == "dashboard-notify-pr-merged" {
			found = true
		}
	}
	if !found {
		t.Fatal("enabling pr_events did not arm the managed PR hooks")
	}

	got := decodePRN(t, prnDo(t, s, http.MethodGet, path, "owner", config.RoleOwner, nil))
	if got["enabled"] != true {
		t.Fatalf("GET payload = %v", got)
	}

	// An unknown channel is a 400 and leaves the section alone.
	rec = prnDo(t, s, http.MethodPut, path, "owner", config.RoleOwner, map[string]any{
		"allowedChannels": []string{"carrier-pigeon"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown channel status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Notifications.PREvents.AllowedChannels; len(got) != 2 {
		t.Fatalf("a rejected PUT changed allowed channels: %v", got)
	}
}

// TestPRNotificationPrefsRoleMatrix pins the read-write floor on the caller's
// own preferences: a reader is refused both directions, and read-write and
// merger succeed.
func TestPRNotificationPrefsRoleMatrix(t *testing.T) {
	const path = "/api/notifications/pr-prefs"
	body := map[string]any{"events": map[string]any{
		"merged": map[string]any{"enabled": true, "channels": []map[string]any{{"kind": "ntfy"}}},
	}}

	s, _ := prNotificationTestServer(t)
	if rec := prnDo(t, s, http.MethodGet, path, "reader", config.RoleRead, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("read GET status = %d, want 403", rec.Code)
	}
	if rec := prnDo(t, s, http.MethodPut, path, "reader", config.RoleRead, body); rec.Code != http.StatusForbidden {
		t.Fatalf("read PUT status = %d, want 403", rec.Code)
	}

	for _, role := range []string{config.RoleReadWrite, config.RoleMerger, config.RoleOwner} {
		user := "ops-" + role
		if rec := prnDo(t, s, http.MethodGet, path, user, role, nil); rec.Code != http.StatusOK {
			t.Fatalf("%s GET status = %d (%s)", role, rec.Code, rec.Body.String())
		}
		if rec := prnDo(t, s, http.MethodPut, path, user, role, body); rec.Code != http.StatusOK {
			t.Fatalf("%s PUT status = %d (%s)", role, rec.Code, rec.Body.String())
		}
	}
}

// TestPRNotificationPrefsValidation pins the shared service's validation:
// unknown events, stages, repositories and disallowed channels are refused.
func TestPRNotificationPrefsValidation(t *testing.T) {
	const path = "/api/notifications/pr-prefs"
	bad := []struct {
		name string
		body map[string]any
	}{
		{"unknown event", map[string]any{"events": map[string]any{"teleported": map[string]any{"enabled": true}}}},
		{"unknown stage", map[string]any{"events": map[string]any{"merged": map[string]any{"stages": []string{"not-a-stage"}}}}},
		{"unknown repo", map[string]any{"events": map[string]any{"merged": map[string]any{"repos": []string{"other/repo"}}}}},
		{"unknown channel", map[string]any{"events": map[string]any{"merged": map[string]any{"channels": []map[string]any{{"kind": "sms"}}}}}},
		{"no events", map[string]any{}},
	}
	s, _ := prNotificationTestServer(t)
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			rec := prnDo(t, s, http.MethodPut, path, "alice", config.RoleReadWrite, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body.String())
			}
		})
	}

	// A known stage may be written either as the bare slug or the label.
	rec := prnDo(t, s, http.MethodPut, path, "alice", config.RoleReadWrite, map[string]any{
		"events": map[string]any{"sent_back": map[string]any{
			"enabled": true,
			"stages":  []string{"085-needs-decision", "needs-author"},
			"repos":   []string{"hive"},
			"channels": []map[string]any{
				{"kind": "ntfy"},
			},
		}},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid PUT status = %d (%s)", rec.Code, rec.Body.String())
	}
	prefs, ok := s.prNotificationService().store.Prefs("alice")
	if !ok {
		t.Fatal("prefs not stored")
	}
	if got := prefs.Events["sent_back"].Stages; len(got) != 2 || got[0] != "needs-decision" || got[1] != "needs-author" {
		t.Fatalf("stages = %v, want canonical slugs", got)
	}
	if got := prefs.Events["sent_back"].Repos; len(got) != 1 || got[0] != "acme/hive" {
		t.Fatalf("repos = %v, want [acme/hive]", got)
	}
}

// TestPRNotificationPrefsCrossOperatorIsolation pins that one operator can
// never read or edit another's preferences, even when the body names them.
func TestPRNotificationPrefsCrossOperatorIsolation(t *testing.T) {
	const path = "/api/notifications/pr-prefs"
	s, store := prNotificationTestServer(t)

	alice := map[string]any{
		"user": "bob", // ignored: identity comes from the request
		"events": map[string]any{
			"merged": map[string]any{"enabled": true, "channels": []map[string]any{{"kind": "slack"}}},
		},
	}
	if rec := prnDo(t, s, http.MethodPut, path, "alice", config.RoleReadWrite, alice); rec.Code != http.StatusOK {
		t.Fatalf("alice PUT status = %d (%s)", rec.Code, rec.Body.String())
	}

	bobPayload := decodePRN(t, prnDo(t, s, http.MethodGet, path, "bob", config.RoleReadWrite, nil))
	events, _ := bobPayload["events"].(map[string]any)
	merged, _ := events["merged"].(map[string]any)
	if merged["enabled"] == true {
		t.Fatal("bob sees alice's preferences")
	}
	if _, ok := store.Prefs("bob"); ok {
		// A read must not create an empty record either.
		prefs, _ := store.Prefs("bob")
		if len(prefs.Events) > 0 {
			t.Fatalf("bob has stored prefs: %+v", prefs)
		}
	}

	bob := map[string]any{"events": map[string]any{
		"stalled": map[string]any{"enabled": true, "authors": []string{"bob"}},
	}}
	if rec := prnDo(t, s, http.MethodPut, path, "bob", config.RoleReadWrite, bob); rec.Code != http.StatusOK {
		t.Fatalf("bob PUT status = %d (%s)", rec.Code, rec.Body.String())
	}
	alicePrefs, ok := store.Prefs("alice")
	if !ok || !alicePrefs.Events["merged"].Enabled {
		t.Fatalf("alice's prefs were changed by bob: %+v", alicePrefs)
	}
	if alicePrefs.Events["stalled"] != nil {
		t.Fatal("bob's event leaked into alice's record")
	}
}

// TestPRFollowRoleMatrixAndIsolation pins the follow route: readers may list
// their own watches but not change them, read-write may toggle, and the
// watch is recorded in the operator-action ledger for the right item.
func TestPRFollowRoleMatrixAndIsolation(t *testing.T) {
	const path = "/api/pr-follow"
	s, store := prNotificationTestServer(t)

	if rec := prnDo(t, s, http.MethodGet, path, "reader", config.RoleRead, nil); rec.Code != http.StatusOK {
		t.Fatalf("read GET status = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := prnDo(t, s, http.MethodPost, path, "reader", config.RoleRead, map[string]any{
		"repo": "hive", "number": 7, "watching": true,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("read POST status = %d, want 403", rec.Code)
	}

	rec := prnDo(t, s, http.MethodPost, path, "alice", config.RoleReadWrite, map[string]any{
		"repo": "hive", "number": 7, "watching": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice watch status = %d (%s)", rec.Code, rec.Body.String())
	}
	if body := decodePRN(t, rec); body["pr"] != "acme/hive#7" || body["watching"] != true {
		t.Fatalf("watch answer = %v", body)
	}
	// The answer carries the shared row result so the Activity monitor's
	// toast reads "watched" instead of the legacy fallback (#25219).
	watchBody := decodePRN(t, rec)
	if watchBody["status"] != rowActionWatched {
		t.Fatalf("watch status = %v, want %q", watchBody["status"], rowActionWatched)
	}
	watchResult, _ := watchBody["result"].(map[string]any)
	watchTarget, _ := watchResult["target"].(map[string]any)
	if watchResult == nil || watchResult["action"] != rowActionWatched ||
		watchTarget["repo"] != "acme/hive" || watchTarget["kind"] != rowActionTargetPR ||
		watchTarget["number"] != float64(7) || watchResult["outcome"] == "" || watchResult["next"] == "" {
		t.Fatalf("watch result = %v", watchBody["result"])
	}
	if !store.IsWatching("alice", "acme/hive#7") {
		t.Fatal("watch not stored for alice")
	}
	if store.IsWatching("bob", "acme/hive#7") {
		t.Fatal("alice's watch leaked to bob")
	}
	bob := decodePRN(t, prnDo(t, s, http.MethodGet, path, "bob", config.RoleRead, nil))
	if watches, _ := bob["watches"].([]any); len(watches) != 0 {
		t.Fatalf("bob sees watches: %v", watches)
	}

	// The watch write is an operator action on that PR.
	list := s.operatorActions().List("acme/hive", 7)
	if len(list) != 1 || list[0].Action != operatorActionWatch || list[0].Actor != "alice" {
		t.Fatalf("operator actions = %+v", list)
	}

	// The canonical key form works too, and unwatch clears it.
	rec = prnDo(t, s, http.MethodPost, path, "alice", config.RoleMerger, map[string]any{
		"pr": "acme/hive#7", "watching": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice unwatch status = %d (%s)", rec.Code, rec.Body.String())
	}
	if store.IsWatching("alice", "acme/hive#7") {
		t.Fatal("unwatch did not clear the watch")
	}
	unwatchBody := decodePRN(t, rec)
	if unwatchBody["status"] != rowActionUnwatched {
		t.Fatalf("unwatch status = %v, want %q", unwatchBody["status"], rowActionUnwatched)
	}
	unwatchResult, _ := unwatchBody["result"].(map[string]any)
	if unwatchResult == nil || unwatchResult["action"] != rowActionUnwatched {
		t.Fatalf("unwatch result = %v", unwatchBody["result"])
	}
	list = s.operatorActions().List("acme/hive", 7)
	if len(list) != 2 || list[len(list)-1].Action != operatorActionUnwatch {
		t.Fatalf("operator actions = %+v", list)
	}

	// An unknown repo and a missing watching flag are 400s.
	if rec := prnDo(t, s, http.MethodPost, path, "alice", config.RoleReadWrite, map[string]any{
		"repo": "elsewhere/repo", "number": 7, "watching": true,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown repo status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
	if rec := prnDo(t, s, http.MethodPost, path, "alice", config.RoleReadWrite, map[string]any{
		"repo": "hive", "number": 7,
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing watching status = %d, want 400 (%s)", rec.Code, rec.Body.String())
	}
}

// TestPRNotificationRoutesAnswer503WithoutStore pins the honest failure when
// the notice store is not wired in this process.
func TestPRNotificationRoutesAnswer503WithoutStore(t *testing.T) {
	s, deps := apiServer(t)
	deps.Config.Project = config.ProjectConfig{Org: "acme", Repos: []string{"hive"}}
	deps.PRNoticeStore = nil
	if rec := prnDo(t, s, http.MethodGet, "/api/notifications/pr-prefs", "alice", config.RoleReadWrite, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("prefs GET status = %d, want 503", rec.Code)
	}
	if rec := prnDo(t, s, http.MethodGet, "/api/pr-follow", "alice", config.RoleRead, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("follow GET status = %d, want 503", rec.Code)
	}
}
