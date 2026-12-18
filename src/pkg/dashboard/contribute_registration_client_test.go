package dashboard

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func registerWithBody(t *testing.T, s *Server, body string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/contribute/register", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("register %s: expected 200, got %d: %s", body, w.Code, w.Body.String())
	}
}

// A registration stores the client it names; a missing or malformed client
// never fails the registration and stores "unknown" for the bad part (#24544).
func TestRegisterRecordsRegistrationClient(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	cases := []struct {
		user string
		body string
		want *ContributorRegistrationClient
	}{
		{"viaforager", `{"github_username":"viaforager","client":{"name":"forager","version":"0.1.0"}}`, &ContributorRegistrationClient{Name: "forager", Version: "0.1.0"}},
		{"noclient", `{"github_username":"noclient"}`, nil},
		{"badname", `{"github_username":"badname","client":{"name":"Not Valid!","version":"1"}}`, &ContributorRegistrationClient{Name: "unknown", Version: "1"}},
		{"longversion", `{"github_username":"longversion","client":{"name":"hivectl","version":"012345678901234567890123456789012"}}`, &ContributorRegistrationClient{Name: "hivectl", Version: "unknown"}},
		{"stringclient", `{"github_username":"stringclient","client":"forager"}`, &ContributorRegistrationClient{Name: "unknown"}},
		{"numname", `{"github_username":"numname","client":{"name":7}}`, &ContributorRegistrationClient{Name: "unknown"}},
	}
	for _, tc := range cases {
		registerWithBody(t, s, tc.body)
		p, err := loadContributorProfile(tc.user)
		if err != nil {
			t.Fatalf("%s: load profile: %v", tc.user, err)
		}
		switch {
		case tc.want == nil && p.RegisteredVia != nil:
			t.Errorf("%s: registered_via = %+v, want none", tc.user, p.RegisteredVia)
		case tc.want != nil && (p.RegisteredVia == nil || *p.RegisteredVia != *tc.want):
			t.Errorf("%s: registered_via = %+v, want %+v", tc.user, p.RegisteredVia, tc.want)
		}
	}

	// A second registration never overwrites the first client.
	registerWithBody(t, s, `{"github_username":"viaforager","client":{"name":"hivectl"}}`)
	p, err := loadContributorProfile("viaforager")
	if err != nil {
		t.Fatalf("load profile: %v", err)
	}
	if p.RegisteredVia == nil || p.RegisteredVia.Name != "forager" {
		t.Errorf("registered_via after re-register = %+v, want forager kept", p.RegisteredVia)
	}
}

// The owner sees counts per client; nobody else does, and the contributors
// list never carries the per-person value.
func TestRegistrationClientCountsOwnerOnly(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	registerWithBody(t, s, `{"github_username":"forager1","client":{"name":"forager"}}`)
	registerWithBody(t, s, `{"github_username":"forager2","client":{"name":"forager","version":"0.2"}}`)
	registerWithBody(t, s, `{"github_username":"cli1","client":{"name":"hivectl"}}`)
	registerWithBody(t, s, `{"github_username":"legacy1"}`)

	req := httptest.NewRequest(http.MethodGet, "/api/contributors/registration-clients?days=7", nil)
	req.Header.Set("X-Hive-Role", "owner")
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("owner: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var got struct {
		Days    int                       `json:"days"`
		Total   int                       `json:"total"`
		Clients []RegistrationClientCount `json:"clients"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []RegistrationClientCount{{"forager", 2}, {"hivectl", 1}, {"unknown", 1}}
	if got.Days != 7 || got.Total != 4 || len(got.Clients) != len(want) {
		t.Fatalf("counts = %+v, want days 7, total 4, %+v", got, want)
	}
	for i := range want {
		if got.Clients[i] != want[i] {
			t.Errorf("clients[%d] = %+v, want %+v", i, got.Clients[i], want[i])
		}
	}

	req = httptest.NewRequest(http.MethodGet, "/api/contributors/registration-clients", nil)
	req.Header.Set("X-Hive-Role", "read")
	w = httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("read role: expected 403, got %d", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/contributors", nil)
	req.Header.Set("X-Hive-Role", "owner")
	w = httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)
	if bytes.Contains(w.Body.Bytes(), []byte("registered_via")) {
		t.Errorf("contributors list exposes registered_via per person: %s", w.Body.String())
	}
}
