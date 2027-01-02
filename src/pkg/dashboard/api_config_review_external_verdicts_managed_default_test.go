package dashboard

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#26099, measured on a live hive: the reviewer's verdict
// grant enumerated 8 of the 16 repositories the hive managed, so PRs in the
// other 8 (up to 32 at once) were withheld from the reviewer lane as
// review_not_granted until the list was edited by hand. Nothing reported the
// gap.
//
// A grant with no repos now covers every repository the hive manages, an
// explicit list is left exactly as written, and GET /api/config/review
// reports the managed repositories each grant does not reach.

// A PUT whose grant names no repos is accepted and stored as the explicit
// @managed scope, so the saved config says what it means.
func TestReviewExternalVerdictsPutGrantWithNoReposCoversManagedSet(t *testing.T) {
	for name, repos := range map[string]any{"omitted": nil, "empty list": []string{}} {
		t.Run(name, func(t *testing.T) {
			s := covApiServer(t)
			grant := map[string]any{"login": "OctoCat", "role": config.ExternalVerdictRoleReviewer}
			if repos != nil {
				grant["repos"] = repos
			}
			body := map[string]any{"external_verdicts": map[string]any{"enabled": true, "grants": []any{grant}}}
			if rec := doPut(s, "/api/config/review", body); rec.Code != http.StatusOK {
				t.Fatalf("PUT of a grant with no repos = %d %s, want 200", rec.Code, rec.Body.String())
			}
			ev := s.deps.Config.Review.ExternalVerdicts
			if len(ev.Grants) != 1 || ev.Grants[0].Login != "octocat" {
				t.Fatalf("grant not stored: %+v", ev.Grants)
			}
			if !reflect.DeepEqual(ev.Grants[0].Repos, []string{config.ExternalVerdictScopeManagedRepos}) {
				t.Fatalf("stored repos = %v, want the explicit [%s]", ev.Grants[0].Repos, config.ExternalVerdictScopeManagedRepos)
			}
			managed := []string{"acme/widgets", "acme/gadgets"}
			for _, repo := range managed {
				if ok, reason := ev.Allowed("octocat", repo, managed); !ok {
					t.Errorf("managed repository %q refused: %s", repo, reason)
				}
			}
			if ok, _ := ev.Allowed("octocat", "elsewhere/x", managed); ok {
				t.Error("the stored grant admitted a repository the hive does not manage")
			}
		})
	}
}

// Malformed entries are still refused: the default applies to a missing list
// only, never to a list that was sent with nothing usable in it.
func TestReviewExternalVerdictsPutStillRefusesMalformedRepos(t *testing.T) {
	s := covApiServer(t)
	if rec := doPut(s, "/api/config/review", externalVerdictsPutBody("octocat", config.ExternalVerdictRoleReviewer, []string{"acme/widgets"})); rec.Code != http.StatusOK {
		t.Fatalf("seed PUT: %d %s", rec.Code, rec.Body.String())
	}
	before := s.deps.Config.Review.ExternalVerdicts
	cases := []struct {
		name  string
		login string
		role  string
		repos []string
		want  string
	}{
		{name: "only blank entries", login: "octocat", role: config.ExternalVerdictRoleReviewer, repos: []string{" ", ""}, want: "holds only blank entries"},
		{name: "wildcard in the wrong place", login: "octocat", role: config.ExternalVerdictRoleReviewer, repos: []string{"*/widgets"}, want: "*/widgets"},
		{name: "sentinel typo", login: "octocat", role: config.ExternalVerdictRoleReviewer, repos: []string{"@all"}, want: "@all"},
		{name: "no repos and no login", login: " ", role: config.ExternalVerdictRoleReviewer, want: "login is required"},
		{name: "no repos and wrong role", login: "octocat", role: "owner", want: "owner"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doPut(s, "/api/config/review", externalVerdictsPutBody(tc.login, tc.role, tc.repos))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d %s, want 400", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("refusal %q does not contain %q", rec.Body.String(), tc.want)
			}
			if got := s.deps.Config.Review.ExternalVerdicts; !reflect.DeepEqual(got, before) {
				t.Errorf("a refused PUT changed the stored block: %+v", got)
			}
		})
	}
}

type grantCoverageView struct {
	ExternalVerdicts struct {
		Grants        []config.ExternalVerdictGrant  `json:"grants"`
		GrantCoverage []externalVerdictGrantCoverage `json:"grant_coverage"`
	} `json:"external_verdicts"`
}

func getGrantCoverage(t *testing.T, s *Server) (grantCoverageView, map[string]json.RawMessage) {
	t.Helper()
	rec := doGet(s, "/api/config/review")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.Bytes()
	var view grantCoverageView
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	var outer struct {
		ExternalVerdicts map[string]json.RawMessage `json:"external_verdicts"`
	}
	if err := json.Unmarshal(raw, &outer); err != nil {
		t.Fatalf("decode GET fields: %v", err)
	}
	return view, outer.ExternalVerdicts
}

// Drift is visible: GET names, per grant, the managed repositories the grant
// does not reach, and the explicit list itself is left exactly as written.
func TestReviewExternalVerdictsGetReportsGrantDrift(t *testing.T) {
	s := covApiServer(t)
	cfg := s.deps.Config
	cfg.Project.Org = "acme"
	cfg.Project.Repos = []string{"widgets", "gadgets", "other/tool"}
	cfg.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{
			{Login: "listed", Role: config.ExternalVerdictRoleReviewer, Repos: []string{"acme/widgets"}},
			{Login: "defaulted", Role: config.ExternalVerdictRoleReviewer},
			{Login: "managed", Role: config.ExternalVerdictRoleReviewer, Repos: []string{config.ExternalVerdictScopeManagedRepos}},
		},
	}

	view, _ := getGrantCoverage(t, s)
	want := []externalVerdictGrantCoverage{
		{Login: "listed", EffectiveRepos: []string{"acme/widgets"}, UncoveredManagedRepos: []string{"acme/gadgets", "other/tool"}},
		{Login: "defaulted", EffectiveRepos: []string{config.ExternalVerdictScopeManagedRepos}, CoversAllManaged: true, UncoveredManagedRepos: []string{}},
		{Login: "managed", EffectiveRepos: []string{config.ExternalVerdictScopeManagedRepos}, CoversAllManaged: true, UncoveredManagedRepos: []string{}},
	}
	if !reflect.DeepEqual(view.ExternalVerdicts.GrantCoverage, want) {
		t.Fatalf("grant_coverage = %+v\nwant %+v", view.ExternalVerdicts.GrantCoverage, want)
	}
	// Reporting the gap never widens the explicit list.
	if got := cfg.Review.ExternalVerdicts.Grants[0].Repos; !reflect.DeepEqual(got, []string{"acme/widgets"}) {
		t.Fatalf("the explicit list was changed to %v", got)
	}
	if got := view.ExternalVerdicts.Grants[0].Repos; !reflect.DeepEqual(got, []string{"acme/widgets"}) {
		t.Fatalf("GET rendered the explicit list as %v", got)
	}

	// The hive starts managing another repository: the explicit grant's gap
	// grows by it, the defaulted grant still has none.
	cfg.Project.Repos = append(cfg.Project.Repos, "later")
	view, _ = getGrantCoverage(t, s)
	if got, want := view.ExternalVerdicts.GrantCoverage[0].UncoveredManagedRepos, []string{"acme/gadgets", "other/tool", "acme/later"}; !reflect.DeepEqual(got, want) {
		t.Errorf("explicit grant gap after a repo was added = %v, want %v", got, want)
	}
	if got := view.ExternalVerdicts.GrantCoverage[1].UncoveredManagedRepos; len(got) != 0 {
		t.Errorf("defaulted grant gap after a repo was added = %v, want none", got)
	}
}

// With no grants the key is still present as an empty list, so a client can
// tell "no grants" from an older hive that does not report coverage.
func TestReviewExternalVerdictsGetRendersEmptyGrantCoverage(t *testing.T) {
	s := covApiServer(t)
	_, fields := getGrantCoverage(t, s)
	if got := string(fields["grant_coverage"]); got != "[]" {
		t.Fatalf("grant_coverage with no grants = %s, want []", got)
	}
}

func TestReviewExternalVerdictsGrantDriftAppearsInHealthSummary(t *testing.T) {
	s := covApiServer(t)
	cfg := s.deps.Config
	cfg.Project.Org = "acme"
	cfg.Project.Repos = []string{"widgets", "gadgets"}
	cfg.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{{
			Login: "runner", Role: config.ExternalVerdictRoleReviewer, Repos: []string{"acme/widgets"},
		}},
	}

	raw, err := json.Marshal(s.HealthSummary())
	if err != nil {
		t.Fatalf("marshal HealthSummary: %v", err)
	}
	var summary struct {
		Checks []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatalf("decode HealthSummary: %v", err)
	}
	for _, check := range summary.Checks {
		if check.Name != "review_verdict_grants" {
			continue
		}
		if check.Status != "warn" || !strings.Contains(check.Detail, "acme/gadgets") || !strings.Contains(check.Detail, "@managed") {
			t.Fatalf("grant drift health check = %+v", check)
		}
		return
	}
	t.Fatal("HealthSummary did not carry review_verdict_grants")
}

func TestReviewExternalVerdictsEmptyGrantHealthNamesManagedReposAndFix(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Project.Org = "acme"
	s.deps.Config.Project.Repos = []string{"widgets", "gadgets"}
	s.deps.Config.Review.ExternalVerdicts.Enabled = true

	health, ok := externalVerdictGrantCoverageHealth(s.deps.Config)
	if !ok ||
		!strings.Contains(health, "acme/widgets") ||
		!strings.Contains(health, "acme/gadgets") ||
		!strings.Contains(health, "@managed") {
		t.Fatalf("empty-grant health = %q, %v", health, ok)
	}
}

func TestReviewExternalVerdictsHealthIgnoresNonReviewerRoles(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.Project.Org = "acme"
	s.deps.Config.Project.Repos = []string{"widgets"}
	s.deps.Config.Review.ExternalVerdicts = config.ExternalVerdictsConfig{
		Enabled: true,
		Grants: []config.ExternalVerdictGrant{{
			Login: "runner", Role: "scanner", Repos: []string{config.ExternalVerdictScopeManagedRepos},
		}},
	}
	health, ok := externalVerdictGrantCoverageHealth(s.deps.Config)
	if !ok || !strings.Contains(health, "role=reviewer") || !strings.Contains(health, "acme/widgets") {
		t.Fatalf("non-reviewer grant health = %q, %v", health, ok)
	}
}

// A GET body sent straight back as a PUT must not be refused for carrying
// the read-only coverage report.
func TestReviewExternalVerdictsPutIgnoresGrantCoverage(t *testing.T) {
	s := covApiServer(t)
	body := map[string]any{"external_verdicts": map[string]any{
		"enabled": true,
		"grants":  []any{map[string]any{"login": "octocat", "role": config.ExternalVerdictRoleReviewer, "repos": []string{"acme/widgets"}}},
		"grant_coverage": []any{map[string]any{
			"login": "octocat", "effective_repos": []string{"*"}, "covers_all_managed": true, "uncovered_managed_repos": []string{},
		}},
	}}
	if rec := doPut(s, "/api/config/review", body); rec.Code != http.StatusOK {
		t.Fatalf("PUT carrying grant_coverage = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Review.ExternalVerdicts.Grants[0].Repos; !reflect.DeepEqual(got, []string{"acme/widgets"}) {
		t.Fatalf("grant_coverage in the body changed the stored repos to %v", got)
	}
}

// The reviewer lane and the verdict route read one grant. With no repos on
// it, every managed repository is offered and admitted, including one the
// hive starts managing after the grant was written, and a repository the hive
// does not manage is still withheld and refused.
func TestReviewerLaneGrantWithNoReposFollowsTheManagedSet(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	cfg := s.deps.Config
	cfg.Project.Org = "myorg"
	cfg.Project.Repos = []string{"repo1"}
	cfg.Review.ExternalVerdicts.Grants = []config.ExternalVerdictGrant{{Login: admissionReviewer, Role: config.ExternalVerdictRoleReviewer}}

	laneState := func() (offered bool, reason string) {
		resp := admissionRoleWork(t, s)
		for _, item := range resp.Items {
			if item.Number == admissionPROtherRepo {
				return true, ""
			}
		}
		for _, row := range resp.Withheld {
			if row.Number == admissionPROtherRepo {
				return false, row.Reason
			}
		}
		t.Fatalf("head #%d is in neither items nor withheld", admissionPROtherRepo)
		return false, ""
	}
	verdictAdmitted := func(repo string) bool {
		s.installExternalReviewerGrant()
		return s.deps.GHClient.ExternalReviewerAllowed(admissionReviewer, repo)
	}

	// repo2 is not managed yet: withheld from the lane and refused by the
	// route, while the managed repo1 is covered.
	if offered, reason := laneState(); offered || reason != withheldReasonReviewNotGranted {
		t.Fatalf("an unmanaged repository: offered=%t reason=%q, want withheld %q", offered, reason, withheldReasonReviewNotGranted)
	}
	if verdictAdmitted("myorg/repo2") {
		t.Fatal("the verdict route admitted a repository the hive does not manage")
	}
	if !verdictAdmitted("myorg/repo1") {
		t.Fatal("the verdict route refused a managed repository under a grant with no repos")
	}

	// The hive starts managing repo2. The grant is not edited.
	cfg.Project.Repos = append(cfg.Project.Repos, "repo2")
	if offered, reason := laneState(); !offered {
		t.Fatalf("a repository added to the hive later is still withheld: %q", reason)
	}
	if !verdictAdmitted("myorg/repo2") {
		t.Fatal("the verdict route refused a repository added to the hive later")
	}

	// An explicit list behaves as before: repo2 is managed but not listed,
	// so it is withheld again and the withheld text says how to fix it.
	cfg.Review.ExternalVerdicts.Grants[0].Repos = []string{"myorg/repo1"}
	if offered, reason := laneState(); offered || reason != withheldReasonReviewNotGranted {
		t.Fatalf("an explicit list: offered=%t reason=%q, want withheld %q", offered, reason, withheldReasonReviewNotGranted)
	}
	if verdictAdmitted("myorg/repo2") {
		t.Fatal("an explicit list admitted a repository it does not name")
	}
	if label := withheldReasonLabel(withheldReasonReviewNotGranted); !strings.Contains(label, config.ExternalVerdictScopeManagedRepos) || !strings.Contains(label, "Add the repository") {
		t.Errorf("the review_not_granted text does not say how to fix the grant: %q", label)
	}
}
