package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/colony/store"
	"github.com/hivecommons/hive/pkg/lfxinsights"
)

const lfxTestToken = "lfi_hub-test-secret-token"

func clearLFXEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{lfxEnabledEnv, lfxTokenEnv, lfxTokenFileEnv, lfxAPIURLEnv, lfxProjectsEnv,
		lfxHourlyLimitEnv, lfxCacheTTLEnv, lfxTimeoutEnv, lfxMaxPagesEnv, lfxPerLoginEnv,
		lfxAutoProjectsEnv, lfxExcludeEnv, lfxProjectMapTTLEnv, lfxListMaxPagesEnv, lfxMaxProjectsEnv, lfxVerifyPerPassEnv} {
		t.Setenv(name, "")
	}
}

// fakeLFXClient answers from fixed data and records what it was asked.
type fakeLFXClient struct {
	mu        sync.Mutex
	loginErr  error
	byLogin   lfxinsights.Contributor
	projects  map[string][]lfxinsights.Contributor
	projErr   map[string]error
	orgs      map[string]lfxinsights.Organization
	orgErr    error
	logins    []string
	projAsked []string
	orgAsked  []string
	listing   []lfxinsights.ProjectRepositories
	listErr   error
	listCalls int
	// listPageSize is the projects per listing page; 0 serves the whole
	// listing as one page.
	listPageSize int
	// listPages counts listing pages served (each one API request).
	listPages int
}

// ListProjectsFrom serves the listing in pages of listPageSize, the cursor
// being the offset of the next page, as the real API's is.
func (f *fakeLFXClient) ListProjectsFrom(_ context.Context, cursor string, maxPages int) (lfxinsights.ProjectListChunk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	chunk := lfxinsights.ProjectListChunk{NextCursor: cursor}
	if f.listErr != nil {
		return chunk, f.listErr
	}
	size := f.listPageSize
	if size <= 0 {
		size = max(1, len(f.listing))
	}
	off := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil {
			return chunk, err
		}
		off = n
	}
	for chunk.Pages < maxPages {
		end := min(off+size, len(f.listing))
		chunk.Projects = append(chunk.Projects, f.listing[off:end]...)
		chunk.Pages++
		f.listPages++
		if end >= len(f.listing) {
			chunk.NextCursor = ""
			return chunk, nil
		}
		off = end
		chunk.NextCursor = strconv.Itoa(off)
	}
	return chunk, nil
}

func (f *fakeLFXClient) pagesServed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listPages
}

func (f *fakeLFXClient) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func (f *fakeLFXClient) ContributorByGitHubLogin(_ context.Context, login string) (lfxinsights.Contributor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logins = append(f.logins, login)
	if f.loginErr != nil {
		return lfxinsights.Contributor{}, f.loginErr
	}
	return f.byLogin, nil
}

func (f *fakeLFXClient) ProjectContributors(_ context.Context, slug string) ([]lfxinsights.Contributor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.projAsked = append(f.projAsked, slug)
	if err := f.projErr[slug]; err != nil {
		return nil, err
	}
	return f.projects[slug], nil
}

func (f *fakeLFXClient) Organization(_ context.Context, slug string) (lfxinsights.Organization, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orgAsked = append(f.orgAsked, slug)
	if f.orgErr != nil {
		return lfxinsights.Organization{}, f.orgErr
	}
	o, ok := f.orgs[slug]
	if !ok {
		return lfxinsights.Organization{}, lfxinsights.ErrNotFound
	}
	return o, nil
}

func fakeLFXAffiliator(f *fakeLFXClient) *lfxAffiliator {
	return &lfxAffiliator{newClient: func(lfxinsights.Options) lfxClient { return f }}
}

func TestLFXConfigDefaultsOff(t *testing.T) {
	clearLFXEnv(t)
	cfg, err := lfxInsightsConfigFromEnv()
	if err != nil || cfg.Enabled || cfg.Token != "" || len(cfg.Projects) != 0 {
		t.Fatalf("defaults = %+v, %v", cfg, err)
	}
	if cfg.PerLogin {
		t.Fatal("the per-login route must be off by default")
	}
	if cfg.HourlyLimit != lfxHourlyLimitDefault || cfg.CacheTTL != lfxCacheTTLDefault ||
		cfg.Timeout != lfxTimeoutDefault || cfg.MaxPages != lfxMaxPagesDefault {
		t.Fatalf("limits = %+v", cfg)
	}
}

func TestLFXConfigTokenSourcesAndBounds(t *testing.T) {
	clearLFXEnv(t)
	t.Setenv(lfxEnabledEnv, "on")
	t.Setenv(lfxProjectsEnv, " Hive, ,hive,colony ")
	t.Setenv(lfxHourlyLimitEnv, "999999")
	t.Setenv(lfxMaxPagesEnv, "0")
	t.Setenv(lfxCacheTTLEnv, "1s")
	t.Setenv(lfxTimeoutEnv, "1h")
	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte("  "+lfxTestToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(lfxTokenFileEnv, file)
	cfg, err := lfxInsightsConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Token != lfxTestToken || cfg.BaseURL != lfxinsights.DefaultBaseURL {
		t.Fatalf("token from file or base URL wrong (base %q)", cfg.BaseURL)
	}
	if strings.Join(cfg.Projects, ",") != "hive,colony" {
		t.Fatalf("projects = %v", cfg.Projects)
	}
	if cfg.HourlyLimit != lfxHourlyLimitMax || cfg.MaxPages != lfxMaxPagesDefault ||
		cfg.CacheTTL != lfxCacheTTLDefault || cfg.Timeout != lfxTimeoutMax {
		t.Fatalf("bounds = %+v", cfg)
	}

	// The env var wins over the file.
	t.Setenv(lfxTokenEnv, "lfi_from-env")
	if cfg, _ := lfxInsightsConfigFromEnv(); cfg.Token != "lfi_from-env" {
		t.Fatal("HIVE_HUB_LFX_INSIGHTS_TOKEN did not win over the file")
	}
	t.Setenv(lfxTokenEnv, "")

	// An unreadable file names the variable, never the path's contents.
	t.Setenv(lfxTokenFileEnv, filepath.Join(dir, "missing"))
	if _, err := lfxInsightsConfigFromEnv(); err == nil || !strings.Contains(err.Error(), lfxTokenFileEnv) {
		t.Fatalf("err = %v", err)
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, bytes.Repeat([]byte("x"), lfxTokenMaxBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(lfxTokenFileEnv, big)
	if _, err := lfxInsightsConfigFromEnv(); err == nil || strings.Contains(err.Error(), "xxx") {
		t.Fatalf("err = %v", err)
	}
	t.Setenv(lfxTokenFileEnv, dir) // a directory cannot be read as a token
	if _, err := lfxInsightsConfigFromEnv(); err == nil {
		t.Fatal("a directory was read as a token")
	}

	// No token at all is not an error: the source stays inert.
	t.Setenv(lfxTokenFileEnv, "")
	if cfg, err := lfxInsightsConfigFromEnv(); err != nil || cfg.Token != "" {
		t.Fatalf("no token = %+v, %v", cfg, err)
	}
}

func TestLFXAPIBaseMustBeHTTPS(t *testing.T) {
	if got, err := lfxAPIBase(" https://lfx.example.test/ "); err != nil || got != "https://lfx.example.test" {
		t.Fatalf("https = %q, %v", got, err)
	}
	if got, err := lfxAPIBase("https://lfx.example.test/api/"); err != nil || got != "https://lfx.example.test/api" {
		t.Fatalf("path = %q, %v", got, err)
	}
	for _, bad := range []string{"http://lfx.example.test", "https://", "https://u:p@lfx.example.test", "https://lfx.example.test/?x=1", "https://lfx.example.test/#frag", "https://lfx.example.test/?", "::"} {
		if _, err := lfxAPIBase(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	clearLFXEnv(t)
	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxAPIURLEnv, "http://plain.example.test")
	if _, err := lfxInsightsConfigFromEnv(); err == nil || !strings.Contains(err.Error(), lfxAPIURLEnv) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseLFXProjectsBounded(t *testing.T) {
	var parts []string
	for i := 0; i < lfxMaxProjects+5; i++ {
		parts = append(parts, "p"+strings.Repeat("x", i+1))
	}
	if got := parseLFXProjects(strings.Join(parts, ",")); len(got) != lfxMaxProjects {
		t.Fatalf("len = %d", len(got))
	}
}

func TestLFXLookupMatchesLoginLocally(t *testing.T) {
	f := &fakeLFXClient{
		loginErr: lfxinsights.ErrNoLoginRoute,
		projects: map[string][]lfxinsights.Contributor{
			"hive":   {{Name: "x", Contributions: 7, Roles: []string{"contributor"}, GitHubHandles: []string{"Octo-Dev"}}},
			"colony": {{Name: "x", Contributions: 3, Roles: []string{"Maintainer"}, GitHubHandles: []string{"octo-dev"}}, {Name: "y", Contributions: 99, GitHubHandles: []string{"other"}}},
			"empty":  nil,
		},
		orgs: map[string]lfxinsights.Organization{"example-corp": {Slug: "example-corp", Name: "Example Corp", Membership: "Gold"}},
	}
	a := fakeLFXAffiliator(f)
	cfg := lfxInsightsConfig{Enabled: true, Token: lfxTestToken, Projects: []string{"hive", "colony", "empty"}}
	got, err := a.lookup(context.Background(), "octo-dev", "Example Corp", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.Contributions != 10 || got.Role != lfxRoleMaintainer || got.OrgMembership != "Gold" || got.KeepPeople || got.KeepOrg {
		t.Fatalf("facts = %+v", got)
	}
	// Only project and organization slugs are asked. Without its opt-in the
	// per-login route is never asked.
	if len(f.logins) != 0 {
		t.Fatalf("per-login route asked without opt-in: %v", f.logins)
	}
	if strings.Join(f.projAsked, ",") != "hive,colony,empty" || strings.Join(f.orgAsked, ",") != "example-corp" {
		t.Fatalf("asked projects %v orgs %v", f.projAsked, f.orgAsked)
	}

	// A profile whose name does not match the Affiliation is not used.
	f.orgs["example-corp"] = lfxinsights.Organization{Name: "Example Corporation Holdings", Membership: "Platinum"}
	if got, _ := a.lookup(context.Background(), "octo-dev", "Example Corp", cfg); got.OrgMembership != "" {
		t.Fatalf("mismatched profile used: %+v", got)
	}
	// An unknown organization and an empty Affiliation add nothing.
	if got, err := a.lookup(context.Background(), "octo-dev", "Nowhere Inc", cfg); err != nil || got.OrgMembership != "" {
		t.Fatalf("unknown org = %+v, %v", got, err)
	}
	before := len(f.orgAsked)
	if _, err := a.lookup(context.Background(), "octo-dev", "", cfg); err != nil || len(f.orgAsked) != before {
		t.Fatal("an empty Affiliation was looked up")
	}
	// No login: nothing is asked.
	if got, err := a.lookup(context.Background(), "", "Example Corp", cfg); err != nil || got != (lfxFacts{}) {
		t.Fatalf("no login = %+v, %v", got, err)
	}
	var nilA *lfxAffiliator
	if got, err := nilA.lookup(context.Background(), "octo-dev", "", cfg); err != nil || got != (lfxFacts{}) {
		t.Fatal("nil affiliator looked something up")
	}
}

func TestLFXLookupUsesPerLoginRouteWhenItExists(t *testing.T) {
	f := &fakeLFXClient{byLogin: lfxinsights.Contributor{Contributions: 4, Roles: []string{"contributor"}}}
	a := fakeLFXAffiliator(f)
	got, err := a.lookup(context.Background(), "octo-dev", "", lfxInsightsConfig{PerLogin: true, Projects: []string{"hive"}})
	if err != nil || got.Contributions != 4 || got.Role != lfxRoleContributor {
		t.Fatalf("facts = %+v, %v", got, err)
	}
	if len(f.projAsked) != 0 {
		t.Fatal("leaderboards scanned although the per-login route answered")
	}
	f.loginErr = errors.New("boom")
	if got, err := a.lookup(context.Background(), "octo-dev", "", lfxInsightsConfig{PerLogin: true}); err == nil || !got.KeepPeople {
		t.Fatalf("per-login failure = %+v, %v", got, err)
	}
}

func TestLFXLookupFailureKeepsPrevious(t *testing.T) {
	f := &fakeLFXClient{
		loginErr: lfxinsights.ErrNoLoginRoute,
		projErr:  map[string]error{"hive": lfxinsights.ErrRateLimited},
		orgErr:   lfxinsights.ErrUnauthorized,
	}
	a := fakeLFXAffiliator(f)
	got, err := a.lookup(context.Background(), "octo-dev", "Example Corp", lfxInsightsConfig{Projects: []string{"hive"}})
	if !errors.Is(err, lfxinsights.ErrRateLimited) || !errors.Is(err, lfxinsights.ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
	if !got.KeepPeople || !got.KeepOrg {
		t.Fatalf("facts = %+v", got)
	}
}

func TestLFXClientRebuiltOnSettingsChange(t *testing.T) {
	built := 0
	var opts []lfxinsights.Options
	a := &lfxAffiliator{newClient: func(o lfxinsights.Options) lfxClient {
		built++
		opts = append(opts, o)
		return &fakeLFXClient{}
	}}
	cfg := lfxInsightsConfig{Token: "lfi_a", BaseURL: lfxinsights.DefaultBaseURL, HourlyLimit: 1}
	a.clientFor(cfg)
	a.clientFor(cfg)
	cfg.Token = "lfi_b"
	a.clientFor(cfg)
	if built != 2 {
		t.Fatalf("built = %d, want 2", built)
	}
	if strings.Contains(a.key, "lfi_b") {
		t.Fatal("the settings key holds the token")
	}
	if opts[1].Token != "lfi_b" || opts[1].HourlyLimit != 1 {
		t.Fatalf("options = %+v", opts[1])
	}
}

func TestLFXAuthFailureWarnedOnce(t *testing.T) {
	a := &lfxAffiliator{}
	if !a.authFailureIsNew(true) || a.authFailureIsNew(true) {
		t.Fatal("refusal not reported exactly once")
	}
	if a.authFailureIsNew(false) || !a.authFailureIsNew(true) {
		t.Fatal("a success did not re-arm the warning")
	}
}

func TestLFXStrongestRole(t *testing.T) {
	if got := lfxStrongestRole([]string{"contributor", " MAINTAINER ", "other"}); got != lfxRoleMaintainer {
		t.Fatalf("got %q", got)
	}
	if got := lfxStrongestRole([]string{"other"}); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestLFXOrgSourceAllowedOnlyPublic(t *testing.T) {
	for _, ok := range []string{affiliationSourceCompany, affiliationSourceOrgMembership, affiliationSourceContributions, affiliationSourceColonyGitdm, affiliationSourceColonyDevstats} {
		if !lfxOrgSourceAllowed(ok) {
			t.Errorf("%s refused", ok)
		}
	}
	for _, no := range []string{affiliationSourceGHE, affiliationSourceIDP, affiliationSourceUser, affiliationSourceAdmin, ""} {
		if lfxOrgSourceAllowed(no) {
			t.Errorf("%q allowed", no)
		}
	}
}

// TestLFXEnrichAgainstFakeAPI runs the real lfxinsights client against an
// httptest LFX Insights: the bearer token is sent, the login never is, and
// neither the token nor the login reaches the hub log on any failure.
func TestLFXEnrichAgainstFakeAPI(t *testing.T) {
	clearLFXEnv(t)
	var mu sync.Mutex
	status := http.StatusOK
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.String())
		st := status
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+lfxTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if st != http.StatusOK {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(st)
			_, _ = w.Write([]byte(`{"message":"` + r.Header.Get("Authorization") + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1-alpha/projects/hive/contributors/contributor-leaderboard":
			if r.URL.Query().Get("cursor") == "" {
				_, _ = w.Write([]byte(`{"data":[{"name":"a","contributions":5,"roles":["maintainer"],"githubHandles":["someone"]}],"nextCursor":"Mg"}`))
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"name":"b","contributions":2,"roles":["contributor"],"githubHandles":["octo-dev"]}],"nextCursor":null}`))
		case "/v1-alpha/organizations/example-corp":
			_, _ = w.Write([]byte(`{"slug":"example-corp","name":"Example Corp","membership":"Silver"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxProjectsEnv, "hive")
	t.Setenv(lfxTokenEnv, lfxTestToken)
	// Pins only: the derived set is covered in affiliation_lfx_projects_test.go.
	t.Setenv(lfxAutoProjectsEnv, "false")
	var logs bytes.Buffer
	s := &HubServer{
		logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		lfxInsights: &lfxAffiliator{newClient: func(o lfxinsights.Options) lfxClient {
			o.BaseURL, o.HTTPClient = srv.URL, srv.Client()
			return lfxinsights.New(o)
		}},
	}
	u := &SaaSUser{GitHubUsername: "octo-dev"}
	profile := topRepoProfile{Login: "octo-dev", APIBase: githubActivityDefaultAPIURL}
	assoc := s.lfxInsightsEnrich(u, profile, topRepoAssociation{Affiliation: "Example Corp", AffiliationSource: affiliationSourceColonyGitdm})
	if assoc.LFXContributions != 2 || assoc.LFXRole != lfxRoleContributor || assoc.LFXOrgMembership != "Silver" {
		t.Fatalf("assoc = %+v", assoc)
	}
	if !assoc.hasLFXFacts() {
		t.Fatal("hasLFXFacts = false")
	}
	mu.Lock()
	for _, target := range seen {
		if strings.Contains(strings.ToLower(target), "octo-dev") {
			t.Errorf("the login was sent: %s", target)
		}
	}
	mu.Unlock()

	// Failures keep the stored facts and log neither token nor login.
	u.Affiliation = "Example Corp"
	u.LFXContributions, u.LFXRole, u.LFXOrgMembership = 2, lfxRoleContributor, "Silver"
	for _, st := range []int{http.StatusTooManyRequests, http.StatusUnauthorized} {
		mu.Lock()
		status = st
		mu.Unlock()
		// A fresh client, so the cache and the backoff of the last one do
		// not answer.
		t.Setenv(lfxTimeoutEnv, (lfxTimeoutDefault + time.Duration(st)*time.Millisecond).String())
		kept := s.lfxInsightsEnrich(u, profile, topRepoAssociation{Affiliation: "Example Corp", AffiliationSource: affiliationSourceColonyGitdm})
		if kept.LFXContributions != 2 || kept.LFXRole != lfxRoleContributor || kept.LFXOrgMembership != "Silver" {
			t.Fatalf("HTTP %d dropped stored facts: %+v", st, kept)
		}
	}
	if !strings.Contains(logs.String(), "lfx insights lookup failed") {
		t.Fatal("failure not logged")
	}
	if n := strings.Count(logs.String(), "lfx insights refused the API token"); n != 1 {
		t.Fatalf("refused token warned %d times, want 1", n)
	}
	// A failed organization lookup does not carry a level over to a
	// different organization.
	moved := s.lfxInsightsEnrich(u, profile, topRepoAssociation{Affiliation: "Other Org", AffiliationSource: affiliationSourceColonyGitdm})
	if moved.LFXOrgMembership != "" {
		t.Fatalf("membership carried to another org: %+v", moved)
	}
	if strings.Contains(logs.String(), lfxTestToken) || strings.Contains(logs.String(), "octo-dev") {
		t.Fatalf("token or login in the hub log:\n%s", logs.String())
	}
}

func TestLFXEnrichOffOrIneligibleClearsFacts(t *testing.T) {
	clearLFXEnv(t)
	f := &fakeLFXClient{loginErr: lfxinsights.ErrNoLoginRoute}
	var logs bytes.Buffer
	s := &HubServer{logger: slog.New(slog.NewTextHandler(&logs, nil)), lfxInsights: fakeLFXAffiliator(f)}
	u := &SaaSUser{GitHubUsername: "octo-dev", LFXContributions: 9, LFXRole: lfxRoleMaintainer}
	public := topRepoProfile{Login: "octo-dev", APIBase: githubActivityDefaultAPIURL}
	stale := topRepoAssociation{LFXContributions: 9, LFXRole: lfxRoleMaintainer, LFXOrgMembership: "Gold"}

	// Off (the default): facts are dropped and nothing is asked.
	if got := s.lfxInsightsEnrich(u, public, stale); got.hasLFXFacts() || len(f.logins) != 0 {
		t.Fatalf("off = %+v", got)
	}
	// On without a token: inert.
	t.Setenv(lfxEnabledEnv, "1")
	if got := s.lfxInsightsEnrich(u, public, stale); got.hasLFXFacts() || len(f.logins) != 0 {
		t.Fatalf("no token = %+v", got)
	}
	// On with a token, but a GHE profile: no login is proven, nothing asked.
	t.Setenv(lfxTokenEnv, lfxTestToken)
	if got := s.lfxInsightsEnrich(u, topRepoProfile{Login: "octo-dev", APIBase: "https://ghe.example.test/api/v3"}, stale); got.hasLFXFacts() || len(f.logins) != 0 {
		t.Fatalf("ghe = %+v", got)
	}
	// An IdP-derived Affiliation is never sent.
	s.lfxInsightsEnrich(u, public, topRepoAssociation{Affiliation: "Private Directory Org", AffiliationSource: affiliationSourceIDP})
	if len(f.orgAsked) != 0 {
		t.Fatalf("IdP affiliation looked up: %v", f.orgAsked)
	}
	// A broken setting is logged once, naming the variable only.
	t.Setenv(lfxAPIURLEnv, "http://plain.example.test")
	for i := 0; i < 3; i++ {
		// A setting that is on but unusable keeps the stored facts.
		if got := s.lfxInsightsEnrich(u, public, stale); got.LFXContributions != 9 || got.LFXRole != lfxRoleMaintainer {
			t.Fatalf("config error dropped stored facts: %+v", got)
		}
	}
	if n := strings.Count(logs.String(), "lfx insights enrichment not configured"); n != 1 {
		t.Fatalf("config warning logged %d times", n)
	}
	if strings.Contains(logs.String(), lfxTestToken) {
		t.Fatal("token logged")
	}
	var nilS *HubServer
	if got := nilS.lfxInsightsEnrich(u, public, stale); got.hasLFXFacts() {
		t.Fatal("nil hub kept facts")
	}
}

func TestLFXFactsPersistHubOnly(t *testing.T) {
	useTempUserDir(t)
	u := &SaaSUser{GitHubUsername: "octo-dev"}
	if err := saveSaaSUser(u); err != nil {
		t.Fatal(err)
	}
	assoc := topRepoAssociation{Affiliation: "Example Corp", AffiliationSource: affiliationSourceColonyGitdm,
		LFXContributions: 12, LFXRole: lfxRoleMaintainer, LFXOrgMembership: "Gold"}
	if err := saveUserTopRepoCache(u, assoc, colonyTestNow); err != nil {
		t.Fatal(err)
	}
	got := loadSaaSUser("octo-dev")
	if got == nil || got.LFXContributions != 12 || got.LFXRole != lfxRoleMaintainer || got.LFXOrgMembership != "Gold" {
		t.Fatalf("lfx fields not persisted: %+v", got)
	}
	read := userTopRepoAssociation(got, nil)
	if read.LFXContributions != 12 || read.LFXRole != lfxRoleMaintainer || read.LFXOrgMembership != "Gold" {
		t.Fatalf("read = %+v", read)
	}

	// Colony holds them as local_only facts from the LFX Insights source,
	// and a colony read restores them.
	facts := crmFactsFromUser(got)
	found := 0
	for _, f := range facts {
		switch f.Field {
		case crmFieldLFXContributions, crmFieldLFXRole, crmFieldLFXOrgMembership:
			found++
			if f.Locality != store.LocalityLocalOnly || f.Source != crmSourceLFXInsights {
				t.Errorf("fact %s = %+v", f.Field, f)
			}
		}
	}
	if found != 3 {
		t.Fatalf("lfx facts = %d, want 3", found)
	}
	bare := SaaSUser{GitHubUsername: got.GitHubUsername}
	crmOverlay(&bare, store.Person{Facts: facts})
	if bare.LFXContributions != 12 || bare.LFXRole != lfxRoleMaintainer || bare.LFXOrgMembership != "Gold" {
		t.Fatalf("overlay = %+v", bare)
	}
	// The colony-only attachment carries and restores them too.
	fields := crmFieldsOf(got)
	var cleared SaaSUser
	fields.applyTo(&cleared)
	if cleared.LFXContributions != 12 || cleared.LFXOrgMembership != "Gold" {
		t.Fatalf("applyTo = %+v", cleared)
	}
	filled := crmFields{}.fillFrom(fields)
	if filled.LFXContributions != 12 || filled.LFXRole != lfxRoleMaintainer || filled.LFXOrgMembership != "Gold" {
		t.Fatalf("fillFrom = %+v", filled)
	}

	// The admin Users payload shows them.
	s := sessionTestHub()
	rec := httptest.NewRecorder()
	s.handleAdminUsers(rec, httptest.NewRequest("GET", "/api/saas/admin/users", nil))
	var resp struct {
		Users []struct {
			GitHubUsername   string `json:"github_username"`
			LFXContributions int    `json:"lfx_contributions"`
			LFXRole          string `json:"lfx_role"`
			LFXOrgMembership string `json:"lfx_org_membership"`
		} `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	ok := false
	for _, row := range resp.Users {
		if row.GitHubUsername == "octo-dev" {
			ok = row.LFXContributions == 12 && row.LFXRole == lfxRoleMaintainer && row.LFXOrgMembership == "Gold"
		}
	}
	if !ok {
		t.Fatalf("admin payload missing lfx facts: %s", rec.Body.String())
	}

	// The customer match a spoke receives has no LFX field.
	typ := reflect.TypeOf(customerMatchEntry{})
	for i := 0; i < typ.NumField(); i++ {
		if tag := typ.Field(i).Tag.Get("json"); strings.Contains(strings.ToLower(tag+typ.Field(i).Name), "lfx") {
			t.Fatalf("customer match entry carries %s", typ.Field(i).Name)
		}
	}
}

func TestAdminUsersAffiliationTooltipShowsLFX(t *testing.T) {
	html := dashScript(t)
	for _, want := range []string{"u.lfx_contributions", "u.lfx_role", "u.lfx_org_membership", "LFX Insights: ", "LF membership (LFX Insights): "} {
		if !strings.Contains(html, want) {
			t.Fatalf("affiliation cell missing %q", want)
		}
	}
}
