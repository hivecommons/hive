package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/config"
)

// admissionCheckServer is a hive that enforces a model allowlist and a "high"
// effort floor, behind its login.
func admissionCheckServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	s.authToken = "dashboard-secret"
	s.deps = &Dependencies{Config: &config.Config{}}
	s.deps.Config.Project.Org = "acme"
	s.deps.Config.Project.PrimaryRepo = "project"
	hub := &s.deps.Config.Hub
	hub.ContributeAllowModels = []string{"/^claude-(opus|sonnet)-5$/"}
	hub.ContributeAcceptedModelNames = []string{"Claude Opus 5", "Claude Sonnet 5"}
	hub.ContributeRejectUnknownModels = true
	hub.ContributeMinReasoningEffort = "high"
	hub.ContributeRejectUnknownEffort = true
	return s, ts
}

// admissionCheck calls the launcher's preview, with an optional token.
func admissionCheck(t *testing.T, s *Server, backend, model, effort, token string) contributeCheckResponse {
	t.Helper()
	q := url.Values{"backend": {backend}, "model": {model}, "effort": {effort}}
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/check?"+q.Encode(), nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("check got %d: %s", w.Code, w.Body.String())
	}
	var got contributeCheckResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode admission check: %v", err)
	}
	return got
}

// admissionHandshake connects a relay with the same selection.
func admissionHandshake(t *testing.T, ts *httptest.Server, backend, model, effort, token string) WSMessage {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	readMsg(t, conn) // challenge
	if err := conn.WriteJSON(WSMessage{
		Type: "auth_response", RegistrationToken: token,
		CLIBackend: backend, Model: model, ReasoningEffort: effort,
	}); err != nil {
		t.Fatalf("write auth response: %v", err)
	}
	return readUntil(t, conn, "auth_ok", "auth_failed")
}

// TestContributeAdmissionCheckMatchesHandshake: the launcher's preview
// (hivecommons/hive#24112) and the handshake give the same answer and the same
// guidance, for a caller who is not logged in.
func TestContributeAdmissionCheckMatchesHandshake(t *testing.T) {
	s, ts := admissionCheckServer(t)
	token, _ := registerWSUser(t, s, "admission-check-user")
	const requestURL = "https://github.com/acme/project/issues/new?title=Contributor+model+request%3A+"
	for _, tc := range []struct {
		name, backend, model, effort, wantReason string
		modelRefused                             bool
	}{
		{"regex and backend effort", "claude", "claude-sonnet-5", "max", "", false},
		{"model before effort", "codex", "gpt-6.1-terra", "low", "Model \"gpt-6.1-terra\" is not accepted", true},
		{"effort below floor", "claude", "claude-opus-5", "medium", "is below this hive's floor", false},
		{"default effort", "claude", "claude-opus-5", "default", "No reasoning effort specified", false},
		{"unknown effort", "agy", "claude-opus-5", "minimal", "is not recognised", false},
		{"effort is checked without a model", "claude", "", "medium", "is below this hive's floor", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := admissionCheck(t, s, tc.backend, tc.model, tc.effort, "")
			msg := admissionHandshake(t, ts, tc.backend, tc.model, tc.effort, token)
			if tc.wantReason == "" {
				if !got.Allowed || got.Reason != "" || msg.Type != "auth_ok" {
					t.Fatalf("want admitted by both, got check %+v, handshake %s %q", got, msg.Type, msg.Reason)
				}
				return
			}
			if got.Allowed || !strings.Contains(got.Reason, tc.wantReason) || got.MinReasoningEffort != "high" {
				t.Fatalf("unexpected check answer: %+v", got)
			}
			if tc.modelRefused {
				if !slices.Equal(got.AcceptedModels, s.deps.Config.Hub.ContributeAcceptedModelNames) ||
					got.AcceptedModelsArePatterns || got.ModelRequestURL != requestURL {
					t.Errorf("model refusal should carry the shared notice, got %+v", got)
				}
			} else if len(got.AcceptedModels) != 0 {
				t.Errorf("effort refusal must not list models: the relay reads that as a model refusal, got %+v", got)
			}
			if msg.Type != "auth_failed" || msg.Reason != got.Reason || !slices.Equal(msg.AcceptedModels, got.AcceptedModels) ||
				msg.AcceptedModelsArePatterns != got.AcceptedModelsArePatterns ||
				msg.MinReasoningEffort != got.MinReasoningEffort || msg.ModelRequestURL != got.ModelRequestURL {
				t.Fatalf("handshake refusal differs from check %+v: %+v", got, msg)
			}
		})
	}
}

func TestContributeAdmissionRegexFallbackMatchesHandshake(t *testing.T) {
	s, ts := admissionCheckServer(t)
	s.deps.Config.Hub.ContributeAcceptedModelNames = nil
	s.deps.Config.Hub.ContributeAllowModels = []string{`/^claude-(opus|sonnet)-\d+$/`}
	token, _ := registerWSUser(t, s, "regex-guidance-user")
	got := admissionCheck(t, s, "codex", "gpt-6.1-terra", "low", "")
	msg := admissionHandshake(t, ts, "codex", "gpt-6.1-terra", "low", token)
	const guidance = "This hive accepts only certain models. Ask a maintainer which ones."
	if got.Allowed || msg.Type != "auth_failed" || len(got.AcceptedModels) != 0 || len(msg.AcceptedModels) != 0 ||
		got.ModelGuidance != guidance || msg.ModelGuidance != guidance ||
		got.ModelRequestURL == "" || msg.ModelRequestURL != got.ModelRequestURL ||
		got.MinReasoningEffort != "high" || msg.MinReasoningEffort != got.MinReasoningEffort {
		t.Fatalf("want the same generic guidance, request link and floor without regex: preview %+v, handshake %+v", got, msg)
	}
}

// TestContributeAdmissionCheckAdmitsMissingModel: the handshake admits a relay
// that has no model yet as pending (#24113), so the preview must not stop it.
// It says how to set one instead.
func TestContributeAdmissionCheckAdmitsMissingModel(t *testing.T) {
	s, ts := admissionCheckServer(t)
	token, _ := registerWSUser(t, s, "no-model-user")
	got := admissionCheck(t, s, "omp", "", "high", "")
	if !got.Allowed || got.Reason != "" {
		t.Fatalf("a missing model must not be refused before launch: %+v", got)
	}
	if !strings.Contains(got.Note, "AGENT_MODEL") || len(got.AcceptedModels) == 0 {
		t.Errorf("a missing model should come with how to set one and the accepted models: %+v", got)
	}
	if msg := admissionHandshake(t, ts, "omp", "", "high", token); msg.Type != "auth_ok" {
		t.Errorf("handshake should admit a missing model as pending, got %s %q", msg.Type, msg.Reason)
	}
}

// TestContributeAdmissionCheckHonoursModelException: a contributor with an
// exception (#24114) is admitted by the handshake, so the preview must admit
// them too once the relay identifies itself. Nobody else gains anything.
func TestContributeAdmissionCheckHonoursModelException(t *testing.T) {
	s, ts := admissionCheckServer(t)
	token, id := registerWSUser(t, s, "trial-user")
	other, _ := registerWSUser(t, s, "other-user")
	setException := func(expires time.Time) {
		t.Helper()
		p := findContributor(id)
		if p == nil {
			t.Fatal("registered contributor not found")
		}
		p.ModelException = &ContributorModelException{
			Models: []string{"deepseek-*"}, MinReasoningEffort: "low", ExpiresAt: expires,
		}
		if err := saveContributorProfile(p); err != nil {
			t.Fatal(err)
		}
	}
	setException(time.Now().Add(time.Hour))

	if got := admissionCheck(t, s, "omp", "deepseek-v4.1-flash", "medium", token); !got.Allowed {
		t.Errorf("active exception must pass the check: %+v", got)
	}
	if msg := admissionHandshake(t, ts, "omp", "deepseek-v4.1-flash", "medium", token); msg.Type != "auth_ok" {
		t.Errorf("active exception must pass the handshake, got %s %q", msg.Type, msg.Reason)
	}
	want := admissionCheck(t, s, "omp", "deepseek-v4.1-flash", "medium", "")
	if want.Allowed {
		t.Fatal("without a token the hive-wide policy must refuse")
	}
	for name, tok := range map[string]string{"another contributor": other, "invalid token": "not-a-token"} {
		got := admissionCheck(t, s, "omp", "deepseek-v4.1-flash", "medium", tok)
		if got.Allowed || got.Reason != want.Reason {
			t.Errorf("%s must get the hive-wide answer, got %+v", name, got)
		}
	}
	setException(time.Now().Add(-time.Minute))
	if got := admissionCheck(t, s, "omp", "deepseek-v4.1-flash", "medium", token); got.Allowed {
		t.Error("an expired exception must be refused")
	}
}
