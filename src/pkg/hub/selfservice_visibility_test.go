package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// BYO/self-hosted hives register with an explicit public-directory choice:
// public unless the owner registers private (#23411). Before this, the
// record carried no visibility at all, so a self-hosted hive whose spoke
// config omitted hub.is_public beat as private forever and never appeared
// in /api/registry, with no way to toggle it.

func TestSelfServiceRegisterVisibilityDefaultsPublic(t *testing.T) {
	env := newSelfServiceTestEnv(t)
	rec := env.register(t, selfServiceTestUser, selfServiceHappyBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Hive selfServiceHiveView `json:"hive"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Hive.IsPublic == nil || !*resp.Hive.IsPublic {
		t.Fatalf("view is_public = %v, want true (public by default)", resp.Hive.IsPublic)
	}
	stored, ok := env.s.selfService.get(resp.Hive.ID)
	if !ok || stored.IsPublic == nil || !*stored.IsPublic {
		t.Fatalf("stored is_public = %v, want true", stored.IsPublic)
	}
}

func TestSelfServiceRegisterVisibilityExplicitPrivate(t *testing.T) {
	env := newSelfServiceTestEnv(t)
	body := `{"name":"Lab","org":"alice","repos":["alice/lab","alice/tools"],"dashboard_url":"https://lab.example.org/","is_public":false}`
	rec := env.register(t, selfServiceTestUser, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	stored, ok := env.s.selfService.get("byo-alice--lab")
	if !ok {
		t.Fatal("hive not stored")
	}
	if stored.IsPublic == nil || *stored.IsPublic {
		t.Fatalf("stored is_public = %v, want false (explicit private)", stored.IsPublic)
	}
}

func toggleVisibilityRequest(t *testing.T, env *selfServiceTestEnv, user, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/saas/hives/"+id+"/visibility", strings.NewReader(body))
	req.Header.Set("Origin", selfServiceTestOrigin)
	req.SetPathValue("id", id)
	if user != "" {
		req.AddCookie(&http.Cookie{
			Name:  "hive_hub_user",
			Value: mintHubUserCookieValueV2(deriveDomainKey(grantableTestSecret, infoSessionEd25519Seed), user),
		})
	}
	rec := httptest.NewRecorder()
	env.s.requireAuth(env.s.handleToggleVisibility)(rec, req)
	return rec
}

func TestSelfServiceToggleVisibility(t *testing.T) {
	env := newSelfServiceTestEnv(t)
	id, _ := env.registerHappy(t)

	// A non-owner cannot toggle someone else's self-hosted hive.
	rec := toggleVisibilityRequest(t, env, selfServiceTestOther, id, `{"is_public":false}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner toggle: status %d body %s, want 403", rec.Code, rec.Body.String())
	}

	// The owner can: private, then public again, persisted on the record.
	rec = toggleVisibilityRequest(t, env, selfServiceTestUser, id, `{"is_public":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner toggle private: status %d body %s", rec.Code, rec.Body.String())
	}
	stored, ok := env.s.selfService.get(id)
	if !ok || stored.IsPublic == nil || *stored.IsPublic {
		t.Fatalf("stored is_public = %v after toggle, want false", stored.IsPublic)
	}
	rec = toggleVisibilityRequest(t, env, selfServiceTestUser, id, `{"is_public":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner toggle public: status %d body %s", rec.Code, rec.Body.String())
	}
	stored, _ = env.s.selfService.get(id)
	if stored.IsPublic == nil || !*stored.IsPublic {
		t.Fatalf("stored is_public = %v after second toggle, want true", stored.IsPublic)
	}

	// An unknown byo- id is still a plain 404.
	rec = toggleVisibilityRequest(t, env, selfServiceTestUser, "byo-alice--nope", `{"is_public":true}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown hive toggle: status %d, want 404", rec.Code)
	}
}

// TestHeartbeatSelfServiceVisibilityOverlay locks the ingest rule: a stored
// self-service choice is authoritative over the spoke's self-report (the
// same rule SaaS hives get), while a legacy record with no choice yet keeps
// the spoke's report.
func TestHeartbeatSelfServiceVisibilityOverlay(t *testing.T) {
	env := newSelfServiceTestEnv(t)
	id, _ := env.registerHappy(t)
	env.s.setHubSecret("")

	beat := func(isPublic bool, wantEntryPublic bool, wantResponse *bool) {
		t.Helper()
		body := `{"hive_id":"` + id + `","org":"alice","dashboard_url":"https://lab.example.org/","is_public":` + map[bool]string{true: "true", false: "false"}[isPublic] + `}`
		req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		env.s.handleHeartbeat(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("heartbeat status %d body %s", w.Code, w.Body.String())
		}
		env.s.mu.RLock()
		var entry *RegistryEntry
		for i := range env.s.registry.Hives {
			if env.s.registry.Hives[i].ID == id {
				entry = &env.s.registry.Hives[i]
				break
			}
		}
		env.s.mu.RUnlock()
		if entry == nil {
			t.Fatal("hive missing from registry after heartbeat")
		}
		if entry.IsPublic != wantEntryPublic {
			t.Errorf("registry is_public = %v, want %v (spoke reported %v)", entry.IsPublic, wantEntryPublic, isPublic)
		}
		var resp HeartbeatResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if wantResponse == nil {
			if resp.IsPublic != nil {
				t.Errorf("response is_public = %v, want nil (no authoritative choice)", *resp.IsPublic)
			}
			return
		}
		if resp.IsPublic == nil || *resp.IsPublic != *wantResponse {
			t.Errorf("response is_public = %v, want %v (authoritative pushback)", resp.IsPublic, *wantResponse)
		}
	}

	// Stored private choice beats a public self-report, on the first beat.
	if _, err := env.s.selfService.update(id, "", func(n *SelfServiceHive) error {
		v := false
		n.IsPublic = &v
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	beat(true, false, boolPtrForTest(false))

	// Clearing the stored choice (legacy record) hands visibility back to
	// the spoke's report.
	if _, err := env.s.selfService.update(id, "", func(n *SelfServiceHive) error {
		n.IsPublic = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	beat(true, true, nil)
}

func boolPtrForTest(v bool) *bool { return &v }
