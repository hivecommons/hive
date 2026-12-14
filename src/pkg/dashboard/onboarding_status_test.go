package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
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
	return FrontendAgent{Name: "scanner", CLI: "claude", Model: "claude-opus-4.6", State: "running"}
}

func TestOnboardingStatus_StepOrderAndIDs(t *testing.T) {
	st := onboardingStatusFor(&StatusPayload{}, nil)
	if len(st.Steps) != 3 || st.Steps[0].ID != "github-app" || st.Steps[1].ID != "methods" || st.Steps[2].ID != "logins" {
		t.Fatalf("steps = %+v, want [github-app methods logins]", st.Steps)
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
			got := onboardingStep(t, onboardingStatusFor(tc.status, nil), OnboardingStepGitHubApp)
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
			got := onboardingStep(t, onboardingStatusFor(&StatusPayload{Agents: tc.agents}, nil), OnboardingStepLogins)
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
	if st := onboardingStatusFor(&StatusPayload{Agents: []FrontendAgent{signedInAgent()}}, nil); !st.Done {
		t.Errorf("all steps done but Done=false: %+v", st.Steps)
	}
	if st := onboardingStatusFor(&StatusPayload{GitHubAppRequired: true, Agents: []FrontendAgent{signedInAgent()}}, nil); st.Done {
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
	if got.Done || len(got.Steps) != 3 {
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

// --- First-time skin: methods step -------------------------------------

func TestOnboardingStatus_MethodsStep(t *testing.T) {
	t.Setenv(EnvProvisionedAt, "")
	t.Setenv(EnvReclaimDeadline, "")
	cases := []struct {
		name      string
		agents    []FrontendAgent
		done      bool
		reason    string
		wantAgent string
	}{
		{"no agents", nil, false, "No agents", ""},
		{"method missing", []FrontendAgent{{Name: "scanner"}}, false, "no method", "scanner"},
		{"auto method is not chosen", []FrontendAgent{{Name: "scanner", CLI: "auto", Model: "m"}}, false, "no method", "scanner"},
		{"model missing", []FrontendAgent{{Name: "scanner", CLI: "claude"}}, false, "no model", "scanner"},
		{"copilot auto is not a concrete model", []FrontendAgent{{Name: "scanner", CLI: "copilot", Model: "auto"}}, false, "no model", "scanner"},
		{"bob single option counts", []FrontendAgent{{Name: "scanner", CLI: "bob", Model: "auto"}}, true, "Every agent", ""},
		{"gov backend and model fallback", []FrontendAgent{{Name: "scanner", GovBackend: "codex", GovModel: "gpt-5"}}, true, "Every agent", ""},
		{"one agent unfinished", []FrontendAgent{{Name: "scanner", CLI: "claude", Model: "opus"}, {Name: "reviewer", CLI: "codex"}}, false, "reviewer", "reviewer"},
		{"display name in reason, key name in agent", []FrontendAgent{{Name: "guide", CLI: "claude", Model: "opus"}, {Name: "architect", DisplayName: "System Architect", CLI: "codex"}}, false, "System Architect", "architect"},
		{"multiple unfinished agents report count", []FrontendAgent{{Name: "guide", CLI: "claude", Model: "opus"}, {Name: "architect", CLI: "codex"}, {Name: "scanner"}}, false, "2 agents need a choice", "architect"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := onboardingStep(t, onboardingStatusFor(&StatusPayload{Agents: tc.agents, ACMMLevel: 3}, nil), OnboardingStepMethods)
			if got.Done != tc.done {
				t.Errorf("done = %v, want %v (reason %q)", got.Done, tc.done, got.Reason)
			}
			if !strings.Contains(got.Reason, tc.reason) {
				t.Errorf("reason = %q, want it to contain %q", got.Reason, tc.reason)
			}
			if got.Agent != tc.wantAgent {
				t.Errorf("agent = %q, want %q", got.Agent, tc.wantAgent)
			}
		})
	}

	// The standalone "models" step also returns the failing agent key and count.
	modelsStatus := onboardingStatusFor(&StatusPayload{
		Agents: []FrontendAgent{
			{Name: "guide", CLI: "claude", Model: "opus"},
			{Name: "architect", CLI: "copilot", Model: "auto"},
			{Name: "scanner", CLI: "claude"},
		},
	}, &config.Config{Dashboard: config.DashboardConfig{
		Onboarding: config.DashboardOnboardingConfig{RequiredSteps: []string{"models"}},
	}})
	modelsStep := onboardingStep(t, modelsStatus, "models")
	if modelsStep.Done || modelsStep.Agent != "architect" || !strings.Contains(modelsStep.Reason, "2 agents need a choice") {
		t.Errorf("models step = %+v, want agent=architect and '2 agents need a choice'", modelsStep)
	}
}

// --- Provisioning provenance: methods step ------------------------------

// A fresh hub-provisioned placeholder (on a reclaim clock) gets its
// method/model from the provisioning pack. The gate must not count them as an
// owner choice, while an owner pick (which stamps the operator owner) must
// finish the step.
func TestOnboardingStatus_MethodsStepProvisioningProvenance(t *testing.T) {
	t.Setenv(EnvProvisionedAt, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	t.Setenv(EnvReclaimDeadline, "")
	packBoth := FrontendAgent{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack}
	packBackend := FrontendAgent{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerOperator}
	packModel := FrontendAgent{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerPack}
	packBob := FrontendAgent{Name: "scanner", CLI: "bob", Model: "auto", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack}
	ownerBoth := FrontendAgent{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerOperator}
	specOwned := FrontendAgent{Name: "scanner", CLI: "codex", Model: "gpt-5", BackendOwner: config.FieldOwnerSpec, ModelOwner: config.FieldOwnerSpec}
	guideOwner := FrontendAgent{Name: "guide", CLI: "claude", Model: "claude-opus-4-6", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerOperator}
	archPack := FrontendAgent{Name: "architect", CLI: "copilot", Model: "claude-sonnet-4-6", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerPack}

	cases := []struct {
		name      string
		agents    []FrontendAgent
		done      bool
		reason    string
		wantAgent string
	}{
		{"pack owns method and model", []FrontendAgent{packBoth}, false, "provisioning pack", "scanner"},
		{"pack owns only method", []FrontendAgent{packBackend}, false, "provisioning pack", "scanner"},
		{"pack owns only model", []FrontendAgent{packModel}, false, "provisioning pack", "scanner"},
		{"pack-owned bob is still not an owner pick", []FrontendAgent{packBob}, false, "provisioning pack", "scanner"},
		{"multiple pack-owned agents report first and total", []FrontendAgent{guideOwner, archPack, packBoth}, false, "2 agents need a choice", "architect"},
		{"owner picked both", []FrontendAgent{ownerBoth}, true, "Every agent", ""},
		{"spec-supplied values are owner choices", []FrontendAgent{specOwned}, true, "Every agent", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := onboardingStep(t, onboardingStatusFor(&StatusPayload{Agents: tc.agents, ACMMLevel: 3}, nil), OnboardingStepMethods)
			if got.Done != tc.done {
				t.Errorf("done = %v, want %v (reason %q)", got.Done, tc.done, got.Reason)
			}
			if !strings.Contains(got.Reason, tc.reason) {
				t.Errorf("reason = %q, want it to contain %q", got.Reason, tc.reason)
			}
			if got.Agent != tc.wantAgent {
				t.Errorf("agent = %q, want %q", got.Agent, tc.wantAgent)
			}
		})
	}
}

// Established self-hosted hives have no reclaim deadline and routinely carry
// model_owner: pack / backend_owner: pack from initial ACMM pack apply (or
// clearing a model back to default). Upgrading must not re-open the gate on
// concrete pack-owned values, while genuinely unset methods/models still block.
// The logins step is out of scope for #23804 and keeps its own provenance rule.
func TestOnboardingStatus_PackOwnerWithoutReclaimDeadline(t *testing.T) {
	t.Setenv(EnvProvisionedAt, "")
	t.Setenv(EnvReclaimDeadline, "")
	agents := []FrontendAgent{
		{Name: "guide", CLI: "claude", Model: "claude-opus-4-6", State: "running", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerOperator},
		{Name: "architect", CLI: "copilot", Model: "claude-sonnet-4-6", State: "running", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerPack},
		{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", State: "running", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack},
		{Name: "bob", CLI: "bob", Model: "auto", State: "running", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack},
	}
	st := onboardingStatusFor(&StatusPayload{Agents: agents, ACMMLevel: 3}, nil)
	if m := onboardingStep(t, st, OnboardingStepMethods); !m.Done || m.Agent != "" {
		t.Errorf("methods = %+v, want done=true and empty agent", m)
	}
	// The owner-chosen running agent still proves a provider is signed in.
	if l := onboardingStep(t, st, OnboardingStepLogins); !l.Done {
		t.Errorf("logins = %+v, want the owner-chosen running agent to keep it done", l)
	}

	// A pack-owned agent that still lacks a concrete model still holds the gate.
	missingModel := []FrontendAgent{
		{Name: "guide", CLI: "claude", Model: "claude-opus-4-6", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerOperator},
		{Name: "architect", CLI: "copilot", Model: "auto", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack},
	}
	st2 := onboardingStatusFor(&StatusPayload{Agents: missingModel, ACMMLevel: 3}, nil)
	if m := onboardingStep(t, st2, OnboardingStepMethods); m.Done || m.Agent != "architect" {
		t.Errorf("missing concrete model with pack owner = %+v, want done=false and agent=architect", m)
	}
}

// An elapsed first-run window is no longer a reclaim clock: the hive is
// established, so pack-owned and legacy-unmarked values stay accepted just as
// they are on a self-hosted hive, while genuinely unset methods/models still
// hold the gate.
func TestOnboardingStatus_PackOwnerAfterReclaimWindow(t *testing.T) {
	t.Setenv(EnvProvisionedAt, time.Now().Add(-2*FirstTimeReclaimTTL).UTC().Format(time.RFC3339))
	t.Setenv(EnvReclaimDeadline, "")
	agents := []FrontendAgent{
		{Name: "guide", CLI: "claude", Model: "claude-opus-4-6", State: "running", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerOperator},
		{Name: "architect", CLI: "copilot", Model: "claude-sonnet-4-6", State: "running", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerPack},
		{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", State: "running", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack},
		{Name: "bob", CLI: "bob", Model: "auto", State: "running", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack},
	}
	st := onboardingStatusFor(&StatusPayload{Agents: agents, ACMMLevel: 3}, nil)
	if st.ReclaimDeadline == "" {
		t.Fatal("the expired deadline must still be rendered so the gate can say the setup window ended")
	}
	if !st.Done {
		t.Fatalf("pack-owned values must not hold the gate after the reclaim window: %+v", st.Steps)
	}
	if m := onboardingStep(t, st, OnboardingStepMethods); !m.Done || m.Agent != "" {
		t.Errorf("methods = %+v, want done=true and empty agent", m)
	}

	// A genuinely unset method/model still blocks an established hive.
	unset := []FrontendAgent{
		{Name: "guide", CLI: "claude", Model: "claude-opus-4-6", State: "running", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerOperator},
		{Name: "architect", CLI: "copilot", Model: "auto", State: "running", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack},
	}
	st2 := onboardingStatusFor(&StatusPayload{Agents: unset, ACMMLevel: 3}, nil)
	if m := onboardingStep(t, st2, OnboardingStepMethods); m.Done || m.Agent != "architect" {
		t.Errorf("unset model after the reclaim window = %+v, want done=false and agent=architect", m)
	}
}

// Legacy configs predate the owner marker. Their empty owner is treated as
// un-chosen only while the hive is still on its reclaim clock (a fresh,
// hub-provisioned placeholder); off the clock an existing hive keeps passing,
// so the gate stays clearable for hives provisioned before the marker.
func TestOnboardingStatus_LegacyOwnerMarkerBackCompat(t *testing.T) {
	legacy := FrontendAgent{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6"}

	t.Setenv(EnvReclaimDeadline, "")
	t.Setenv(EnvProvisionedAt, "")
	if got := onboardingStep(t, onboardingStatusFor(&StatusPayload{Agents: []FrontendAgent{legacy}, ACMMLevel: 3}, nil), OnboardingStepMethods); !got.Done {
		t.Errorf("empty owner off the reclaim clock must stay chosen: %+v", got)
	}

	t.Setenv(EnvProvisionedAt, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	if got := onboardingStep(t, onboardingStatusFor(&StatusPayload{Agents: []FrontendAgent{legacy}, ACMMLevel: 3}, nil), OnboardingStepMethods); got.Done {
		t.Errorf("empty owner on the reclaim clock must not count as chosen: %+v", got)
	}

	t.Setenv(EnvProvisionedAt, time.Now().Add(-2*FirstTimeReclaimTTL).UTC().Format(time.RFC3339))
	if got := onboardingStep(t, onboardingStatusFor(&StatusPayload{Agents: []FrontendAgent{legacy}, ACMMLevel: 3}, nil), OnboardingStepMethods); !got.Done {
		t.Errorf("empty owner after the reclaim clock must stay chosen: %+v", got)
	}
}

func TestReclaimClockActive(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		deadline string
		want     bool
	}{
		{"no deadline", "", false},
		{"invalid deadline", "not-a-time", false},
		{"window open", now.Add(time.Hour).Format(time.RFC3339), true},
		{"window ended", now.Add(-time.Minute).Format(time.RFC3339), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reclaimClockActive(tc.deadline, now); got != tc.want {
				t.Errorf("reclaimClockActive(%q) = %v, want %v", tc.deadline, got, tc.want)
			}
		})
	}
}

// --- Provisioning provenance: logins step -------------------------------

// A running agent the pack launched on a machine credential is NOT proof the
// owner signed in; an owner-established credential or an owner-chosen running
// agent is.
func TestOnboardingStatus_LoginsStepProvisioningProvenance(t *testing.T) {
	t.Setenv(EnvProvisionedAt, "")
	t.Setenv(EnvReclaimDeadline, "")
	packRunning := FrontendAgent{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", State: "running", BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack}
	packStoppedCreds := FrontendAgent{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", State: "stopped", AuthKnown: true, AuthAvailable: true, BackendOwner: config.FieldOwnerPack, ModelOwner: config.FieldOwnerPack}
	ownerRunning := FrontendAgent{Name: "scanner", CLI: "copilot", Model: "claude-sonnet-4-6", State: "running", BackendOwner: config.FieldOwnerOperator, ModelOwner: config.FieldOwnerOperator}

	cases := []struct {
		name         string
		status       *StatusPayload
		done         bool
		reasonSubstr string
	}{
		{"pack-launched running agent", &StatusPayload{Agents: []FrontendAgent{packRunning}}, false, "No model provider is signed in"},
		{"pack-provisioned credentials do not count", &StatusPayload{Agents: []FrontendAgent{packStoppedCreds}}, false, "No model provider is signed in"},
		{"owner-chosen running agent", &StatusPayload{Agents: []FrontendAgent{ownerRunning}}, true, "copilot"},
		{"explicit owner sign-in with a pack agent", &StatusPayload{Agents: []FrontendAgent{packRunning}, OwnerProviderLogins: []string{"copilot"}}, true, "owner sign-in"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := onboardingStep(t, onboardingStatusFor(tc.status, nil), OnboardingStepLogins)
			if got.Done != tc.done {
				t.Errorf("done = %v, want %v (reason %q)", got.Done, tc.done, got.Reason)
			}
			if !strings.Contains(got.Reason, tc.reasonSubstr) {
				t.Errorf("reason = %q, want it to contain %q", got.Reason, tc.reasonSubstr)
			}
		})
	}
}

// ownerProviderLogins reads explicit credential provenance: a dashboard
// Claude sign-in marker counts; a provisioned Copilot env token does not; a
// dashboard Copilot login does.
func TestOwnerProviderLogins(t *testing.T) {
	origTokenPath := claudeTokenFilePath
	t.Cleanup(func() { claudeTokenFilePath = origTokenPath })

	t.Run("claude dashboard sign-in marker", func(t *testing.T) {
		claudeTokenFilePath = filepath.Join(t.TempDir(), "claude-user-token")
		if err := os.WriteFile(claudeTokenFilePath, []byte("sk-ant-oat01-owner\n"), 0o600); err != nil {
			t.Fatalf("write marker: %v", err)
		}
		s := &Server{deps: &Dependencies{}}
		if got := s.ownerProviderLogins(); !containsString(got, "claude") {
			t.Errorf("ownerProviderLogins = %v, want claude", got)
		}
	})

	t.Run("provisioned copilot env token is not an owner login", func(t *testing.T) {
		claudeTokenFilePath = filepath.Join(t.TempDir(), "absent")
		rt := cruxtest.NewRecorder()
		rt.Copilot = "gho_provisioned"
		rt.CopilotSource = crux.CopilotTokenSourceEnv
		s := &Server{deps: &Dependencies{AgentMgr: rt}}
		if got := s.ownerProviderLogins(); containsString(got, "copilot") {
			t.Errorf("ownerProviderLogins = %v, provisioned env token must not count", got)
		}
	})

	t.Run("dashboard copilot login counts", func(t *testing.T) {
		claudeTokenFilePath = filepath.Join(t.TempDir(), "absent")
		rt := cruxtest.NewRecorder()
		rt.Copilot = "gho_owner_login"
		rt.CopilotSource = crux.CopilotTokenSourceDashboardLogin
		s := &Server{deps: &Dependencies{AgentMgr: rt}}
		if got := s.ownerProviderLogins(); !containsString(got, "copilot") {
			t.Errorf("ownerProviderLogins = %v, want copilot", got)
		}
	})
}

// --- Reclaim countdown --------------------------------------------------

func TestFirstTimeReclaimDeadline(t *testing.T) {
	const start = "2026-12-11T08:00:00Z"
	t.Setenv(EnvProvisionedAt, start)
	t.Setenv(EnvReclaimDeadline, "")
	var cfg config.DashboardOnboardingConfig
	got := onboardingStatusFor(&StatusPayload{}, &config.Config{Dashboard: config.DashboardConfig{Onboarding: cfg}}).ReclaimDeadline
	want := "2026-12-12T08:00:00Z" // exactly FirstTimeReclaimTTL (24h) later
	if got != want {
		t.Errorf("deadline = %q, want %q", got, want)
	}

	// An explicit deadline wins over provisioned-at.
	t.Setenv(EnvReclaimDeadline, "2026-12-13T00:00:00Z")
	got = onboardingStatusFor(&StatusPayload{}, nil).ReclaimDeadline
	if got != "2026-12-13T00:00:00Z" {
		t.Errorf("explicit deadline = %q", got)
	}

	// Invalid values fall through to absent, never to a guess.
	t.Setenv(EnvReclaimDeadline, "not-a-time")
	t.Setenv(EnvProvisionedAt, "")
	got = onboardingStatusFor(&StatusPayload{}, nil).ReclaimDeadline
	if got != "" {
		t.Errorf("invalid input produced a deadline: %q", got)
	}

	// The config value is authoritative for a hub-pushed deadline.
	got = onboardingStatusFor(&StatusPayload{}, &config.Config{Dashboard: config.DashboardConfig{
		Onboarding: config.DashboardOnboardingConfig{ReclaimDeadline: "2026-12-14T09:30:00Z"},
	}}).ReclaimDeadline
	if got != "2026-12-14T09:30:00Z" {
		t.Errorf("config deadline = %q", got)
	}

	// A payload field is the last fallback for a heartbeat-supplied stamp.
	t.Setenv(EnvReclaimDeadline, "")
	got = onboardingStatusFor(&StatusPayload{ReclaimDeadline: "2026-12-15T12:00:00Z"}, nil).ReclaimDeadline
	if got != "2026-12-15T12:00:00Z" {
		t.Errorf("payload deadline = %q", got)
	}
}

func TestFirstTimeReclaimDeadline_AbsentForSelfHosted(t *testing.T) {
	t.Setenv(EnvProvisionedAt, "")
	t.Setenv(EnvReclaimDeadline, "")
	got := onboardingStatusFor(&StatusPayload{}, nil)
	if got.ReclaimDeadline != "" {
		t.Errorf("self-hosted hive got a claim clock: %q", got.ReclaimDeadline)
	}
}

// --- Optional budget step ----------------------------------------------

func TestFirstTimeBudgetPresets(t *testing.T) {
	for level, want := range map[int]string{1: "small", 2: "small", 3: "medium", 4: "medium", 5: "large", 6: "large"} {
		presets := FirstTimeBudgetPresets(level)
		if len(presets) != 3 {
			t.Fatalf("L%d presets = %d, want 3", level, len(presets))
		}
		for _, p := range presets {
			if p.PeriodDays != FirstTimeBudgetPeriodDays {
				t.Errorf("L%d preset %s period = %d, want %d", level, p.ID, p.PeriodDays, FirstTimeBudgetPeriodDays)
			}
			if p.TotalTokens < configMinUsableBudgetTokensForTest {
				t.Errorf("L%d preset %s %d tokens is below the governor floor", level, p.ID, p.TotalTokens)
			}
			if p.Recommended != (p.ID == want) {
				t.Errorf("L%d preset %s recommended = %v, want %v", level, p.ID, p.Recommended, p.ID == want)
			}
		}
	}
}

// configMinUsableBudgetTokensForTest mirrors config.MinUsableBudgetTokens so
// the preset test fails if a preset would be refused as a unit mistake.
const configMinUsableBudgetTokensForTest int64 = 100_000

// The optional step is not a gate condition: it is absent from Steps and
// cannot affect Done.
func TestBudgetStepNeverAffectsGate(t *testing.T) {
	st := onboardingStatusFor(&StatusPayload{Agents: []FrontendAgent{signedInAgent()}}, nil)
	if !st.Done {
		t.Fatalf("all three conditions met but Done=false: %+v", st.Steps)
	}
	for _, s := range st.Steps {
		if s.ID == "budget" {
			t.Fatalf("budget leaked into required steps: %+v", st.Steps)
		}
	}
	if len(st.BudgetPresets) == 0 {
		t.Error("optional budget presets were not offered")
	}
}

// The gate switch turns the first-time skin off: nothing is required.
func TestOnboardingStatus_GateDisabled(t *testing.T) {
	off := false
	st := onboardingStatusFor(&StatusPayload{}, &config.Config{Dashboard: config.DashboardConfig{
		Onboarding: config.DashboardOnboardingConfig{Gate: &off},
	}})
	if !st.Done {
		t.Errorf("gate disabled but Done=false: %+v", st)
	}
	if len(st.Steps) != 0 {
		t.Errorf("gate disabled but steps remain: %+v", st.Steps)
	}
}

// Selecting a budget preset writes exactly the governor.budget values the
// preset advertises, through the existing owner-only API.
func TestBudgetPresetWritesGovernorConfig(t *testing.T) {
	s := govServer(t)
	preset := FirstTimeBudgetPresets(4)[1] // medium
	// criticalPct is sent explicitly because the test fixture builds its
	// config without the production defaults (config.Defaults sets 90); the
	// budget PUT validates the effective post-update values.
	rec := doPut(s, "/api/config/governor/budget", map[string]any{
		"totalTokens": preset.TotalTokens,
		"periodDays":  preset.PeriodDays,
		"criticalPct": 90,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT budget = %d: %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Governor.Budget.TotalTokens; got != preset.TotalTokens {
		t.Errorf("stored total_tokens = %d, want %d", got, preset.TotalTokens)
	}
	if got := s.deps.Config.Governor.Budget.PeriodDays; got != preset.PeriodDays {
		t.Errorf("stored period_days = %d, want %d", got, preset.PeriodDays)
	}
}

// Budget editing stays owner-only: a read-only identity is refused.
func TestBudgetPresetOwnerOnly(t *testing.T) {
	s := govServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/config/governor/budget", strings.NewReader(`{"totalTokens":5000000,"periodDays":7}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-User", "reader")
	req.Header.Set("X-Hive-Role", config.RoleRead)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("read-only budget write = %d, want 403: %s", rec.Code, rec.Body.String())
	}
}
