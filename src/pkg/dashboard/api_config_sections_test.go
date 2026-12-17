package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Tests for the three top-level config sections whose handlers had zero
// coverage: auto-merge (api_config_automerge.go), escalation
// (api_escalation.go) and review (api_config_review.go). Each section follows
// the same governor-config contract: owner-gated writes, "only what you send
// is changed" pointer semantics, and validate-before-mutate.

// doGetNoRole issues a GET with no role headers at all, for owner-gate
// negative checks on read endpoints.
func doGetNoRole(s *Server, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	s.mux.ServeHTTP(rec, req)
	return rec
}

// doPutNoRole issues a PUT with no role headers at all (unlike doPutRaw /
// doPutRawCovD, which both mark the request as a verified owner), for
// owner-gate negative checks on write endpoints.
func doPutNoRole(s *Server, path, raw string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, path, bytes.NewBufferString(raw))
	req.Header.Set("Content-Type", "application/json")
	s.mux.ServeHTTP(rec, req)
	return rec
}

// --- auto-merge -------------------------------------------------------------

func TestAutoMergeGet_OwnerSeesDefaults(t *testing.T) {
	s := covApiServer(t)
	rec := doOwnerGet(s, "/api/config/auto-merge")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET auto-merge: expected 200, got %d", rec.Code)
	}
	var body struct {
		SelfAuthored    bool     `json:"self_authored"`
		SelfAuthoredSet bool     `json:"self_authored_set"`
		MaxMerges       int      `json:"max_merges"`
		RequiredChecks  []string `json:"required_checks"`
		TrustedAuthors  struct {
			Enabled                 bool     `json:"enabled"`
			Repos                   []string `json:"repos"`
			RequireRole             string   `json:"require_role"`
			RequireGitHubPermission bool     `json:"require_github_permission"`
			ExcludeLabels           []string `json:"exclude_labels"`
			Roles                   []string `json:"roles"`
		} `json:"trusted_authors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// nil SelfAuthored resolves to the effective default (enabled) with the
	// explicit-choice marker unset.
	if !body.SelfAuthored || body.SelfAuthoredSet {
		t.Fatalf("default tri-state wrong: self_authored=%v set=%v", body.SelfAuthored, body.SelfAuthoredSet)
	}
	if body.TrustedAuthors.Enabled || body.TrustedAuthors.RequireRole != config.RoleMerger || !body.TrustedAuthors.RequireGitHubPermission {
		t.Fatalf("trusted_author defaults wrong: %+v", body.TrustedAuthors)
	}
	if strings.Join(body.TrustedAuthors.ExcludeLabels, ",") != "hold,do-not-merge,needs-human,needs-e2e" {
		t.Fatalf("trusted_author default labels wrong: %v", body.TrustedAuthors.ExcludeLabels)
	}
	if strings.Join(body.TrustedAuthors.Roles, ",") != "merger,owner" {
		t.Fatalf("trusted_author roles wrong: %v", body.TrustedAuthors.Roles)
	}
}

func TestAutoMergeGet_RejectsNonOwner(t *testing.T) {
	s := covApiServer(t)
	if rec := doGetNoRole(s, "/api/config/auto-merge"); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated GET auto-merge: expected 403, got %d", rec.Code)
	}
}

func TestAutoMergePut_ValidatesAndApplies(t *testing.T) {
	s := covApiServer(t)

	// Malformed body → 400.
	if rec := doPutRaw(s, "/api/config/auto-merge", "{nope"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body: expected 400, got %d", rec.Code)
	}
	// Negative max_merges must be refused BEFORE mutating.
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"max_merges": -1}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative max_merges: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.AutoMerge.MaxMerges != 0 {
		t.Fatalf("rejected write still mutated max_merges: %d", s.deps.Config.AutoMerge.MaxMerges)
	}

	// Valid write applies every provided field; required_checks entries are
	// trimmed and blanks dropped.
	trustedPermission := false
	rec := doPut(s, "/api/config/auto-merge", map[string]any{
		"self_authored":          false,
		"max_merges":             3,
		"required_checks":        []string{"  ci/test  ", "", "lint"},
		"allow_unprotected_base": []string{" repo-one ", ""},
		"no_ci_ok":               []string{" docs-only "},
		"trusted_authors": map[string]any{
			"enabled":                   true,
			"repos":                     []string{" hive ", "", "docs"},
			"require_role":              " OWNER ",
			"require_github_permission": trustedPermission,
			"exclude_labels":            []string{" hold ", "needs-human"},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid put: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	am := s.deps.Config.AutoMerge
	if am.SelfAuthored == nil || *am.SelfAuthored {
		t.Fatalf("self_authored not applied: %+v", am.SelfAuthored)
	}
	if am.MaxMerges != 3 {
		t.Fatalf("max_merges not applied: %d", am.MaxMerges)
	}
	if len(am.RequiredChecks) != 2 || am.RequiredChecks[0] != "ci/test" || am.RequiredChecks[1] != "lint" {
		t.Fatalf("required_checks not normalized: %v", am.RequiredChecks)
	}
	if len(am.AllowUnprotectedBase) != 1 || am.AllowUnprotectedBase[0] != "repo-one" {
		t.Fatalf("allow_unprotected_base not normalized: %v", am.AllowUnprotectedBase)
	}
	if len(am.NoCIOK) != 1 || am.NoCIOK[0] != "docs-only" {
		t.Fatalf("no_ci_ok not normalized: %v", am.NoCIOK)
	}
	if !am.TrustedAuthors.Enabled || am.TrustedAuthors.RequireRole != config.RoleOwner {
		t.Fatalf("trusted_authors role/enabled not applied: %+v", am.TrustedAuthors)
	}
	if am.TrustedAuthors.RequireGitHubPermission == nil || *am.TrustedAuthors.RequireGitHubPermission {
		t.Fatalf("trusted_authors permission not applied: %+v", am.TrustedAuthors.RequireGitHubPermission)
	}
	if strings.Join(am.TrustedAuthors.Repos, ",") != "hive,docs" {
		t.Fatalf("trusted_authors repos not normalized: %v", am.TrustedAuthors.Repos)
	}
	if strings.Join(am.TrustedAuthors.ExcludeLabels, ",") != "hold,needs-human" {
		t.Fatalf("trusted_authors labels not normalized: %v", am.TrustedAuthors.ExcludeLabels)
	}
	rec = doOwnerGet(s, "/api/config/auto-merge")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after put: expected 200, got %d", rec.Code)
	}
	var roundTrip struct {
		AllowUnprotectedBase []string `json:"allow_unprotected_base"`
		NoCIOK               []string `json:"no_ci_ok"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &roundTrip); err != nil {
		t.Fatalf("decode round-trip: %v", err)
	}
	if len(roundTrip.AllowUnprotectedBase) != 1 || roundTrip.AllowUnprotectedBase[0] != "repo-one" {
		t.Fatalf("deprecated allow_unprotected_base did not round-trip: %v", roundTrip.AllowUnprotectedBase)
	}
	if len(roundTrip.NoCIOK) != 1 || roundTrip.NoCIOK[0] != "docs-only" {
		t.Fatalf("no_ci_ok did not round-trip: %v", roundTrip.NoCIOK)
	}

	// Absent keys leave settings untouched (pointer semantics).
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("empty put: expected 200, got %d", rec.Code)
	}
	if s.deps.Config.AutoMerge.MaxMerges != 3 || len(s.deps.Config.AutoMerge.RequiredChecks) != 2 || len(s.deps.Config.AutoMerge.NoCIOK) != 1 {
		t.Fatalf("empty put mutated config: %+v", s.deps.Config.AutoMerge)
	}
}

func TestAutoMergePut_TrustedAuthorsValidation(t *testing.T) {
	s := covApiServer(t)
	valid := map[string]any{
		"trusted_authors": map[string]any{
			"enabled":                   true,
			"require_role":              config.RoleOwner,
			"require_github_permission": true,
			"exclude_labels":            []string{"hold"},
		},
	}
	if rec := doPut(s, "/api/config/auto-merge", valid); rec.Code != http.StatusOK {
		t.Fatalf("valid trusted_authors: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.AutoMerge.TrustedAuthors.Enabled {
		t.Fatal("valid trusted_authors write did not apply")
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"trusted_authors": map[string]any{"require_role": "read"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid trusted_authors role: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.AutoMerge.TrustedAuthors.RequireRole != config.RoleOwner {
		t.Fatalf("invalid role write mutated config: %+v", s.deps.Config.AutoMerge.TrustedAuthors)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"trusted_authors": map[string]any{"exclude_labels": []string{"hold", " "}}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank trusted_authors label: expected 400, got %d", rec.Code)
	}
	if strings.Join(s.deps.Config.AutoMerge.TrustedAuthors.ExcludeLabels, ",") != "hold" {
		t.Fatalf("invalid label write mutated config: %+v", s.deps.Config.AutoMerge.TrustedAuthors.ExcludeLabels)
	}
}

func TestAutoMergePut_RejectsNonOwner(t *testing.T) {
	s := covApiServer(t)
	if rec := doPutNoRole(s, "/api/config/auto-merge", `{"max_merges":9}`); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated PUT auto-merge: expected 403, got %d", rec.Code)
	}
	if s.deps.Config.AutoMerge.MaxMerges == 9 {
		t.Fatal("refused write still mutated auto_merge config")
	}
}

// --- escalation ---------------------------------------------------------------

func TestEscalationGetPut_RoundTrip(t *testing.T) {
	s := covApiServer(t)

	rec := doOwnerGet(s, "/api/config/escalation")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET escalation: expected 200, got %d", rec.Code)
	}
	var got struct {
		Disabled           bool `json:"disabled"`
		Threshold          int  `json:"threshold"`
		EffectiveThreshold int  `json:"effective_threshold"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// The breaker is opt-out: zero-value config must present as enabled with a
	// non-zero resolved threshold.
	if got.Disabled || got.EffectiveThreshold <= 0 {
		t.Fatalf("zero-value escalation defaults wrong: %+v", got)
	}

	// Malformed body → 400; negative threshold → 400 without mutating.
	if rec := doPutRaw(s, "/api/config/escalation", "{nope"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body: expected 400, got %d", rec.Code)
	}
	if rec := doPut(s, "/api/config/escalation", map[string]any{"threshold": -2}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative threshold: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.Escalation.Threshold != 0 {
		t.Fatalf("rejected write still mutated threshold: %d", s.deps.Config.Escalation.Threshold)
	}

	// Valid write applies and echoes the updated section.
	rec = doPut(s, "/api/config/escalation", map[string]any{"disabled": true, "threshold": 7})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid put: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Escalation.Disabled || s.deps.Config.Escalation.Threshold != 7 {
		t.Fatalf("put not applied: %+v", s.deps.Config.Escalation)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !got.Disabled || got.Threshold != 7 || got.EffectiveThreshold != 7 {
		t.Fatalf("response did not echo update: %+v", got)
	}

	// Absent keys leave settings untouched.
	if rec := doPut(s, "/api/config/escalation", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("empty put: expected 200, got %d", rec.Code)
	}
	if !s.deps.Config.Escalation.Disabled || s.deps.Config.Escalation.Threshold != 7 {
		t.Fatalf("empty put mutated config: %+v", s.deps.Config.Escalation)
	}
}

func TestEscalationOwnerGate(t *testing.T) {
	s := covApiServer(t)
	if rec := doGetNoRole(s, "/api/config/escalation"); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated GET escalation: expected 403, got %d", rec.Code)
	}
	if rec := doPutNoRole(s, "/api/config/escalation", `{"disabled":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated PUT escalation: expected 403, got %d", rec.Code)
	}
	if s.deps.Config.Escalation.Disabled {
		t.Fatal("refused write still disabled the escalation breaker")
	}
}

// --- review -------------------------------------------------------------------

func TestReviewConfigGet_ReturnsSection(t *testing.T) {
	s := covApiServer(t)
	rec := doGetNoRole(s, "/api/config/review")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET review: expected 200, got %d", rec.Code)
	}
	var got struct {
		RequireApproval bool `json:"require_approval"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.RequireApproval {
		t.Fatal("zero-value review config must not require approval")
	}
}

// review.shadow (hivecommons/hive#12104) round-trips through the review GET
// and has a Settings toggle that stages into the review section like
// require_approval does.
func TestReviewConfigShadow_SettingsParity(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Review.Shadow = true
	rec := doGetNoRole(s, "/api/config/review")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET review: expected 200, got %d", rec.Code)
	}
	var got struct {
		Shadow bool `json:"shadow"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !got.Shadow {
		t.Fatalf("GET review did not surface shadow: %s", rec.Body.String())
	}

	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	for _, want := range []string{
		`data-action="toggleConfigSwitch" data-section="review" data-key="shadow"`,
		`${rv.shadow ? 'on' : ''}`,
		"Shadow-evaluate the review gate (record only)",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing review.shadow toggle piece %q", want)
		}
	}
}

func TestReviewConfigPut_ValidatesAndApplies(t *testing.T) {
	s := covApiServer(t)

	if rec := doPutRaw(s, "/api/config/review", "{nope"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad body: expected 400, got %d", rec.Code)
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"max_parallel_reviews": -1}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative max_parallel_reviews: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.Review.MaxParallelReviews != 0 {
		t.Fatalf("rejected write still mutated config: %d", s.deps.Config.Review.MaxParallelReviews)
	}

	rec := doPut(s, "/api/config/review", map[string]any{
		"require_approval":     true,
		"shadow":               true,
		"fan_out":              true,
		"max_parallel_reviews": 2,
		"reviewer_agents":      []string{" rev-a ", "", "rev-b"},
		"fixer_agent":          "  fixer  ",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid put: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rv := s.deps.Config.Review
	if !rv.RequireApproval || !rv.Shadow || !rv.FanOut || rv.MaxParallelReviews != 2 {
		t.Fatalf("scalars not applied: %+v", rv)
	}
	if len(rv.ReviewerAgents) != 2 || rv.ReviewerAgents[0] != "rev-a" || rv.ReviewerAgents[1] != "rev-b" {
		t.Fatalf("reviewer_agents not normalized: %v", rv.ReviewerAgents)
	}
	if rv.FixerAgent != "fixer" {
		t.Fatalf("fixer_agent not trimmed: %q", rv.FixerAgent)
	}

	// Absent keys leave settings untouched.
	if rec := doPut(s, "/api/config/review", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("empty put: expected 200, got %d", rec.Code)
	}
	if !s.deps.Config.Review.RequireApproval || !s.deps.Config.Review.Shadow || s.deps.Config.Review.MaxParallelReviews != 2 {
		t.Fatalf("empty put mutated config: %+v", s.deps.Config.Review)
	}
}

func TestReviewConfigPut_MaxPerspectivesPerPR(t *testing.T) {
	s := covApiServer(t)

	if rec := doPut(s, "/api/config/review", map[string]any{"max_perspectives_per_pr": -1}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative max_perspectives_per_pr: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.Review.MaxPerspectivesPerPR != 0 {
		t.Fatalf("rejected write still mutated config: %d", s.deps.Config.Review.MaxPerspectivesPerPR)
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"max_perspectives_per_pr": 1}); rec.Code != http.StatusOK {
		t.Fatalf("valid put: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Review.MaxPerspectivesPerPR != 1 {
		t.Fatalf("cap not applied: %d", s.deps.Config.Review.MaxPerspectivesPerPR)
	}

	// Absent key leaves the cap untouched; an explicit 0 clears it back to
	// "no cap", which is the documented way to turn the cap off.
	if rec := doPut(s, "/api/config/review", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("empty put: expected 200, got %d", rec.Code)
	}
	if s.deps.Config.Review.MaxPerspectivesPerPR != 1 {
		t.Fatalf("empty put mutated the cap: %d", s.deps.Config.Review.MaxPerspectivesPerPR)
	}
	if rec := doPut(s, "/api/config/review", map[string]any{"max_perspectives_per_pr": 0}); rec.Code != http.StatusOK {
		t.Fatalf("clearing put: expected 200, got %d", rec.Code)
	}
	if s.deps.Config.Review.MaxPerspectivesPerPR != 0 {
		t.Fatalf("cap not cleared: %d", s.deps.Config.Review.MaxPerspectivesPerPR)
	}
}

func TestReviewConfigPut_Recommendations(t *testing.T) {
	s := covApiServer(t)

	// A label list configured in hive.yaml has no control in the Features
	// dialog, so the browser omits it. It must survive a toggle from the UI.
	s.deps.Config.Review.Recommendations.Labels = []string{"triage"}

	if rec := doPut(s, "/api/config/review", map[string]any{
		"recommendations": map[string]any{
			"enabled":           true,
			"repos":             []string{" owner/one ", "", "owner/two"},
			"min_ready_to_open": 2,
		},
	}); rec.Code != http.StatusOK {
		t.Fatalf("valid put: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got := s.deps.Config.Review.Recommendations
	if !got.Enabled {
		t.Fatal("recommendations not enabled")
	}
	if len(got.Repos) != 2 || got.Repos[0] != "owner/one" || got.Repos[1] != "owner/two" {
		t.Fatalf("repos not normalized: %v", got.Repos)
	}
	if got.MinReadyToOpen != 2 {
		t.Fatalf("min_ready_to_open not applied: %d", got.MinReadyToOpen)
	}
	if len(got.Labels) != 1 || got.Labels[0] != "triage" {
		t.Fatalf("labels erased by a dialog that cannot set them: %v", got.Labels)
	}

	// Absent key leaves the whole block untouched.
	if rec := doPut(s, "/api/config/review", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("empty put: expected 200, got %d", rec.Code)
	}
	if !s.deps.Config.Review.Recommendations.Enabled {
		t.Fatal("empty put disabled recommendations")
	}

	// Turning it back off is an explicit false, not an absent key.
	if rec := doPut(s, "/api/config/review", map[string]any{
		"recommendations": map[string]any{"enabled": false},
	}); rec.Code != http.StatusOK {
		t.Fatalf("disabling put: expected 200, got %d", rec.Code)
	}
	if s.deps.Config.Review.Recommendations.Enabled {
		t.Fatal("recommendations not disabled")
	}
}

func TestReviewConfigPut_RejectsNonOwner(t *testing.T) {
	s := covApiServer(t)
	if rec := doPutNoRole(s, "/api/config/review", `{"require_approval":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated PUT review: expected 403, got %d", rec.Code)
	}
	if s.deps.Config.Review.RequireApproval {
		t.Fatal("refused write still flipped require_approval")
	}
}

// TestReviewConfigPut_FixHumanPRs covers the owner-only push grant
// (hivecommons/hive#8421): it is stored as the explicit value sent — true or
// false — so the upgrade migration never decides it again, an absent key
// leaves it alone, and a request without the owner role cannot flip it.
func TestReviewConfigPut_FixHumanPRs(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.Review.FixHumanPRs != nil {
		t.Fatalf("fresh config must have fix_human_prs unset: %+v", s.deps.Config.Review)
	}

	if rec := doPutNoRole(s, "/api/config/review", `{"fix_human_prs":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated PUT fix_human_prs: expected 403, got %d", rec.Code)
	}
	if s.deps.Config.Review.FixHumanPRs != nil {
		t.Fatal("refused write still set fix_human_prs")
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"fix_human_prs": true}); rec.Code != http.StatusOK {
		t.Fatalf("PUT fix_human_prs=true: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Review.FixHumanPRsEnabled() {
		t.Fatalf("fix_human_prs=true not applied: %+v", s.deps.Config.Review)
	}
	if s.deps.Config.Review.AllAuthors {
		t.Fatal("granting the push must not turn all_authors on")
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"all_authors": true}); rec.Code != http.StatusOK {
		t.Fatalf("PUT without the key: expected 200, got %d", rec.Code)
	}
	if !s.deps.Config.Review.FixHumanPRsEnabled() {
		t.Fatal("absent fix_human_prs key changed the stored value")
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"fix_human_prs": false}); rec.Code != http.StatusOK {
		t.Fatalf("PUT fix_human_prs=false: expected 200, got %d", rec.Code)
	}
	if s.deps.Config.Review.FixHumanPRs == nil || *s.deps.Config.Review.FixHumanPRs {
		t.Fatalf("fix_human_prs=false must be stored as an explicit false, got %+v", s.deps.Config.Review.FixHumanPRs)
	}

	rec := doGetNoRole(s, "/api/config/review")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"fix_human_prs":false`) {
		t.Fatalf("GET review must expose the explicit value: %d %s", rec.Code, rec.Body.String())
	}
}

// The perspective set is validated by the same resolver the hive loads it
// with, so what the dialog accepts is exactly what will run. A typo must be a
// 400 with the offending name, not a silently dropped perspective.
func TestReviewConfigPut_Perspectives(t *testing.T) {
	s := covApiServer(t)

	rec := doPut(s, "/api/config/review", map[string]any{"perspectives": []string{"correctness", "sekurity"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "sekurity") {
		t.Fatalf("typo: expected 400 naming it, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(s.deps.Config.Review.Perspectives) != 0 {
		t.Fatalf("rejected write mutated config: %v", s.deps.Config.Review.Perspectives)
	}

	// A hive-defined perspective is only valid alongside its prompt.
	if rec := doPut(s, "/api/config/review", map[string]any{"perspectives": []string{"api-compat"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("custom without prompt: expected 400, got %d", rec.Code)
	}
	rec = doPut(s, "/api/config/review", map[string]any{
		"perspectives":          []string{" Security ", "api-compat"},
		"perspective_prompts":   map[string]string{"api-compat": "public API breakage", "style": "  "},
		"combined_perspectives": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid put: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rv := s.deps.Config.Review
	if len(rv.Perspectives) != 2 || rv.Perspectives[0] != "security" || rv.Perspectives[1] != "api-compat" {
		t.Fatalf("perspectives = %v", rv.Perspectives)
	}
	if rv.PerspectivePrompts["api-compat"] != "public API breakage" {
		t.Fatalf("prompts = %v", rv.PerspectivePrompts)
	}
	if _, ok := rv.PerspectivePrompts["style"]; ok {
		t.Fatal("blank prompt stored instead of dropped")
	}
	if !rv.CombinedPerspectives {
		t.Fatal("combined_perspectives not applied")
	}

	// Removing the prompt from under a selected custom perspective is refused:
	// the pair must stay valid.
	if rec := doPut(s, "/api/config/review", map[string]any{"perspective_prompts": map[string]string{}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("orphaning api-compat: expected 400, got %d", rec.Code)
	}

	// Absent keys leave everything untouched.
	if rec := doPut(s, "/api/config/review", map[string]any{}); rec.Code != http.StatusOK {
		t.Fatalf("empty put: %d", rec.Code)
	}
	if len(s.deps.Config.Review.Perspectives) != 2 || !s.deps.Config.Review.CombinedPerspectives {
		t.Fatalf("empty put mutated config: %+v", s.deps.Config.Review)
	}
}

// The revisit lane's two switches are writable through the API, a malformed
// cutoff is refused before it reaches config, and the write is pushed into
// whatever caches review settings at boot instead of waiting for a restart.
func TestReviewConfigPut_Revise(t *testing.T) {
	s := covApiServer(t)
	var applied []config.ReviewConfig
	s.deps.ReviewConfigApplied = func(rc config.ReviewConfig) { applied = append(applied, rc) }

	rec := doPut(s, "/api/config/review", map[string]any{"revise_verdicts_before": "yesterday"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "RFC 3339") {
		t.Fatalf("bad cutoff: expected 400 naming the format, got %d: %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Review.ReviseVerdictsBefore != "" || len(applied) != 0 {
		t.Fatalf("rejected write leaked: cutoff=%q applied=%d", s.deps.Config.Review.ReviseVerdictsBefore, len(applied))
	}

	rec = doPut(s, "/api/config/review", map[string]any{
		"revise_repos":           []string{" o/r ", "", "o/s"},
		"revise_verdicts_before": "2026-09-19T14:00:00Z",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid put: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rv := s.deps.Config.Review
	if len(rv.ReviseRepos) != 2 || rv.ReviseRepos[0] != "o/r" || rv.ReviseRepos[1] != "o/s" {
		t.Fatalf("revise_repos = %v", rv.ReviseRepos)
	}
	if rv.ReviseVerdictsBefore != "2026-09-19T14:00:00Z" {
		t.Fatalf("cutoff = %q", rv.ReviseVerdictsBefore)
	}
	if len(applied) != 1 || len(applied[0].ReviseRepos) != 2 {
		t.Fatalf("hook not called with the new config: %+v", applied)
	}

	// Empty cutoff clears the pilot; an omitted key leaves it alone.
	doPut(s, "/api/config/review", map[string]any{"combined_perspectives": true})
	if s.deps.Config.Review.ReviseVerdictsBefore == "" {
		t.Fatal("omitted key cleared the cutoff")
	}
	doPut(s, "/api/config/review", map[string]any{"revise_verdicts_before": ""})
	if s.deps.Config.Review.ReviseVerdictsBefore != "" {
		t.Fatal("empty cutoff did not clear")
	}
}

func TestAutoMergeGet_ContributorLaneDefaults(t *testing.T) {
	s := covApiServer(t)
	rec := doOwnerGet(s, "/api/config/auto-merge")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET auto-merge: expected 200, got %d", rec.Code)
	}
	var body struct {
		ContributorLane struct {
			Enabled                bool     `json:"enabled"`
			SoakMinutes            int      `json:"soak_minutes"`
			RequireReviewerVerdict bool     `json:"require_reviewer_verdict"`
			Repos                  []string `json:"repos"`
			ExcludeLabels          []string `json:"exclude_labels"`
			RequireTiers           []string `json:"require_tiers"`
			RegistryTiers          bool     `json:"registry_tiers_sufficient"`
			AutoPromotionScope     string   `json:"auto_promotion_scope"`
			AutoPromotionScopes    []string `json:"auto_promotion_scopes"`
			ApproveHeldRuns        bool     `json:"approve_held_runs_for_registry_trusted"`
			OwnerApprovalWorkflow  bool     `json:"owner_approval_releases_workflow_fence"`
			WorkflowFenceScope     string   `json:"workflow_fence_scope"`
			WorkflowFenceScopes    []string `json:"workflow_fence_scopes"`
			GrantableTiers         []string `json:"grantable_tiers"`
		} `json:"contributor_lane"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	cl := body.ContributorLane
	if strings.Join(cl.RequireTiers, ",") != "merger,trusted" {
		t.Fatalf("contributor_lane default require_tiers = %v, want merger,trusted", cl.RequireTiers)
	}
	if strings.Join(cl.GrantableTiers, ",") != strings.Join(config.ContributorLaneGrantableTiers, ",") {
		t.Fatalf("contributor_lane grantable_tiers = %v", cl.GrantableTiers)
	}
	if !cl.Enabled || cl.SoakMinutes != config.DefaultContributorLaneSoakMinutes || !cl.RequireReviewerVerdict || !cl.RegistryTiers || !cl.ApproveHeldRuns || !cl.OwnerApprovalWorkflow || len(cl.Repos) != 0 {
		t.Fatalf("contributor_lane defaults wrong: %+v", cl)
	}
	if cl.AutoPromotionScope != config.ContributorLaneAutoPromotionScopeHive || strings.Join(cl.AutoPromotionScopes, ",") != "hive,repo" {
		t.Fatalf("contributor_lane auto_promotion_scope defaults wrong: %+v", cl)
	}
	if cl.WorkflowFenceScope != config.ContributorLaneWorkflowFenceScopeAll || strings.Join(cl.WorkflowFenceScopes, ",") != "all,human_merge_paths" {
		t.Fatalf("contributor_lane workflow_fence_scope defaults wrong: %+v", cl)
	}
	if strings.Join(cl.ExcludeLabels, ",") != strings.Join(config.DefaultContributorLaneExcludeLabels, ",") {
		t.Fatalf("contributor_lane default labels wrong: %v", cl.ExcludeLabels)
	}
}

func TestAutoMergePut_ContributorLaneValidation(t *testing.T) {
	s := covApiServer(t)
	valid := map[string]any{
		"contributor_lane": map[string]any{
			"enabled":                                false,
			"soak_minutes":                           30,
			"require_reviewer_verdict":               false,
			"registry_tiers_sufficient":              false,
			"repos":                                  []string{" widget ", ""},
			"exclude_labels":                         []string{"hold"},
			"require_tiers":                          []string{" merger "},
			"auto_promotion_scope":                   " Repo ",
			"approve_held_runs_for_registry_trusted": false,
			"owner_approval_releases_workflow_fence": false,
			"workflow_fence_scope":                   " Human_Merge_Paths ",
		},
	}
	if rec := doPut(s, "/api/config/auto-merge", valid); rec.Code != http.StatusOK {
		t.Fatalf("valid contributor_lane: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	cl := s.deps.Config.AutoMerge.ContributorLane
	if cl.IsEnabled() || cl.EffectiveSoakMinutes() != 30 || cl.EffectiveRequireReviewerVerdict() || cl.EffectiveRegistryTiersSufficient() || cl.EffectiveApproveHeldRunsForRegistryTrusted() || cl.EffectiveOwnerApprovalReleasesWorkflowFence() {
		t.Fatalf("contributor_lane write did not apply: %+v", cl)
	}
	if cl.AutoPromotionScope != config.ContributorLaneAutoPromotionScopeRepo {
		t.Fatalf("contributor_lane auto_promotion_scope not normalized: %q", cl.AutoPromotionScope)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"contributor_lane": map[string]any{"auto_promotion_scope": "fleet"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid auto_promotion_scope: expected 400, got %d", rec.Code)
	}
	if cl.WorkflowFenceScope != config.ContributorLaneWorkflowFenceScopeHumanMergePaths {
		t.Fatalf("contributor_lane workflow_fence_scope not normalized: %q", cl.WorkflowFenceScope)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"contributor_lane": map[string]any{"workflow_fence_scope": "release_only"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid workflow_fence_scope: expected 400, got %d", rec.Code)
	}
	if got := s.deps.Config.AutoMerge.ContributorLane.WorkflowFenceScope; got != config.ContributorLaneWorkflowFenceScopeHumanMergePaths {
		t.Fatalf("rejected workflow_fence_scope write changed the stored value to %q", got)
	}
	if strings.Join(cl.Repos, ",") != "widget" || strings.Join(cl.ExcludeLabels, ",") != "hold" {
		t.Fatalf("contributor_lane lists not normalized: repos=%v labels=%v", cl.Repos, cl.ExcludeLabels)
	}
	if strings.Join(cl.RequireTiers, ",") != "merger" {
		t.Fatalf("contributor_lane require_tiers not applied: %v", cl.RequireTiers)
	}
	for _, tier := range []string{"newcomer", "contributor", " "} {
		if rec := doPut(s, "/api/config/auto-merge", map[string]any{"contributor_lane": map[string]any{"require_tiers": []string{"trusted", tier}}}); rec.Code != http.StatusBadRequest {
			t.Fatalf("require_tiers %q: expected 400, got %d", tier, rec.Code)
		}
	}
	if got := strings.Join(s.deps.Config.AutoMerge.ContributorLane.RequireTiers, ","); got != "merger" {
		t.Fatalf("invalid require_tiers write mutated config: %v", got)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"contributor_lane": map[string]any{"soak_minutes": -1}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("negative soak: expected 400, got %d", rec.Code)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"contributor_lane": map[string]any{"exclude_labels": []string{"hold", " "}}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("blank contributor_lane label: expected 400, got %d", rec.Code)
	}
	if s.deps.Config.AutoMerge.ContributorLane.EffectiveSoakMinutes() != 30 {
		t.Fatalf("invalid write mutated config: %+v", s.deps.Config.AutoMerge.ContributorLane)
	}
}

// review.reviewer_agents is picked from a list of configured agents in
// Settings → Features → Review Gate → Reviewers (hivecommons/hive#13460). The
// review GET carries every agent with its engine and eligibility so the
// dialog can show who reviews today and warn when a fan-out would run on a
// single engine.
func TestReviewConfigGet_ReviewerCandidates(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Agents["reviewer-copilot"] = config.AgentConfig{Backend: "copilot", Model: "gpt-5", Enabled: true}
	s.deps.Config.Agents["paused-reviewer"] = config.AgentConfig{Backend: "codex", Enabled: true, Paused: true}
	s.deps.Config.Agents["off"] = config.AgentConfig{Backend: "claude", Enabled: false}
	s.deps.Config.Review.ReviewerAgents = []string{"scanner", "paused-reviewer"}

	rec := doGetNoRole(s, "/api/config/review")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET review: expected 200, got %d", rec.Code)
	}
	var got struct {
		Candidates []reviewerCandidate `json:"reviewer_candidates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byName := map[string]reviewerCandidate{}
	var order []string
	for _, c := range got.Candidates {
		byName[c.Name] = c
		order = append(order, c.Name)
	}
	if strings.Join(order, ",") != "off,paused-reviewer,reviewer-copilot,scanner" {
		t.Fatalf("candidates not in name order: %v", order)
	}
	cases := map[string]reviewerCandidate{
		"scanner":          {Backend: "claude", Model: "sonnet", Enabled: true, Available: true, KeywordMatch: false, ReviewCapable: true},
		"reviewer-copilot": {Backend: "copilot", Model: "gpt-5", Enabled: true, Available: true, KeywordMatch: true, ReviewCapable: false},
		"paused-reviewer":  {Backend: "codex", Enabled: true, Available: false, KeywordMatch: false, ReviewCapable: false},
		"off":              {Backend: "claude", Enabled: false, Available: false, KeywordMatch: false, ReviewCapable: false},
	}
	for name, want := range cases {
		want.Name = name
		if got := byName[name]; got != want {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}

	// Empty allow-list: the keyword scan decides.
	s.deps.Config.Review.ReviewerAgents = nil
	for _, c := range reviewerCandidates(s.deps.Config) {
		if c.ReviewCapable != c.KeywordMatch {
			t.Errorf("%s: with no allow-list review_capable (%v) must equal keyword_match (%v)", c.Name, c.ReviewCapable, c.KeywordMatch)
		}
	}
	if got := reviewerCandidates(nil); len(got) != 0 {
		t.Fatalf("nil config: expected empty list, got %v", got)
	}

	raw, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	for _, want := range []string{
		`id="rv-reviewer-agents"`,
		`rv.reviewer_candidates`,
		`class="rv-reviewer-on"`,
		`markDirty('review', 'reviewer_agents', names)`,
		`id="rv-reviewer-engine-warn"`,
		`id="rv-reviewer-combined-note"`,
		`data-section="review" data-key="fan_out"`,
		`data-section="review" data-key="combined_perspectives"`,
		`markDirty('review','max_parallel_reviews'`,
		`refreshReviewerAgentSummary()`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing Review Gate reviewer control piece %q", want)
		}
	}
}

// A hive whose perspectives are linked to a repo file shows the linked set,
// its source and its provenance, never the inline fallback it overrides
// (hivecommons/hive#17989).
func TestReviewConfigGetShowsLinkedPerspectives(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Review.Perspectives = []string{"correctness"}
	s.deps.Config.Review.PerspectivePrompts = map[string]string{"correctness": "inline focus"}
	s.deps.Config.Review.PerspectivesSource = &config.DefinitionSourceConfig{
		Owner: "acme", Repo: "policy", Path: "review/perspectives.yaml", Ref: "release/v5",
	}
	s.deps.Config.Review.LinkedPerspectives = &config.LinkedPerspectives{
		Names:   []string{"security", "api-compat"},
		Focus:   map[string]string{"api-compat": "public API breakage"},
		Source:  "github-cache:acme/policy",
		Warning: "review perspectives document acme/policy/review/perspectives.yaml is invalid: bad",
	}

	rec := doGetNoRole(s, "/api/config/review")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET review: expected 200, got %d", rec.Code)
	}
	var got struct {
		Perspectives       []string                      `json:"perspectives"`
		PerspectivePrompts map[string]string             `json:"perspective_prompts"`
		Linked             bool                          `json:"perspectives_linked"`
		Source             config.DefinitionSourceConfig `json:"perspectives_source"`
		Status             string                        `json:"perspectives_source_status"`
		Warning            string                        `json:"perspectives_source_warning"`
		URL                string                        `json:"perspectives_source_url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !got.Linked {
		t.Fatal("perspectives_linked = false with a source set")
	}
	if got.Source.Owner != "acme" || got.Source.Repo != "policy" || got.Source.Path != "review/perspectives.yaml" || got.Source.Ref != "release/v5" {
		t.Fatalf("perspectives_source = %+v", got.Source)
	}
	if strings.Join(got.Perspectives, ",") != "security,api-compat" {
		t.Fatalf("perspectives = %v, want the linked set", got.Perspectives)
	}
	if got.PerspectivePrompts["api-compat"] != "public API breakage" || got.PerspectivePrompts["correctness"] != "" {
		t.Fatalf("perspective_prompts = %v, want the linked focus", got.PerspectivePrompts)
	}
	if got.Status != "github-cache:acme/policy" || !strings.Contains(got.Warning, "is invalid") {
		t.Fatalf("status = %q warning = %q", got.Status, got.Warning)
	}
	if got.URL != "https://github.com/acme/policy/blob/release/v5/review/perspectives.yaml" {
		t.Fatalf("perspectives_source_url = %q", got.URL)
	}

	// Set but not yet resolved: still linked (and so read-only), but the
	// inline set is what runs and the status says so.
	s.deps.Config.Review.LinkedPerspectives = nil
	got.Perspectives, got.Status, got.Warning = nil, "", ""
	if err := json.Unmarshal(doGetNoRole(s, "/api/config/review").Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !got.Linked || got.Status != perspectivesSourceStatusUnresolved || strings.Join(got.Perspectives, ",") != "correctness" {
		t.Fatalf("unresolved: linked=%v status=%q perspectives=%v", got.Linked, got.Status, got.Perspectives)
	}

	// Unlinked: the inline set, and no linked metadata at all.
	s.deps.Config.Review.PerspectivesSource = nil
	var plain map[string]any
	if err := json.Unmarshal(doGetNoRole(s, "/api/config/review").Body.Bytes(), &plain); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if plain["perspectives_linked"] != false {
		t.Fatalf("unlinked perspectives_linked = %v", plain["perspectives_linked"])
	}
	for _, k := range []string{"perspectives_source", "perspectives_source_status", "perspectives_source_warning", "perspectives_source_url"} {
		if _, ok := plain[k]; ok {
			t.Fatalf("unlinked response carries %s", k)
		}
	}
	if ps, _ := plain["perspectives"].([]any); len(ps) != 1 || ps[0] != "correctness" {
		t.Fatalf("unlinked perspectives = %v", plain["perspectives"])
	}
}

// While linked, a perspective edit is refused with 409 and nothing changes or
// is pushed to the relay; the operator-owned review knobs stay editable.
func TestReviewConfigPutRejectsPerspectiveEditWhileLinked(t *testing.T) {
	s := covApiServer(t)
	applied := 0
	s.deps.ReviewConfigApplied = func(config.ReviewConfig) { applied++ }
	s.deps.Config.Review.Perspectives = []string{"correctness"}
	s.deps.Config.Review.PerspectivesSource = &config.DefinitionSourceConfig{
		Owner: "acme", Repo: "policy", Path: "review/perspectives.yaml",
	}

	for _, body := range []map[string]any{
		{"perspectives": []string{"security"}},
		{"perspective_prompts": map[string]string{"security": "x"}},
		{"perspectives": []string{"security"}, "combined_perspectives": true},
	} {
		rec := doPut(s, "/api/config/review", body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "acme/policy/review/perspectives.yaml") {
			t.Fatalf("%v: expected 409 naming the source, got %d: %s", body, rec.Code, rec.Body.String())
		}
	}
	rv := s.deps.Config.Review
	if strings.Join(rv.Perspectives, ",") != "correctness" || rv.PerspectivePrompts != nil || rv.CombinedPerspectives {
		t.Fatalf("refused PUT changed config: %+v", rv)
	}
	if applied != 0 {
		t.Fatalf("ReviewConfigApplied called %d times for a refused PUT", applied)
	}

	rec := doPut(s, "/api/config/review", map[string]any{"combined_perspectives": true, "max_perspectives_per_pr": 2})
	if rec.Code != http.StatusOK {
		t.Fatalf("combined_perspectives while linked: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Review.CombinedPerspectives || s.deps.Config.Review.MaxPerspectivesPerPR != 2 || applied != 1 {
		t.Fatalf("operator-owned knobs not applied: %+v applied=%d", s.deps.Config.Review, applied)
	}

	// A partially filled source is unset, so perspectives stay editable.
	s.deps.Config.Review.PerspectivesSource = &config.DefinitionSourceConfig{Owner: "acme", Repo: "policy"}
	if rec := doPut(s, "/api/config/review", map[string]any{"perspectives": []string{"security"}}); rec.Code != http.StatusOK {
		t.Fatalf("partial source: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}
