package dashboard

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func exceptionHub(t *testing.T) *ContributeWSHub {
	t.Helper()
	srv := newMinimalServer(t)
	srv.deps.Config.Hub.ContributeAllowModels = []string{"claude-*"}
	srv.deps.Config.Hub.ContributeRejectUnknownModels = true
	srv.deps.Config.Hub.ContributeMinReasoningEffort = "high"
	hub := NewContributeWSHub(slog.Default(), nil)
	t.Cleanup(hub.Close)
	hub.server = srv
	return hub
}

func TestModelExceptionAdmission(t *testing.T) {
	hub := exceptionHub(t)
	a := &ContributorProfile{GitHubUsername: "a", TrustTier: "contributor", ModelException: &ContributorModelException{
		Models: []string{"gpt-x*"}, ExpiresAt: time.Now().Add(time.Hour)}}
	b := &ContributorProfile{GitHubUsername: "b", TrustTier: "contributor"}

	if ok, _ := hub.checkModelAllowedFor(a, "gpt-x1"); !ok {
		t.Error("A on X should be admitted")
	}
	if ok, _ := hub.checkModelAllowedFor(b, "gpt-x1"); ok {
		t.Error("B on X should be refused")
	}
	if ok, _ := hub.checkModelAllowedFor(a, "other"); ok {
		t.Error("A on another unlisted model should be refused")
	}
	if ok, _ := hub.checkModelAllowedFor(a, ""); ok {
		t.Error("empty model must not match an exception")
	}
	a.ModelException.ExpiresAt = time.Now().Add(-time.Minute)
	if ok, _ := hub.checkModelAllowedFor(a, "gpt-x1"); ok {
		t.Error("expired exception should refuse")
	}
	a.ModelException.ExpiresAt = time.Time{}
	a.TrustTier = "revoked"
	if ok, _ := hub.checkModelAllowedFor(a, "gpt-x1"); ok {
		t.Error("revoked contributor should be refused")
	}
}

func TestModelExceptionEffortFloor(t *testing.T) {
	hub := exceptionHub(t)
	a := &ContributorProfile{TrustTier: "contributor", ModelException: &ContributorModelException{
		Models: []string{"x"}, MinReasoningEffort: "low"}}
	if ok, _ := hub.checkEffortAllowedFor(a, "codex", "low"); !ok {
		t.Error("lowered floor should admit low")
	}
	if ok, _ := hub.checkEffortAllowedFor(a, "codex", "minimal"); ok {
		t.Error("below the lowered floor should be refused")
	}
	if ok, _ := hub.checkEffortAllowedFor(&ContributorProfile{}, "codex", "low"); ok {
		t.Error("no exception keeps hive floor")
	}
}

func TestModelExceptionAPIAndFleetPrivacy(t *testing.T) {
	setupContributeEnv(t)
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	s, _ := apiServer(t)
	do := func(method, body, role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/contributors/c-alice/model-exception", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hive-Role", role)
		if role == "owner" {
			req.Header.Set(ownerRoleVerifiedHeader, "true")
		}
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := do(http.MethodPut, `{"models":["gpt-x"]}`, "read"); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner got %d", rec.Code)
	}
	if rec := do(http.MethodPut, `{"models":["*"]}`, "owner"); rec.Code != http.StatusBadRequest {
		t.Fatalf("wildcard got %d", rec.Code)
	}
	if rec := do(http.MethodPut, `{"models":["gpt-x"],"note":"secret-note"}`, "owner"); rec.Code != http.StatusOK {
		t.Fatalf("owner got %d: %s", rec.Code, rec.Body.String())
	}
	p := findContributor("c-alice")
	if p == nil || p.ModelException == nil || p.ModelException.ExpiresAt.IsZero() {
		t.Fatalf("exception not stored with default expiry: %+v", p)
	}
	fleet := httptest.NewRecorder()
	s.mux.ServeHTTP(fleet, httptest.NewRequest(http.MethodGet, "/api/contribute/fleet", nil))
	if strings.Contains(fleet.Body.String(), "secret-note") || strings.Contains(fleet.Body.String(), "gpt-x") {
		t.Fatalf("fleet leaks exception data: %s", fleet.Body.String())
	}
	if rec := do(http.MethodDelete, "", "owner"); rec.Code != http.StatusOK {
		t.Fatalf("delete got %d", rec.Code)
	}
	if p := findContributor("c-alice"); p.ModelException != nil {
		t.Fatal("exception not removed")
	}
}
