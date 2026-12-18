package hub

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/lfxinsights"
)

// lfxTestClock is a settable clock for the project derivation.
type lfxTestClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *lfxTestClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *lfxTestClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newLFXTestClock() *lfxTestClock {
	return &lfxTestClock{t: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
}

func lfxListing(pairs ...string) []lfxinsights.ProjectRepositories {
	var out []lfxinsights.ProjectRepositories
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, lfxinsights.ProjectRepositories{
			Slug:         pairs[i],
			Repositories: []lfxinsights.ProjectRepository{{URL: pairs[i+1]}},
		})
	}
	return out
}

func lfxDerivationConfig(t *testing.T) lfxInsightsConfig {
	t.Helper()
	cfg, err := lfxInsightsConfigFromEnv()
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return cfg
}

func TestLFXProjectConfigDefaults(t *testing.T) {
	clearLFXEnv(t)
	cfg := lfxDerivationConfig(t)
	if !cfg.AutoProjects || cfg.ProjectMapTTL != lfxProjectMapTTLDefault || cfg.ListMaxPages != lfxListMaxPagesDefault ||
		cfg.MaxProjects != lfxMaxProjectsDefault || len(cfg.Exclude) != 0 || cfg.VerifyPerPass != lfxVerifyPerPassDefault {
		t.Fatalf("derivation defaults = %+v", cfg)
	}
	t.Setenv(lfxAutoProjectsEnv, "off")
	t.Setenv(lfxExcludeEnv, " Big-Umbrella ,big-umbrella,, other ")
	t.Setenv(lfxProjectMapTTLEnv, "1s") // below the minimum: default
	t.Setenv(lfxListMaxPagesEnv, "100000")
	t.Setenv(lfxMaxProjectsEnv, "0")
	t.Setenv(lfxVerifyPerPassEnv, "7")
	cfg = lfxDerivationConfig(t)
	if cfg.AutoProjects || cfg.ProjectMapTTL != lfxProjectMapTTLDefault || cfg.ListMaxPages != lfxListMaxPagesMax ||
		cfg.MaxProjects != lfxMaxProjectsDefault || !reflect.DeepEqual(cfg.Exclude, []string{"big-umbrella", "other"}) ||
		cfg.VerifyPerPass != 7 {
		t.Fatalf("derivation overrides = %+v", cfg)
	}
}

func TestLFXRepoKey(t *testing.T) {
	cases := map[string]string{
		"https://github.com/KubeStellar/Console":     "kubestellar/console",
		"https://www.github.com/llm-d/llm-d.git":     "llm-d/llm-d",
		"https://github.com/hivecommons/hive/tree/x": "hivecommons/hive",
	}
	for in, want := range cases {
		if got, ok := lfxRepoKey(in); !ok || got != want {
			t.Errorf("lfxRepoKey(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"https://gitlab.com/a/b", "https://github.com/onlyorg", "https://gerrit.example.org/c/x/y", "::"} {
		if got, ok := lfxRepoKey(in); ok {
			t.Errorf("lfxRepoKey(%q) = %q, want no match", in, got)
		}
	}
}

// TestLFXDerivationSkipsPrivateRepos builds the fleet from SaaS hive records:
// only repos verifiably public on github.com feed the derivation. A private
// repo (even on an is_public hive), a repo with no verdict yet, a GHE hive
// and a placeholder org are all left out, and their names never reach the
// admin report.
func TestLFXDerivationSkipsPrivateRepos(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	clearLFXEnv(t)
	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxTokenEnv, lfxTestToken)
	t.Setenv(lfxProjectsEnv, "hive-commons")

	gh := newFakeGitHubAPI(t, map[string]string{"acme/pending": "private"})
	checker := newTestDibsChecker(gh.srv.URL)
	far := time.Now().Add(time.Hour)
	checker.verdicts["acme/widgets"] = dibsPublicVerdict{public: true, expires: far}
	checker.verdicts["acme/secret-sauce"] = dibsPublicVerdict{public: false, expires: far}
	checker.verdicts["corp/internal-tool"] = dibsPublicVerdict{public: true, expires: far}
	checker.verdicts["available-1/thing"] = dibsPublicVerdict{public: true, expires: far}

	mkDibsHive(t, SaaSHive{ID: "h-pub", Owner: "octocat", Org: "acme", PrimaryRepo: "widgets", GitHubHost: "github.com"})
	mkDibsHive(t, SaaSHive{ID: "h-priv", Owner: "octocat", Org: "acme", PrimaryRepo: "secret-sauce", GitHubHost: "github.com", IsPublic: true})
	mkDibsHive(t, SaaSHive{ID: "h-pending", Owner: "octocat", Org: "acme", PrimaryRepo: "pending", GitHubHost: "github.com"})
	mkDibsHive(t, SaaSHive{ID: "h-ghe", Owner: "octocat", Org: "corp", PrimaryRepo: "internal-tool", GitHubHost: "ghe.example.test"})
	mkDibsHive(t, SaaSHive{ID: "h-placeholder", Owner: "octocat", Org: "available-1", PrimaryRepo: "thing", GitHubHost: "github.com"})

	f := &fakeLFXClient{listing: lfxListing(
		"widgets-project", "https://github.com/acme/widgets",
		"secret-project", "https://github.com/acme/secret-sauce",
		"pending-project", "https://github.com/acme/pending",
		"internal-project", "https://github.com/corp/internal-tool",
		"placeholder-project", "https://github.com/available-1/thing",
	)}
	s := newHandlerHub()
	s.dibsPublic = checker
	s.lfxInsights = fakeLFXAffiliator(f)

	if got := s.lfxFleetPublicRepos(); !reflect.DeepEqual(got, []string{"acme/widgets"}) {
		t.Fatalf("fleet public repos = %v, want only acme/widgets", got)
	}
	s.refreshLFXProjects()
	cfg := lfxDerivationConfig(t)
	effective, _ := s.lfxInsights.effectiveProjects(cfg)
	if !reflect.DeepEqual(effective, []string{"hive-commons", "widgets-project"}) {
		t.Fatalf("effective = %v", effective)
	}

	rec := httptest.NewRecorder()
	s.handleAdminLFXProjects(rec, httptest.NewRequest(http.MethodGet, "/api/saas/admin/lfx-insights-projects", nil))
	body := rec.Body.String()
	for _, leaked := range []string{"secret-sauce", "pending", "internal-tool", "available-1", lfxTestToken} {
		if strings.Contains(body, leaked) {
			t.Errorf("admin report names %q:\n%s", leaked, body)
		}
	}
	var rep lfxProjectsReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("report: %v", err)
	}
	if rep.FleetRepos != 1 || rep.Map.Projects != 5 || !rep.Enabled || !rep.AutoProjects {
		t.Fatalf("report = %+v", rep)
	}
	var derived *lfxProjectEntry
	for i := range rep.Projects {
		if rep.Projects[i].Slug == "widgets-project" {
			derived = &rep.Projects[i]
		}
	}
	if derived == nil || !derived.Included || !reflect.DeepEqual(derived.Sources, []string{lfxProjectSourceDerived}) ||
		!reflect.DeepEqual(derived.Repos, []string{"acme/widgets"}) {
		t.Fatalf("derived entry = %+v", derived)
	}
}

// TestLFXEffectiveProjectsPinExcludeCap: pins first in their order, then
// derived by repo count; an exclusion beats a pin; the cap drops the tail;
// a pinned project that is also derived is one entry with both sources.
func TestLFXEffectiveProjectsPinExcludeCap(t *testing.T) {
	clearLFXEnv(t)
	clk := newLFXTestClock()
	a := &lfxAffiliator{now: clk.now}
	st := a.projectState()
	st.derived["alpha"] = &lfxDerivedProject{Repos: []string{"o/a1", "o/a2"}, LastSeen: clk.now()}
	st.derived["pinned-too"] = &lfxDerivedProject{Repos: []string{"o/p"}, LastSeen: clk.now()}
	st.derived["noisy"] = &lfxDerivedProject{Repos: []string{"o/n"}, LastSeen: clk.now()}
	st.derived["zeta"] = &lfxDerivedProject{Repos: []string{"o/z"}, LastSeen: clk.now()}

	cfg := lfxInsightsConfig{
		AutoProjects: true,
		Projects:     []string{"hive-commons", "pinned-too", "unwanted"},
		Exclude:      []string{"noisy", "unwanted", "never-seen"},
		MaxProjects:  3,
	}
	effective, entries := a.effectiveProjects(cfg)
	if want := []string{"hive-commons", "pinned-too", "alpha"}; !reflect.DeepEqual(effective, want) {
		t.Fatalf("effective = %v, want %v", effective, want)
	}
	got := map[string]lfxProjectEntry{}
	for _, e := range entries {
		got[e.Slug] = e
	}
	if e := got["pinned-too"]; !reflect.DeepEqual(e.Sources, []string{lfxProjectSourcePinned, lfxProjectSourceDerived}) || !e.Included {
		t.Errorf("pinned-too = %+v", e)
	}
	if e := got["unwanted"]; e.Included || e.Dropped != lfxProjectDroppedExcluded {
		t.Errorf("an excluded pin was kept: %+v", e)
	}
	if e := got["noisy"]; e.Included || e.Dropped != lfxProjectDroppedExcluded {
		t.Errorf("an excluded derived project was kept: %+v", e)
	}
	if e := got["zeta"]; e.Included || e.Dropped != lfxProjectDroppedCap {
		t.Errorf("zeta should be over the cap: %+v", e)
	}
	if e, ok := got["never-seen"]; !ok || e.Dropped != lfxProjectDroppedExcluded {
		t.Errorf("an unused exclusion is not reported: %+v", e)
	}

	// Derivation off: pins minus exclusions only.
	cfg.AutoProjects, cfg.MaxProjects = false, lfxMaxProjectsDefault
	effective, _ = a.effectiveProjects(cfg)
	if want := []string{"hive-commons", "pinned-too"}; !reflect.DeepEqual(effective, want) {
		t.Fatalf("auto off = %v, want %v", effective, want)
	}
}

// TestLFXProjectMapTTLAndNegativeCache: the listing is read once per map
// TTL. A repo that matched no project is not looked up again before then
// (the negative answer is cached), and a project no hive manages any more
// drops off one TTL after it was last matched.
func TestLFXProjectMapTTLAndNegativeCache(t *testing.T) {
	clearLFXEnv(t)
	clk := newLFXTestClock()
	f := &fakeLFXClient{listing: lfxListing("matched", "https://github.com/acme/matched")}
	a := &lfxAffiliator{now: clk.now}
	cfg := lfxInsightsConfig{AutoProjects: true, ProjectMapTTL: lfxProjectMapTTLDefault, MaxProjects: lfxMaxProjectsDefault}
	repos := []string{"acme/matched", "acme/unmatched"}

	if err := a.refreshProjects(t.Context(), f, cfg, repos); err != nil {
		t.Fatal(err)
	}
	clk.advance(time.Hour)
	if err := a.refreshProjects(t.Context(), f, cfg, repos); err != nil {
		t.Fatal(err)
	}
	if n := f.listCount(); n != 1 {
		t.Fatalf("listing read %d times inside one TTL, want 1", n)
	}
	if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"matched"}) {
		t.Fatalf("effective = %v", got)
	}

	// The unmatched repo gains a project upstream: seen only once the map
	// expires.
	f.mu.Lock()
	f.listing = append(f.listing, lfxListing("late", "https://github.com/acme/unmatched")...)
	f.mu.Unlock()
	clk.advance(time.Hour)
	_ = a.refreshProjects(t.Context(), f, cfg, repos)
	if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"matched"}) {
		t.Fatalf("negative answer not cached: %v", got)
	}
	clk.advance(cfg.ProjectMapTTL)
	_ = a.refreshProjects(t.Context(), f, cfg, repos)
	if n := f.listCount(); n != 2 {
		t.Fatalf("listing read %d times after the TTL, want 2", n)
	}
	if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"late", "matched"}) {
		t.Fatalf("after the TTL = %v", got)
	}

	// No hive manages acme/matched any more: kept for one TTL, then gone.
	lastSeen := clk.now()
	clk.advance(time.Hour)
	_ = a.refreshProjects(t.Context(), f, cfg, []string{"acme/unmatched"})
	if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"late", "matched"}) {
		t.Fatalf("dropped before its TTL: %v", got)
	}
	clk.t = lastSeen.Add(cfg.ProjectMapTTL)
	_ = a.refreshProjects(t.Context(), f, cfg, []string{"acme/unmatched"})
	if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"late"}) {
		t.Fatalf("not dropped after its TTL: %v", got)
	}
}

// TestLFXProjectListingFailSoft runs the real client against an httptest LFX
// Insights: after a good read, a failing listing keeps the last good map and
// derived set, is retried only after lfxProjectMapRetry, and neither the hub
// log nor the admin report carries the token.
func TestLFXProjectListingFailSoft(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	clearLFXEnv(t)
	var mu sync.Mutex
	status := http.StatusOK
	listings := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		st := status
		if r.URL.Path == "/v1-alpha/projects" {
			listings++
		}
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+lfxTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if st != http.StatusOK {
			w.WriteHeader(st)
			_, _ = w.Write([]byte(`{"message":"` + r.Header.Get("Authorization") + `"}`))
			return
		}
		if r.URL.Path != "/v1-alpha/projects" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"slug":"kubestellar","name":"KubeStellar","repositories":[{"url":"https://github.com/kubestellar/console"}]}],"nextCursor":null}`))
	}))
	defer srv.Close()

	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxTokenEnv, lfxTestToken)
	mkDibsHive(t, SaaSHive{ID: "h-ks", Owner: "octocat", Org: "kubestellar", PrimaryRepo: "console", GitHubHost: "github.com"})
	checker := newTestDibsChecker(srv.URL)
	checker.verdicts["kubestellar/console"] = dibsPublicVerdict{public: true, expires: time.Now().Add(time.Hour)}

	clk := newLFXTestClock()
	var logs bytes.Buffer
	s := newHandlerHub()
	s.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s.dibsPublic = checker
	s.lfxInsights = &lfxAffiliator{now: clk.now, newClient: func(o lfxinsights.Options) lfxClient {
		o.BaseURL, o.HTTPClient, o.Now = srv.URL, srv.Client(), clk.now
		return lfxinsights.New(o)
	}}

	s.refreshLFXProjects()
	cfg := lfxDerivationConfig(t)
	if got, _ := s.lfxInsights.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"kubestellar"}) {
		t.Fatalf("first read = %v", got)
	}

	for i, st := range []int{http.StatusInternalServerError, http.StatusTooManyRequests, http.StatusUnauthorized} {
		mu.Lock()
		status = st
		mu.Unlock()
		// Past the map TTL and any backoff the last failure set.
		clk.advance(cfg.ProjectMapTTL + 2*time.Hour)
		s.refreshLFXProjects()
		if got, _ := s.lfxInsights.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"kubestellar"}) {
			t.Fatalf("HTTP %d dropped the last good set: %v", st, got)
		}
		rep := s.lfxProjectsStatus()
		if rep.Map.LastError == "" || rep.Map.Projects != 1 {
			t.Fatalf("HTTP %d: report = %+v", st, rep.Map)
		}
		// Inside the retry window nothing is asked again.
		mu.Lock()
		before := listings
		mu.Unlock()
		clk.advance(lfxProjectMapRetry / 2)
		s.refreshLFXProjects()
		mu.Lock()
		after := listings
		mu.Unlock()
		if after != before {
			t.Fatalf("pass %d: listing retried inside the retry window", i)
		}
	}
	// The hive still manages the repo, so every pass re-matched it against
	// the kept map and the project never aged out.
	raw, _ := json.Marshal(s.lfxProjectsStatus())
	if strings.Contains(logs.String(), lfxTestToken) || strings.Contains(string(raw), lfxTestToken) {
		t.Fatalf("token leaked:\nlog: %s\nreport: %s", logs.String(), raw)
	}
	if !strings.Contains(logs.String(), "keeping the last good project map") {
		t.Fatalf("failure not logged:\n%s", logs.String())
	}

	// Recovery: the next due read replaces the map and clears the error.
	mu.Lock()
	status = http.StatusOK
	mu.Unlock()
	clk.advance(cfg.ProjectMapTTL + 2*time.Hour)
	s.refreshLFXProjects()
	if rep := s.lfxProjectsStatus(); rep.Map.LastError != "" {
		t.Fatalf("error not cleared after recovery: %+v", rep.Map)
	}
}

// TestLFXProjectRefreshInertWhenOff: with the source off, without a token,
// or with the derivation switched off, nothing is listed.
func TestLFXProjectRefreshInertWhenOff(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	clearLFXEnv(t)
	f := &fakeLFXClient{listErr: errors.New("must not be called")}
	s := newHandlerHub()
	s.lfxInsights = fakeLFXAffiliator(f)
	s.refreshLFXProjects()
	t.Setenv(lfxEnabledEnv, "true")
	s.refreshLFXProjects()
	t.Setenv(lfxTokenEnv, lfxTestToken)
	t.Setenv(lfxAutoProjectsEnv, "false")
	s.refreshLFXProjects()
	if n := f.listCount(); n != 0 {
		t.Fatalf("listing read %d times while off", n)
	}
	var nilS *HubServer
	nilS.refreshLFXProjects()
	if rep := nilS.lfxProjectsStatus(); len(rep.Effective) != 0 {
		t.Fatalf("nil hub report = %+v", rep)
	}
}

// TestLFXEnrichUsesEffectiveSet: a user's refresh reads the leaderboards of
// the effective set (pins plus derived, minus exclusions), from memory.
func TestLFXEnrichUsesEffectiveSet(t *testing.T) {
	clearLFXEnv(t)
	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxTokenEnv, lfxTestToken)
	t.Setenv(lfxProjectsEnv, "pinned")
	t.Setenv(lfxExcludeEnv, "skipped")
	f := &fakeLFXClient{loginErr: lfxinsights.ErrNoLoginRoute, projects: map[string][]lfxinsights.Contributor{
		"derived": {{Contributions: 3, Roles: []string{"maintainer"}, GitHubHandles: []string{"octo-dev"}}},
	}}
	clk := newLFXTestClock()
	aff := fakeLFXAffiliator(f)
	aff.now = clk.now
	st := aff.projectState()
	st.derived["derived"] = &lfxDerivedProject{Repos: []string{"acme/widgets"}, LastSeen: clk.now()}
	st.derived["skipped"] = &lfxDerivedProject{Repos: []string{"acme/other"}, LastSeen: clk.now()}
	st.pmap = &lfxProjectMap{byRepo: map[string][]string{}}
	s := &HubServer{logger: slog.Default(), lfxInsights: aff}
	assoc := s.lfxInsightsEnrich(&SaaSUser{GitHubUsername: "octo-dev"},
		topRepoProfile{Login: "octo-dev", APIBase: githubActivityDefaultAPIURL}, topRepoAssociation{})
	if assoc.LFXContributions != 3 || assoc.LFXRole != lfxRoleMaintainer {
		t.Fatalf("assoc = %+v", assoc)
	}
	f.mu.Lock()
	asked := append([]string(nil), f.projAsked...)
	f.mu.Unlock()
	if !reflect.DeepEqual(asked, []string{"pinned", "derived"}) {
		t.Fatalf("leaderboards read = %v, want pinned then derived, never the excluded one", asked)
	}
	if f.listCount() != 0 {
		t.Fatal("a user's refresh read the project listing")
	}
}

// TestLFXEmptyListingKeepsLastGoodMap: an empty listing is treated as an
// upstream fault, so it does not wipe the map.
func TestLFXEmptyListingKeepsLastGoodMap(t *testing.T) {
	clearLFXEnv(t)
	clk := newLFXTestClock()
	f := &fakeLFXClient{listing: lfxListing("kept", "https://github.com/acme/kept")}
	a := &lfxAffiliator{now: clk.now}
	cfg := lfxInsightsConfig{AutoProjects: true, ProjectMapTTL: lfxProjectMapTTLDefault, MaxProjects: lfxMaxProjectsDefault}
	if err := a.refreshProjects(t.Context(), f, cfg, []string{"acme/kept"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.listing = nil
	f.mu.Unlock()
	clk.advance(cfg.ProjectMapTTL)
	if err := a.refreshProjects(t.Context(), f, cfg, []string{"acme/kept"}); !errors.Is(err, errLFXEmptyListing) {
		t.Fatalf("empty listing err = %v", err)
	}
	if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"kept"}) {
		t.Fatalf("empty listing dropped the set: %v", got)
	}
}

// TestLFXDerivationPendingKeepsPeopleFacts: after a restart, before the first
// listing is read, a refresh keeps the stored contribution total and role
// rather than rewriting them from the pins alone. Once the map is known the
// refreshed values apply.
func TestLFXDerivationPendingKeepsPeopleFacts(t *testing.T) {
	clearLFXEnv(t)
	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxTokenEnv, lfxTestToken)
	t.Setenv(lfxProjectsEnv, "pinned")
	f := &fakeLFXClient{loginErr: lfxinsights.ErrNoLoginRoute}
	aff := fakeLFXAffiliator(f)
	s := &HubServer{logger: slog.Default(), lfxInsights: aff}
	u := &SaaSUser{GitHubUsername: "octo-dev", LFXContributions: 7, LFXRole: lfxRoleMaintainer}
	profile := topRepoProfile{Login: "octo-dev", APIBase: githubActivityDefaultAPIURL}
	if got := s.lfxInsightsEnrich(u, profile, topRepoAssociation{}); got.LFXContributions != 7 || got.LFXRole != lfxRoleMaintainer {
		t.Fatalf("pending derivation rewrote people facts: %+v", got)
	}
	aff.projectState().pmap = &lfxProjectMap{byRepo: map[string][]string{}}
	if got := s.lfxInsightsEnrich(u, profile, topRepoAssociation{}); got.LFXContributions != 0 || got.LFXRole != "" {
		t.Fatalf("known derivation kept stale facts: %+v", got)
	}
}

// TestLFXListHourlyPagesShare: the listing's hourly page share is half the
// hourly limit, at least one page, and the default limit when unset.
func TestLFXListHourlyPagesShare(t *testing.T) {
	cases := []struct{ limit, want int }{
		{200, 100},
		{1, 1},
		{0, lfxHourlyLimitDefault / lfxListBudgetShare},
	}
	for _, c := range cases {
		if got := lfxListHourlyPages(lfxInsightsConfig{HourlyLimit: c.limit}); got != c.want {
			t.Errorf("hourly limit %d: pages = %d, want %d", c.limit, got, c.want)
		}
	}
}

// TestLFXDerivedReposRefilteredEachPass: a repo that left the public fleet
// is no longer named on a derived entry, even while the project ages out.
func TestLFXDerivedReposRefilteredEachPass(t *testing.T) {
	clearLFXEnv(t)
	clk := newLFXTestClock()
	f := &fakeLFXClient{listing: lfxListing("proj", "https://github.com/acme/gone")}
	a := &lfxAffiliator{now: clk.now}
	cfg := lfxInsightsConfig{AutoProjects: true, ProjectMapTTL: lfxProjectMapTTLDefault, MaxProjects: lfxMaxProjectsDefault}
	_ = a.refreshProjects(t.Context(), f, cfg, []string{"acme/gone"})
	clk.advance(time.Hour)
	_ = a.refreshProjects(t.Context(), f, cfg, nil)
	_, entries := a.effectiveProjects(cfg)
	if len(entries) != 1 || entries[0].Slug != "proj" || len(entries[0].Repos) != 0 {
		t.Fatalf("entries = %+v, want proj kept with no repos named", entries)
	}
}
