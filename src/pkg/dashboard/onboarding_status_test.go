package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// GET /api/onboarding/status and the status stream's `onboarding` block
// carry the getting-started gate's required steps (hivecommons/hive#22979).

func onboardingStep(t *testing.T, st *OnboardingStatus, id string) OnboardingStep {
	t.Helper()
	if st == nil {
		t.Fatalf("onboarding status is nil")
	}
	for _, s := range st.Steps {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("step %q missing from %+v", id, st.Steps)
	return OnboardingStep{}
}

// signedInAgent is what the auth probe really emits for a healthy running
// claude agent: AgentAuthState reports no opinion (AuthKnown=false) for a
// running interactive agent without a login prompt.
func signedInAgent() FrontendAgent {
	return FrontendAgent{Name: "scanner", CLI: "claude", State: "running"}
}

func TestOnboardingStatus_StepOrderAndIDs(t *testing.T) {
	st := onboardingStatusFor(&StatusPayload{})
	if len(st.Steps) != 2 || st.Steps[0].ID != "github-app" || st.Steps[1].ID != "logins" {
		t.Fatalf("steps = %+v, want [github-app logins]", st.Steps)
	}
	for _, s := range st.Steps {
		if strings.TrimSpace(s.Reason) == "" {
			t.Errorf("step %q has no reason", s.ID)
		}
	}
}

func TestOnboardingStatus_GitHubAppStep(t *testing.T) {
	cases := []struct {
		name   string
		status *StatusPayload
		done   bool
		reason string
	}{
		{"nil status", nil, false, "still starting"},
		{"installed and reachable", &StatusPayload{}, true, "installed and reachable"},
		{"install missing", &StatusPayload{GitHubAppRequired: true, GitHubAppInstallMissing: true}, false, "not installed"},
		{"not-installed state", &StatusPayload{GitHubAppRequired: true, GitHubAppState: "not-installed"}, false, "not installed"},
		{"operator-side key missing", &StatusPayload{GitHubAppRequired: true, GitHubAppState: "key-missing"}, false, "hub operator"},
		{"permission issue", &StatusPayload{GitHubAppRequired: true, GitHubAppPermIssue: "GitHub App permissions: missing `issues`"}, false, "missing `issues`"},
		{"unreachable", &StatusPayload{GitHubReachability: &github.ReachabilityStatus{Host: "github.example.com"}}, false, "github.example.com cannot be reached"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := onboardingStep(t, onboardingStatusFor(tc.status), OnboardingStepGitHubApp)
			if got.Done != tc.done {
				t.Errorf("done = %v, want %v (reason %q)", got.Done, tc.done, got.Reason)
			}
			if !strings.Contains(got.Reason, tc.reason) {
				t.Errorf("reason = %q, want it to contain %q", got.Reason, tc.reason)
			}
		})
	}
}

func TestOnboardingStatus_LoginsStep(t *testing.T) {
	needsLogin := FrontendAgent{Name: "reviewer", CLI: "copilot", AuthKnown: true, AuthAvailable: false}
	promptShown := FrontendAgent{Name: "fixer", CLI: "claude", AuthKnown: true, AuthAvailable: true, NeedsLogin: true}
	unknown := FrontendAgent{Name: "triage", CLI: "codex", State: "stopped"}
	runningPrompt := FrontendAgent{Name: "outreach", CLI: "claude", State: "running", NeedsLogin: true}
	runningNoCreds := FrontendAgent{Name: "architect", CLI: "copilot", State: "running", AuthKnown: true, AuthAvailable: false}
	fileProven := FrontendAgent{Name: "supervisor", CLI: "codex", State: "stopped", AuthKnown: true, AuthAvailable: true}
	cases := []struct {
		name   string
		agents []FrontendAgent
		done   bool
		reason string
	}{
		{"no agents", nil, false, "No agents"},
		{"none signed in", []FrontendAgent{needsLogin, promptShown, unknown}, false, "No model provider is signed in"},
		{"running prompt or known-missing creds", []FrontendAgent{runningPrompt, runningNoCreds}, false, "No model provider is signed in"},
		{"running interactive agent, probe has no opinion", []FrontendAgent{needsLogin, signedInAgent()}, true, "claude"},
		{"stopped agent with credentials file proven", []FrontendAgent{unknown, fileProven}, true, "codex"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := onboardingStep(t, onboardingStatusFor(&StatusPayload{Agents: tc.agents}), OnboardingStepLogins)
			if got.Done != tc.done {
				t.Errorf("done = %v, want %v (reason %q)", got.Done, tc.done, got.Reason)
			}
			if !strings.Contains(got.Reason, tc.reason) {
				t.Errorf("reason = %q, want it to contain %q", got.Reason, tc.reason)
			}
		})
	}
}

func TestOnboardingStatus_DoneOnlyWhenEveryStepDone(t *testing.T) {
	if st := onboardingStatusFor(&StatusPayload{Agents: []FrontendAgent{signedInAgent()}}); !st.Done {
		t.Errorf("all steps done but Done=false: %+v", st.Steps)
	}
	if st := onboardingStatusFor(&StatusPayload{GitHubAppRequired: true, Agents: []FrontendAgent{signedInAgent()}}); st.Done {
		t.Errorf("github-app not done but Done=true: %+v", st.Steps)
	}
}

func getOnboardingStatus(s *Server, signedIn bool) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/onboarding/status", nil)
	if signedIn {
		req.Header.Set("X-Hive-User", "owner-user")
		req.Header.Set("X-Hive-Role", config.RoleRead)
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestHandleOnboardingStatus_SignedIn(t *testing.T) {
	s := newFullServer(t)
	s.UpdateStatus(&StatusPayload{Agents: []FrontendAgent{signedInAgent()}})

	rec := getOnboardingStatus(s, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got OnboardingStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v; body %s", err, rec.Body.String())
	}
	if !onboardingStep(t, &got, OnboardingStepGitHubApp).Done {
		t.Errorf("github-app not done: %+v", got.Steps)
	}
	if !onboardingStep(t, &got, OnboardingStepLogins).Done {
		t.Errorf("logins not done: %+v", got.Steps)
	}
	if !got.Done {
		t.Errorf("Done = false with every step done")
	}
	for _, want := range []string{`"id":"github-app"`, `"done":true`, `"reason":`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body missing %s: %s", want, rec.Body.String())
		}
	}
}

func TestHandleOnboardingStatus_NotDoneSteps(t *testing.T) {
	s := newFullServer(t)
	s.UpdateStatus(&StatusPayload{Agents: []FrontendAgent{{Name: "scanner", CLI: "claude", State: "running", AuthKnown: true, NeedsLogin: true}}})
	s.statusMu.Lock()
	s.status.Onboarding = nil // force the handler's own derivation path
	s.status.GitHubAppRequired = true
	s.status.GitHubAppState = "not-installed"
	s.statusMu.Unlock()

	rec := getOnboardingStatus(s, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got OnboardingStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Done || onboardingStep(t, &got, OnboardingStepGitHubApp).Done || onboardingStep(t, &got, OnboardingStepLogins).Done {
		t.Errorf("want every step not done, got %+v", got)
	}
}

func TestHandleOnboardingStatus_BeforeFirstStatus(t *testing.T) {
	s := newFullServer(t)
	rec := getOnboardingStatus(s, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got OnboardingStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Done || len(got.Steps) != 2 {
		t.Errorf("before the first status build every step must be not done, got %+v", got)
	}
}

func TestHandleOnboardingStatus_SignedOutRefused(t *testing.T) {
	s := newFullServer(t)
	s.UpdateStatus(&StatusPayload{Agents: []FrontendAgent{signedInAgent()}})
	if rec := getOnboardingStatus(s, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("handler without identity: status = %d, want 401", rec.Code)
	}

	// Through the auth middleware on a token-protected spoke: an anonymous
	// request never reaches the handler.
	s = newDirectRouteServer(t, "realuser:read")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/onboarding/status", nil)
	req.Header.Set("Accept", "application/json")
	s.authenticate(s.mux).ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Fatalf("signed-out request through the middleware was served: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"steps"`) {
		t.Fatalf("signed-out response leaked onboarding steps: %s", rec.Body.String())
	}

	// A signed-in session on the same spoke is served.
	sid := s.createUserSession("realuser", config.RoleRead)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/onboarding/status", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sid})
	s.authenticate(s.mux).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("signed-in session: status = %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestStatusStream_CarriesOnboardingState(t *testing.T) {
	s := newTestServer()
	ch := make(chan []byte, 4)
	s.sseMu.Lock()
	s.sseClients[ch] = struct{}{}
	s.sseMu.Unlock()

	p := minimalPayload()
	p.Agents = []FrontendAgent{signedInAgent()}
	s.UpdateStatus(p)

	select {
	case frame := <-ch:
		raw := strings.TrimSpace(strings.TrimPrefix(string(frame), "data: "))
		var payload StatusPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatalf("unmarshal: %v (frame %q)", err, frame)
		}
		if payload.Onboarding == nil {
			t.Fatalf("status stream frame has no onboarding block: %s", raw)
		}
		if !onboardingStep(t, payload.Onboarding, OnboardingStepLogins).Done {
			t.Errorf("logins step not done on the stream: %+v", payload.Onboarding.Steps)
		}
		onboardingStep(t, payload.Onboarding, OnboardingStepGitHubApp)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the status stream frame")
	}
}
