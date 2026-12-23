package dashboard

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// review.external_verdicts is the grant that lets a reviewer outside the hive
// record a verdict. Before this surface an operator had to hand-edit hive.yaml
// on the hive; these tests pin the API contract that replaces that edit.

func externalVerdictsPutBody(login, role string, repos []string) map[string]any {
	return map[string]any{
		"external_verdicts": map[string]any{
			"enabled": true,
			"grants": []any{
				map[string]any{"login": login, "role": role, "repos": repos},
			},
		},
	}
}

func TestReviewExternalVerdictsPutRoundTrip(t *testing.T) {
	s := covApiServer(t)
	body := externalVerdictsPutBody("octocat", config.ExternalVerdictRoleReviewer, []string{"acme/widgets", "acme/gadgets"})
	if rec := doPut(s, "/api/config/review", body); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}

	ev := s.deps.Config.Review.ExternalVerdicts
	if !ev.Enabled || len(ev.Grants) != 1 {
		t.Fatalf("external verdicts not applied: %+v", ev)
	}
	grant := ev.Grants[0]
	if grant.Login != "octocat" || grant.Role != config.ExternalVerdictRoleReviewer || len(grant.Repos) != 2 || grant.Repos[0] != "acme/widgets" {
		t.Fatalf("grant did not round-trip: %+v", grant)
	}
	if ok, reason := ev.Allowed("octocat", "acme/widgets", nil); !ok {
		t.Fatalf("the saved grant does not admit its login: %s", reason)
	}

	// The GET carries the block back so the Features tab can prefill the
	// switch and the grant editor.
	rec := doGet(s, "/api/config/review")
	var got struct {
		ExternalVerdicts config.ExternalVerdictsConfig `json:"external_verdicts"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if !got.ExternalVerdicts.Enabled || len(got.ExternalVerdicts.Grants) != 1 || got.ExternalVerdicts.Grants[0].Login != "octocat" {
		t.Fatalf("GET did not render the block: %+v", got.ExternalVerdicts)
	}
}

// The admission limits are part of the block: a raised value round-trips
// through the PUT and the GET reports the effective number, so an owner-run
// Clanker fleet can be given more headroom without a code change.
func TestReviewExternalVerdictsPutStoresRaisedLimits(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Review.Perspectives = []string{"correctness", "security", "tests", "api", "docs"}
	body := map[string]any{"external_verdicts": map[string]any{
		"enabled": true,
		"grants": []any{
			map[string]any{"login": "octocat", "role": config.ExternalVerdictRoleReviewer, "repos": []string{"acme/widgets"}},
		},
		"reviewer_limit_per_hour": 240,
		"pr_limit_per_hour":       60,
	}}
	if rec := doPut(s, "/api/config/review", body); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	reviewer, pr := s.deps.Config.Review.ExternalVerdicts.LimitsPerHour()
	if reviewer != 240 || pr != 60 {
		t.Fatalf("stored limits = %d,%d, want 240,60", reviewer, pr)
	}

	rec := doGet(s, "/api/config/review")
	var got struct {
		ExternalVerdicts struct {
			ReviewerLimitPerHour int `json:"reviewer_limit_per_hour"`
			PRLimitPerHour       int `json:"pr_limit_per_hour"`
		} `json:"external_verdicts"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if got.ExternalVerdicts.ReviewerLimitPerHour != 240 || got.ExternalVerdicts.PRLimitPerHour != 60 {
		t.Fatalf("GET limits = %+v, want 240,60", got.ExternalVerdicts)
	}
}

// A zero, negative or too-small limit is refused by name at the PUT, even with
// the route switched off, because a silent fallback here would look exactly
// like the rate-limit failures the limits exist to stop.
func TestReviewExternalVerdictsPutRefusesInvalidLimits(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Review.Perspectives = []string{"correctness", "security", "tests", "api", "docs"}
	cases := []struct {
		name  string
		key   string
		value int
		want  string
	}{
		{name: "reviewer zero", key: "reviewer_limit_per_hour", value: 0, want: "review.external_verdicts.reviewer_limit_per_hour"},
		{name: "reviewer negative", key: "reviewer_limit_per_hour", value: -2, want: "review.external_verdicts.reviewer_limit_per_hour"},
		{name: "reviewer below perspectives", key: "reviewer_limit_per_hour", value: 3, want: "below the 5 configured review perspectives"},
		{name: "pr zero", key: "pr_limit_per_hour", value: 0, want: "review.external_verdicts.pr_limit_per_hour"},
		{name: "pr negative", key: "pr_limit_per_hour", value: -1, want: "review.external_verdicts.pr_limit_per_hour"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doPut(s, "/api/config/review", map[string]any{
				"external_verdicts": map[string]any{tc.key: tc.value},
			})
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			var refusal struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("refusal is not JSON: %v (%s)", err, rec.Body.String())
			}
			if !strings.Contains(refusal.Error, tc.want) {
				t.Fatalf("refusal does not name %q: %s", tc.want, refusal.Error)
			}
		})
	}
}

// A hive that never set review.perspectives still reviews with the five
// built-ins, so the cross-check must count those rather than skip: before
// this a default hive could save reviewer_limit_per_hour: 2 and never fully
// review a PR again. Covered for the stored selection being empty and for a
// PUT that clears the selection in the same body.
func TestReviewExternalVerdictsPutChecksLimitsAgainstBuiltinsOnDefaultHive(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
	}{
		{name: "stored selection empty", body: map[string]any{
			"external_verdicts": map[string]any{"reviewer_limit_per_hour": 2},
		}},
		{name: "incoming selection cleared", body: map[string]any{
			"perspectives":      []string{},
			"external_verdicts": map[string]any{"reviewer_limit_per_hour": 2},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := covApiServer(t)
			s.deps.Config.Review.Perspectives = nil
			rec := doPut(s, "/api/config/review", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "below the 5 configured review perspectives") {
				t.Fatalf("refusal does not name the built-in perspective count: %s", rec.Body.String())
			}
			if got := s.deps.Config.Review.ExternalVerdicts.ReviewerLimitPerHour; got != nil {
				t.Fatalf("refused limit was stored: %d", *got)
			}
		})
	}
	s := covApiServer(t)
	s.deps.Config.Review.Perspectives = nil
	rec := doPut(s, "/api/config/review", map[string]any{
		"external_verdicts": map[string]any{"reviewer_limit_per_hour": 5},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("a limit equal to the built-in count was refused: %d %s", rec.Code, rec.Body.String())
	}
}

// The loader and Allowed compare the login and role case-insensitively, so a
// hand-edited grant stored as OctoCat/Reviewer still works and must remain
// editable from the dashboard. The API normalizes it rather than refusing it,
// which also makes the important operation, turning the switch off, available.
func TestReviewExternalVerdictsPutNormalizesStoredCaseAndCanDisable(t *testing.T) {
	s := covApiServer(t)
	// The shape a hand-edited hive.yaml can hold after the loader accepted it.
	s.deps.Config.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{{
			Login: "OctoCat", Role: "Reviewer", Repos: []string{"acme/widgets"},
		}},
	}
	if rec := doPut(s, "/api/config/review", externalVerdictsPutBody("OctoCat", "Reviewer", []string{"acme/widgets"})); rec.Code != http.StatusOK {
		t.Fatalf("mixed-case stored grant is not editable: %d %s", rec.Code, rec.Body.String())
	}
	ev := s.deps.Config.Review.ExternalVerdicts
	if len(ev.Grants) != 1 || ev.Grants[0].Login != "octocat" || ev.Grants[0].Role != config.ExternalVerdictRoleReviewer {
		t.Fatalf("grant was not normalized: %+v", ev.Grants)
	}
	if ok, reason := ev.Allowed("OctoCat", "acme/widgets", nil); !ok {
		t.Fatalf("normalized grant no longer admits the case-insensitive login: %s", reason)
	}

	// Turning it off is the operation the dashboard exists to make reachable.
	if rec := doPut(s, "/api/config/review", map[string]any{
		"external_verdicts": map[string]any{"enabled": false, "grants": ev.Grants},
	}); rec.Code != http.StatusOK {
		t.Fatalf("disabling a stored mixed-case grant: %d %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Review.ExternalVerdicts.Enabled {
		t.Fatal("the switch-off PUT did not disable the route")
	}
}

// The loader accepts any repo containing a slash, so a hand-edited grant can
// hold owner/name/extra. The stricter enabled-path check refuses that shape for
// a NEW grant, but it must never block the switch that turns the route off.
func TestReviewExternalVerdictsPutCanDisableALoaderAcceptedGrant(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{{
			Login: "octocat", Role: config.ExternalVerdictRoleReviewer, Repos: []string{"acme/widgets/extra"},
		}},
	}
	if rec := doPut(s, "/api/config/review", map[string]any{
		"external_verdicts": map[string]any{"enabled": false, "grants": []any{
			map[string]any{"login": "octocat", "role": "reviewer", "repos": []string{"acme/widgets/extra"}},
		}},
	}); rec.Code != http.StatusOK {
		t.Fatalf("disabling a loader-accepted grant: %d %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Review.ExternalVerdicts.Enabled {
		t.Fatal("the switch-off PUT did not disable the route")
	}
}

func TestReviewExternalVerdictsGetRendersTheBlockWhileOff(t *testing.T) {
	s := covApiServer(t)
	rec := doGet(s, "/api/config/review")
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(rec.Body).Decode(&raw); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	block, ok := raw["external_verdicts"]
	if !ok {
		t.Fatal("GET /api/config/review omits external_verdicts, so the dialog has no switch to turn it on")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(block, &fields); err != nil {
		t.Fatalf("decode external_verdicts: %v", err)
	}
	if got := string(fields["enabled"]); got != "false" {
		t.Fatalf("off block enabled = %s, want an explicit false", got)
	}
	if got := string(fields["grants"]); got != "[]" {
		t.Fatalf("off block grants = %s, want an explicit empty list", got)
	}
}

func TestReviewExternalVerdictsPutRefusesBadGrants(t *testing.T) {
	s := covApiServer(t)
	if rec := doPut(s, "/api/config/review", externalVerdictsPutBody("octocat", config.ExternalVerdictRoleReviewer, []string{"acme/widgets"})); rec.Code != http.StatusOK {
		t.Fatalf("seed PUT: %d %s", rec.Code, rec.Body.String())
	}
	before := s.deps.Config.Review.ExternalVerdicts

	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{
			name: "enabled with no grants",
			body: map[string]any{"external_verdicts": map[string]any{"enabled": true, "grants": []any{}}},
			want: "no grants are listed",
		},
		{
			name: "blank-only repo list",
			body: externalVerdictsPutBody("octocat", config.ExternalVerdictRoleReviewer, []string{""}),
			want: "holds only blank entries",
		},
		{
			name: "wrong role",
			body: externalVerdictsPutBody("octocat", "owner", []string{"acme/widgets"}),
			want: "owner",
		},
		{
			name: "bare repo name",
			body: externalVerdictsPutBody("octocat", config.ExternalVerdictRoleReviewer, []string{"widgets"}),
			want: "widgets",
		},
		{
			name: "nested repo path",
			body: externalVerdictsPutBody("octocat", config.ExternalVerdictRoleReviewer, []string{"acme/widgets/extra"}),
			want: "acme/widgets/extra",
		},
		{
			name: "duplicate login grants",
			body: map[string]any{"external_verdicts": map[string]any{
				"enabled": true,
				"grants": []any{
					map[string]any{"login": "octocat", "role": "reviewer", "repos": []string{"acme/widgets"}},
					map[string]any{"login": "OctoCat", "role": "reviewer", "repos": []string{"acme/gadgets"}},
				},
			}},
			want: `"octocat" duplicates grants[0]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doPut(s, "/api/config/review", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			// The refusal is JSON, so match the decoded error: a want with
			// double quotes (the duplicate-login case) never appears in the
			// raw body, which escapes them.
			var refusal struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("refusal is not JSON: %v (%s)", err, rec.Body.String())
			}
			if !strings.Contains(refusal.Error, tc.want) {
				t.Fatalf("refusal does not name %q: %s", tc.want, refusal.Error)
			}
			if got := s.deps.Config.Review.ExternalVerdicts; got.Enabled != before.Enabled || len(got.Grants) != len(before.Grants) {
				t.Fatalf("a refused PUT changed the block: %+v", got)
			}
		})
	}
}

func TestReviewExternalVerdictsPutRefusesNonOwner(t *testing.T) {
	s := covApiServer(t)
	// An authenticated, verified role that is not owner: headers are present,
	// so this detects a gate that admits an authenticated non-owner rather
	// than only one that refuses a request with no role at all.
	body := externalVerdictsPutBody("octocat", config.ExternalVerdictRoleReviewer, []string{"acme/widgets"})
	if rec := doPutAsRole(s, "/api/config/review", config.RoleReadWrite, body); rec.Code != http.StatusForbidden {
		t.Fatalf("authenticated non-owner PUT = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Review.ExternalVerdicts.Enabled {
		t.Fatal("a refused non-owner PUT enabled external verdicts")
	}
}

// An enabled block with nobody on the grant list must admit nobody. The API
// refuses to save that shape, but a hand-edited hive.yaml can still hold it,
// so the runtime decision is pinned too.
func TestReviewExternalVerdictsEnabledWithNoGrantsAdmitsNobody(t *testing.T) {
	ev := config.ExternalVerdictsConfig{Enabled: true}
	if ok, reason := ev.Allowed("octocat", "acme/widgets", nil); ok {
		t.Fatal("enabled with no grants admitted a login")
	} else if !strings.Contains(reason, "no external review verdict grant") {
		t.Fatalf("refusal does not explain the missing grant: %q", reason)
	}
}

// The two review rates that scale the limits are part of the block: they
// round-trip through the PUT, the GET reports the effective values (the
// defaults when unset), and an out-of-range value is refused by field name.
func TestReviewExternalVerdictsPutStoresReviewRates(t *testing.T) {
	s := covApiServer(t)
	rec := doGet(s, "/api/config/review")
	var got struct {
		ExternalVerdicts struct {
			ReviewsPerRunnerPerHour int `json:"reviews_per_runner_per_hour"`
			PRReviewsPerHour        int `json:"pr_reviews_per_hour"`
		} `json:"external_verdicts"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if got.ExternalVerdicts.ReviewsPerRunnerPerHour != config.DefaultExternalVerdictReviewsPerRunnerPerHour ||
		got.ExternalVerdicts.PRReviewsPerHour != config.DefaultExternalVerdictPRReviewsPerHour {
		t.Fatalf("GET default review rates = %+v, want %d and %d", got.ExternalVerdicts,
			config.DefaultExternalVerdictReviewsPerRunnerPerHour, config.DefaultExternalVerdictPRReviewsPerHour)
	}

	body := map[string]any{"external_verdicts": map[string]any{
		"reviews_per_runner_per_hour": 12,
		"pr_reviews_per_hour":         5,
	}}
	if rec := doPut(s, "/api/config/review", body); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body.String())
	}
	stored := s.deps.Config.Review.ExternalVerdicts
	if stored.EffectiveReviewsPerRunnerPerHour() != 12 || stored.EffectivePRReviewsPerHour() != 5 {
		t.Fatalf("stored review rates = %d,%d, want 12,5", stored.EffectiveReviewsPerRunnerPerHour(), stored.EffectivePRReviewsPerHour())
	}
	rec = doGet(s, "/api/config/review")
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode GET after PUT: %v", err)
	}
	if got.ExternalVerdicts.ReviewsPerRunnerPerHour != 12 || got.ExternalVerdicts.PRReviewsPerHour != 5 {
		t.Fatalf("GET review rates = %+v, want 12 and 5", got.ExternalVerdicts)
	}

	for _, tc := range []struct {
		key   string
		value int
	}{
		{key: "reviews_per_runner_per_hour", value: 0},
		{key: "reviews_per_runner_per_hour", value: config.MaxExternalVerdictReviewsPerHour + 1},
		{key: "pr_reviews_per_hour", value: -1},
		{key: "pr_reviews_per_hour", value: config.MaxExternalVerdictReviewsPerHour + 1},
	} {
		rec := doPut(s, "/api/config/review", map[string]any{"external_verdicts": map[string]any{tc.key: tc.value}})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT %s=%d = %d, want 400: %s", tc.key, tc.value, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "review.external_verdicts."+tc.key) {
			t.Fatalf("PUT %s=%d refusal %q does not name the field", tc.key, tc.value, rec.Body.String())
		}
	}
	// A refused PUT changed nothing.
	stored = s.deps.Config.Review.ExternalVerdicts
	if stored.EffectiveReviewsPerRunnerPerHour() != 12 || stored.EffectivePRReviewsPerHour() != 5 {
		t.Fatalf("review rates after refused PUTs = %d,%d, want 12,5", stored.EffectiveReviewsPerRunnerPerHour(), stored.EffectivePRReviewsPerHour())
	}
}
