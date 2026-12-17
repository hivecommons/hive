package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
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

// The Governor -> Hub exception panel (#24114) reads the owner-authenticated
// contributor list, not the public fleet snapshot. Pin the data it needs: the
// exception travels on its contributor with its models, effort, expiry, note
// and grant provenance, and the same payload carries the per-PR rows the
// panel counts for its short test reading. The public fleet response is
// covered by TestModelExceptionAPIAndFleetPrivacy above.
func TestModelExceptionGovernorViewContract(t *testing.T) {
	setupContributeEnv(t)
	now := time.Now().UTC()
	granted := now.Add(-2 * time.Hour)
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "alice", ContributorID: "c-alice", TrustTier: "contributor",
		ModelException: &ContributorModelException{
			Models: []string{"gpt-x*"}, MinReasoningEffort: "low",
			ExpiresAt: now.Add(48 * time.Hour), Note: "testing gpt-x",
			GrantedBy: "owner", GrantedAt: granted,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "bob", ContributorID: "c-bob", TrustTier: "contributor"}); err != nil {
		t.Fatal(err)
	}
	// A deliberate no-expiry grant has a zero ExpiresAt, which encoding/json
	// emits as the year-1 sentinel even with omitempty. The Hub panel treats
	// anything before 2000 as "no expiry"; pin the sentinel it must handle.
	if err := saveContributorProfile(&ContributorProfile{
		GitHubUsername: "carol", ContributorID: "c-carol", TrustTier: "contributor",
		ModelException: &ContributorModelException{Models: []string{"gpt-y"}, GrantedBy: "owner", GrantedAt: granted},
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := apiServer(t)
	l := s.clankerLedger()
	l.NoteGrab("alice", "acme/widget", 7, granted.Add(time.Minute))
	if !l.LinkPR("alice", "acme/widget", 7, "https://github.com/acme/widget/pull/9", granted.Add(time.Minute), now) {
		t.Fatal("PR link not recorded")
	}
	l.Resolve("acme/widget", 9, clankerPRStateMerged, now)

	rec := doGet(s, "/api/contributors")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET contributors: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Contributors []ContributorProfile         `json:"contributors"`
		ClankerStats map[string]ClankerStatsEntry `json:"clanker_stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	byLogin := map[string]ContributorProfile{}
	for _, p := range resp.Contributors {
		byLogin[strings.ToLower(p.GitHubUsername)] = p
	}
	alice, ok := byLogin["alice"]
	if !ok {
		t.Fatal("alice missing from the contributor list")
	}
	ex := alice.ModelException
	if ex == nil {
		t.Fatal("alice's exception missing from the Governor view payload")
	}
	if len(ex.Models) != 1 || ex.Models[0] != "gpt-x*" || ex.MinReasoningEffort != "low" ||
		ex.Note != "testing gpt-x" || ex.GrantedBy != "owner" || ex.ExpiresAt.IsZero() || ex.GrantedAt.IsZero() {
		t.Fatalf("exception did not round-trip: %+v", ex)
	}
	if bob := byLogin["bob"]; bob.ModelException != nil {
		t.Fatalf("bob has an exception: %+v", bob.ModelException)
	}
	carol := byLogin["carol"]
	if carol.ModelException == nil || !carol.ModelException.ExpiresAt.IsZero() {
		t.Fatalf("carol's no-expiry exception did not round-trip: %+v", carol.ModelException)
	}
	// The wire form of that zero time is the year-1 sentinel, not an omitted
	// field; the panel's hubExceptionExpiry guard depends on this shape.
	rec = doGet(s, "/api/contributors/c-carol")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"expires_at":"0001-01-01T00:00:00Z"`) {
		t.Fatalf("no-expiry wire shape changed: %d %s", rec.Code, rec.Body.String())
	}
	entry := resp.ClankerStats["alice"]
	if len(entry.PRs) != 1 || entry.PRs[0].State != clankerPRStateMerged || entry.PRs[0].GrabbedAt == "" {
		t.Fatalf("the result summary has no per-PR rows to count: %+v", entry.PRs)
	}
}

// Pin the Governor -> Hub exception controls in the shipped shell: the panel
// is rendered on the Hub tab, it reads the contributor list and writes the
// existing exception routes, and the generated bundle carries all of it.
func TestGovernorHubModelExceptionPanelWiring(t *testing.T) {
	src, err := os.ReadFile("static-src/js/config-hub.js")
	if err != nil {
		t.Fatal(err)
	}
	hub := string(src)
	for _, want := range []string{
		"hub-model-exceptions",
		"loadModelExceptions",
		"grantModelException",
		"removeModelException",
		"/api/contributors'",
		"/model-exception",
		"no_expiry",
		"rework_ci",
		"hubExceptionExpiry",
	} {
		if !strings.Contains(hub, want) {
			t.Errorf("config-hub.js lacks %q", want)
		}
	}
	tabs, err := os.ReadFile("static-src/js/config-tabs.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tabs), "loadModelExceptions()") {
		t.Error("the Hub tab never loads the exception panel")
	}
	bundle, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bundle), "hub-model-exceptions") {
		t.Error("the shipped dashboard bundle lacks the exception panel; run make dashboard-gen")
	}
}

func TestModelExceptionMatchesBareModelName(t *testing.T) {
	hub := exceptionHub(t)
	a := &ContributorProfile{GitHubUsername: "a", TrustTier: "contributor", ModelException: &ContributorModelException{
		Models: []string{"/^qwen4-35b-a3b/"}, ExpiresAt: time.Now().Add(time.Hour)}}
	if ok, _ := hub.checkModelAllowedFor(a, "lemonade/Qwen4-35B-A3B-GGUF-UD-Q5_K_XL"); !ok {
		t.Error("exception should admit a provider-prefixed relay by its bare name")
	}
}

func TestModelExceptionAPIConditionalWrites(t *testing.T) {
	setupContributeEnv(t)
	if err := saveContributorProfile(&ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice"}); err != nil {
		t.Fatal(err)
	}
	s, _ := apiServer(t)
	do := func(method, body, match string, owner bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/contributors/alice/model-exception", strings.NewReader(body))
		if owner {
			req.Header.Set("X-Hive-Role", "owner")
			req.Header.Set(ownerRoleVerifiedHeader, "true")
		}
		req.Header.Set("If-Match", match)
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := do(http.MethodGet, "", "", false); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner state read returned %d", rec.Code)
	}
	get := do(http.MethodGet, "", "", true)
	before := get.Header().Get("ETag")
	if get.Code != http.StatusOK || before == "" {
		t.Fatalf("initial state = %d, ETag = %q", get.Code, before)
	}
	if rec := do(http.MethodPut, `{"models":["gpt-x"]}`, before, true); rec.Code != http.StatusOK {
		t.Fatalf("grant returned %d: %s", rec.Code, rec.Body)
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if rec := do(method, `{"models":["gpt-y"]}`, before, true); rec.Code != http.StatusPreconditionFailed {
			t.Fatalf("stale %s returned %d: %s", method, rec.Code, rec.Body)
		}
	}
	get = do(http.MethodGet, "", "", true)
	after := get.Header().Get("ETag")
	if get.Code != http.StatusOK || after == "" || after == before || !strings.Contains(get.Body.String(), "gpt-x") {
		t.Fatalf("grant state = %d %s, ETag = %q", get.Code, get.Body, after)
	}
	if rec := do(http.MethodDelete, "", after, true); rec.Code != http.StatusOK {
		t.Fatalf("clear returned %d: %s", rec.Code, rec.Body)
	}
	if rec := do(http.MethodDelete, "", after, true); rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale clear returned %d: %s", rec.Code, rec.Body)
	}
}
