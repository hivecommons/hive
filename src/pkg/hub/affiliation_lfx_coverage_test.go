package hub

// Tests for the LFX Insights derivation's coverage (hivecommons/hive#20989):
// the fleet repo source sees the hives as heartbeats record them, a cold
// visibility cache leads to checks instead of a permanent skip, and a
// project listing larger than one hour's budget is walked to the end.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/lfxinsights"
)

// writeRawHiveMeta writes a hosted hive record as the hub stores it on disk,
// so the test decodes the real field names rather than a Go literal.
func writeRawHiveMeta(t *testing.T, id, raw string) {
	t.Helper()
	dir := filepath.Join(saasHivesDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLFXFleetFromHeartbeatShapedRecords builds the fleet the way production
// records it: hosted meta.json records carrying the spoke-reported explicit
// "github.com" host and bare repo names under the org (the heartbeat adopts
// them into meta), plus registry entries of hives known only from their
// heartbeats. On a cold visibility cache, one pass verifies the repos and
// derives their projects. The skip counts explain every hive and repo left
// out, and neither the report nor GitHub sees a repo it must not.
func TestLFXFleetFromHeartbeatShapedRecords(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	clearLFXEnv(t)
	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxTokenEnv, lfxTestToken)

	gh := newFakeGitHubAPI(t, map[string]string{
		"hivecommons/hive":    "public",
		"hivecommons/docs":    "public",
		"hivecommons/dibs":    "public",
		"KubeStellar/console": "public",
		"acme/secret-sauce":   "private",
		"selfhost/tool":       "public",
	})
	checker := newTestDibsChecker(gh.srv.URL) // cold: no verdicts

	// Hosted records, as meta.json stores them after the heartbeat adopted
	// the spoke's project config.
	writeRawHiveMeta(t, "hosted-hivecommons-hive-ab12", `{"id":"hosted-hivecommons-hive-ab12","owner":"octocat","project_name":"Hive","org":"hivecommons","github_host":"github.com","repos":["hive","docs","dibs"],"primary_repo":"hive","acmm_level":5,"status":"running","claim_delivered":true}`)
	writeRawHiveMeta(t, "hosted-kubestellar-console-cd34", `{"id":"hosted-kubestellar-console-cd34","owner":"octocat","org":"KubeStellar","github_host":"github.com","repos":["console"],"primary_repo":"KubeStellar/console","status":"running"}`)
	writeRawHiveMeta(t, "hosted-acme-secret-ef56", `{"id":"hosted-acme-secret-ef56","owner":"octocat","org":"acme","github_host":"github.com","repos":["secret-sauce"],"primary_repo":"secret-sauce","status":"running","is_public":true}`)
	writeRawHiveMeta(t, "hosted-corp-internal-gh78", `{"id":"hosted-corp-internal-gh78","owner":"octocat","org":"corp","github_host":"ghe.example.test","repos":["internal-tool"],"primary_repo":"internal-tool","status":"running"}`)
	writeRawHiveMeta(t, "hosted-available-slot-ij90", `{"id":"hosted-available-slot-ij90","owner":"","org":"available-slot-ij90","github_host":"github.com","repos":["placeholder"],"primary_repo":"placeholder","status":"available"}`)
	writeRawHiveMeta(t, "hosted-gitlab-kl12", `{"id":"hosted-gitlab-kl12","owner":"octocat","org":"glgroup","forge":"gitlab","repos":["glrepo"],"primary_repo":"glrepo","status":"running"}`)
	writeRawHiveMeta(t, "hosted-norepo-mn34", `{"id":"hosted-norepo-mn34","owner":"octocat","org":"emptyorg","github_host":"github.com","repos":[],"primary_repo":"","status":"running"}`)

	s := newHandlerHub()
	s.dibsPublic = checker
	// Registry entries as handleHeartbeat records them: the hosted hive's
	// own entry (its meta wins), a self-hosted hive reporting github.com, and
	// an old self-hosted spoke that reports no host.
	s.registry.Hives = []RegistryEntry{
		{ID: "hosted-hivecommons-hive-ab12", Org: "hivecommons", Repos: []string{"hive"}, PrimaryRepo: "hive", GitHubHost: "github.com"},
		{ID: "selfhosted-1", Org: "selfhost", Repos: []string{"tool"}, PrimaryRepo: "tool", GitHubHost: "github.com", ForgeKind: "github"},
		{ID: "selfhosted-old", Org: "oldspoke", Repos: []string{"maybe-ghe"}, PrimaryRepo: "maybe-ghe"},
		// A Forgejo spoke older than forge_kind: the github.com default
		// host and no kind. It must not count as GitHub.
		{ID: "selfhosted-forgejo", Org: "fjorg", Repos: []string{"fjrepo"}, PrimaryRepo: "fjrepo", GitHubHost: "github.com"},
	}
	f := &fakeLFXClient{listing: lfxListing(
		"hive-commons", "https://github.com/hivecommons/hive",
		"hive-commons", "https://github.com/hivecommons/docs",
		"kubestellar", "https://github.com/kubestellar/console",
		"selfhost-project", "https://github.com/selfhost/tool",
		"secret-project", "https://github.com/acme/secret-sauce",
	)}
	s.lfxInsights = fakeLFXAffiliator(f)

	s.refreshLFXProjects()

	rep := s.lfxProjectsStatus()
	if rep.FleetRepos != 5 {
		t.Fatalf("fleet_public_repos = %d, want 5 (hive, docs, dibs, console, selfhost/tool)", rep.FleetRepos)
	}
	want := lfxFleetSkips{
		Hives:            10,
		PrivateRepos:     1,
		GHEHives:         1,
		UnknownHostHives: 2,
		OtherForgeHives:  1,
		PlaceholderHives: 1,
		NoRepoHives:      1,
	}
	if rep.FleetSkipped != want {
		t.Fatalf("fleet_skipped = %+v, want %+v", rep.FleetSkipped, want)
	}
	cfg := lfxDerivationConfig(t)
	effective, _ := s.lfxInsights.effectiveProjects(cfg)
	if !reflect.DeepEqual(effective, []string{"hive-commons", "kubestellar", "selfhost-project"}) {
		t.Fatalf("effective = %v", effective)
	}

	// GitHub was asked only about repos of hives on github.com.
	for _, never := range []string{"corp/internal-tool", "oldspoke/maybe-ghe", "fjorg/fjrepo", "glgroup/glrepo", "available-slot-ij90/placeholder"} {
		if _, known := checker.verdict(never); known {
			t.Errorf("checked %s with GitHub", never)
		}
	}

	rec := httptest.NewRecorder()
	s.handleAdminLFXProjects(rec, httptest.NewRequest(http.MethodGet, "/api/saas/admin/lfx-insights-projects", nil))
	body := rec.Body.String()
	for _, leaked := range []string{"secret-sauce", "internal-tool", "maybe-ghe", "fjrepo", "glrepo", "available-slot", lfxTestToken} {
		if strings.Contains(body, leaked) {
			t.Errorf("admin report names %q:\n%s", leaked, body)
		}
	}
	if !strings.Contains(body, `"fleet_skipped":{"hives":10,"private_repos":1,"unverified_repos":0,"ghe_hives":1`) {
		t.Errorf("admin report lacks the skip counts:\n%s", body)
	}
}

// TestLFXColdVisibilityCacheVerifiedOverPasses: with a per-pass bound below
// the fleet size, each pass verifies more repos until all are known; none is
// skipped for good. The report counts the rest as unverified meanwhile.
func TestLFXColdVisibilityCacheVerifiedOverPasses(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	clearLFXEnv(t)
	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxTokenEnv, lfxTestToken)
	t.Setenv(lfxVerifyPerPassEnv, "2")

	visibility := map[string]string{}
	var listing []lfxinsights.ProjectRepositories
	for i := range 5 {
		repo := fmt.Sprintf("fleet/repo-%d", i)
		visibility[repo] = "public"
		mkDibsHive(t, SaaSHive{ID: fmt.Sprintf("h-%d", i), Owner: "octocat", Org: "fleet", PrimaryRepo: fmt.Sprintf("repo-%d", i), GitHubHost: "github.com"})
		listing = append(listing, lfxListing(fmt.Sprintf("proj-%d", i), "https://github.com/"+repo)...)
	}
	gh := newFakeGitHubAPI(t, visibility)
	s := newHandlerHub()
	s.dibsPublic = newTestDibsChecker(gh.srv.URL)
	s.lfxInsights = fakeLFXAffiliator(&fakeLFXClient{listing: listing})

	s.refreshLFXProjects()
	if got := gh.requests.Load(); got < 2 {
		t.Fatalf("first pass made %d GitHub checks, want at least the per-pass 2", got)
	}
	// Later passes finish the job (lazy checks may help, never hinder).
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.refreshLFXProjects()
		if rep := s.lfxProjectsStatus(); rep.FleetRepos == 5 {
			if rep.FleetSkipped.UnverifiedRepos != 0 || len(rep.Warnings) != 0 {
				t.Fatalf("all verified but report = %+v", rep)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fleet never fully verified: %+v", s.lfxProjectsStatus())
		}
	}
	effective, _ := s.lfxInsights.effectiveProjects(lfxDerivationConfig(t))
	if len(effective) != 5 {
		t.Fatalf("effective = %v, want all 5 projects", effective)
	}
}

// TestDibsVerifyUnknownBoundedAndRateLimited: verifyUnknown checks at most
// its bound, skips repos with a verdict, and stops after
// verifyUnknownMaxFailures transient failures in a row. A failed check is
// not a known verdict, is not retried inside its retry-after, and is retried
// after it, behind never-checked repos.
func TestDibsVerifyUnknownBoundedAndRateLimited(t *testing.T) {
	gh := newFakeGitHubAPI(t, map[string]string{"o/a": "public", "o/b": "private", "o/c": "public"})
	c := newTestDibsChecker(gh.srv.URL)
	clk := newLFXTestClock()
	c.now = clk.now
	c.verdicts["o/known"] = dibsPublicVerdict{public: true, expires: clk.now().Add(time.Hour)}

	if n := c.verifyUnknown(t.Context(), []string{"o/known", "o/a", "o/b", "o/c"}, 2); n != 2 || gh.requests.Load() != 2 {
		t.Fatalf("checked %d (%d requests), want 2", n, gh.requests.Load())
	}
	if pub, known := c.verdict("o/a"); !known || !pub {
		t.Fatalf("o/a = %v, %v", pub, known)
	}
	if pub, known := c.verdict("o/b"); !known || pub {
		t.Fatalf("o/b = %v, %v", pub, known)
	}

	gh.failAll.Store(true)
	before := gh.requests.Load()
	if n := c.verifyUnknown(t.Context(), []string{"o/c", "o/d", "o/e", "o/f", "o/g"}, 10); n != verifyUnknownMaxFailures ||
		gh.requests.Load() != before+verifyUnknownMaxFailures {
		t.Fatalf("a failing GitHub got %d checks, want %d then stop", gh.requests.Load()-before, verifyUnknownMaxFailures)
	}
	if _, known := c.verdict("o/c"); known {
		t.Fatal("a failed check reads as a known verdict")
	}
	if n := c.verifyUnknown(t.Context(), []string{"o/c"}, 10); n != 0 {
		t.Fatal("a failed check was retried inside its retry-after")
	}
	gh.failAll.Store(false)
	clk.advance(dibsPublicCheckErrTTL)
	if n := c.verifyUnknown(t.Context(), []string{"o/c"}, 10); n != 1 {
		t.Fatal("a failed check was not retried after its retry-after")
	}
	if pub, known := c.verdict("o/c"); !known || !pub {
		t.Fatalf("o/c after retry = %v, %v", pub, known)
	}
}

// TestLFXListingWalkCoversLargeListing: a listing several times one hour's
// page share is walked across passes. No rolling hour spends more than the
// share, a match found part way is derived at once, and the walk ends with
// the full map: a project on the last page is matched and nothing is
// truncated.
func TestLFXListingWalkCoversLargeListing(t *testing.T) {
	clearLFXEnv(t)
	clk := newLFXTestClock()
	const projects, pageSize = 25, 2 // 13 pages
	var listing []lfxinsights.ProjectRepositories
	for i := range projects {
		listing = append(listing, lfxListing(fmt.Sprintf("p%02d", i), fmt.Sprintf("https://github.com/o/r%02d", i))...)
	}
	f := &fakeLFXClient{listing: listing, listPageSize: pageSize}
	a := &lfxAffiliator{now: clk.now}
	cfg := lfxInsightsConfig{AutoProjects: true, ProjectMapTTL: lfxProjectMapTTLDefault, MaxProjects: lfxMaxProjectsDefault,
		HourlyLimit: 8, ListMaxPages: lfxListMaxPagesDefault}
	share := lfxListHourlyPages(cfg) // 4
	repos := []string{"o/r01", "o/r24"}

	var served []int // pages served by the end of each pass
	for pass := 0; pass < 60 && !lfxMapReady(a); pass++ {
		if err := a.refreshProjects(t.Context(), f, cfg, repos); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		served = append(served, f.pagesServed())
		if pass == 0 {
			if !a.derivationPending(cfg) {
				t.Fatal("derivation reported known before the walk finished")
			}
			if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"p01"}) {
				t.Fatalf("after the first chunk effective = %v, want the match found so far", got)
			}
		}
		clk.advance(lfxProjectsRefreshEvery)
	}
	// Six passes make an hour: no window of six passes read more than the share.
	const passesPerHour = int(time.Hour / lfxProjectsRefreshEvery)
	for i := range served {
		prev := 0
		if i >= passesPerHour {
			prev = served[i-passesPerHour]
		}
		if served[i]-prev > share {
			t.Fatalf("an hour ending at pass %d read %d pages, over the share %d", i, served[i]-prev, share)
		}
	}
	if got := f.pagesServed(); got != (projects+pageSize-1)/pageSize {
		t.Fatalf("pages served = %d, want each page once", got)
	}
	st := a.projectState()
	st.mu.Lock()
	pm := st.pmap
	walking := st.walk != nil
	st.mu.Unlock()
	if pm == nil || pm.truncated || pm.projects != projects || walking {
		t.Fatalf("map = %+v, walk in progress %v", pm, walking)
	}
	if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"p01", "p24"}) {
		t.Fatalf("effective = %v, want the last page's project too", got)
	}
}

// lfxMapReady reports whether a full listing has been read.
func lfxMapReady(a *lfxAffiliator) bool {
	st := a.projectState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.pmap != nil
}

// TestLFXListingWalkKeepsProgressOnError: a failed page keeps the pages read
// so far, and after the retry window the walk resumes from its cursor rather
// than starting over.
func TestLFXListingWalkKeepsProgressOnError(t *testing.T) {
	clearLFXEnv(t)
	clk := newLFXTestClock()
	var listing []lfxinsights.ProjectRepositories
	for i := range 6 {
		listing = append(listing, lfxListing(fmt.Sprintf("p%d", i), fmt.Sprintf("https://github.com/o/r%d", i))...)
	}
	f := &fakeLFXClient{listing: listing, listPageSize: 1}
	a := &lfxAffiliator{now: clk.now}
	cfg := lfxInsightsConfig{AutoProjects: true, ProjectMapTTL: lfxProjectMapTTLDefault, MaxProjects: lfxMaxProjectsDefault,
		HourlyLimit: 6, ListMaxPages: lfxListMaxPagesDefault} // 3 pages an hour
	_ = a.refreshProjects(t.Context(), f, cfg, nil)
	if f.pagesServed() != 3 {
		t.Fatalf("first chunk = %d pages, want 3", f.pagesServed())
	}
	f.mu.Lock()
	f.listErr = errors.New("upstream down")
	f.mu.Unlock()
	clk.advance(time.Hour)
	if err := a.refreshProjects(t.Context(), f, cfg, nil); err == nil {
		t.Fatal("a failed page reported no error")
	}
	st := a.projectState()
	st.mu.Lock()
	kept := st.walk != nil && st.walk.pages == 3 && st.walk.cursor == "3" && st.lastErr != ""
	st.mu.Unlock()
	if !kept {
		t.Fatal("the walk's progress was lost on a failed page")
	}
	f.mu.Lock()
	f.listErr = nil
	f.mu.Unlock()
	// Past the retry window, and past the hour the failed request counts in.
	clk.advance(time.Hour)
	if err := a.refreshProjects(t.Context(), f, cfg, []string{"o/r5"}); err != nil {
		t.Fatal(err)
	}
	if got := f.pagesServed(); got != 6 {
		t.Fatalf("pages served = %d, want 6 (resumed, not restarted)", got)
	}
	if got, _ := a.effectiveProjects(cfg); !reflect.DeepEqual(got, []string{"p5"}) {
		t.Fatalf("effective = %v", got)
	}
	if rep := (&HubServer{lfxInsights: a}).lfxProjectsStatus(); rep.Map.LastError != "" || rep.Map.Projects != 6 {
		t.Fatalf("after the walk: %+v", rep.Map)
	}
}

// TestLFXTruncatedListingWarns: a walk that hits the page bound is marked
// truncated, logged as a warning, and shown as one on the admin report, so
// it cannot stay truncated unnoticed.
func TestLFXTruncatedListingWarns(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	clearLFXEnv(t)
	t.Setenv(lfxEnabledEnv, "true")
	t.Setenv(lfxTokenEnv, lfxTestToken)
	t.Setenv(lfxListMaxPagesEnv, "3")
	var listing []lfxinsights.ProjectRepositories
	for i := range 10 {
		listing = append(listing, lfxListing(fmt.Sprintf("p%d", i), fmt.Sprintf("https://github.com/o/r%d", i))...)
	}
	f := &fakeLFXClient{listing: listing, listPageSize: 1}
	var logs bytes.Buffer
	s := newHandlerHub()
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))
	s.dibsPublic = newTestDibsChecker(newFakeGitHubAPI(t, nil).srv.URL)
	s.lfxInsights = fakeLFXAffiliator(f)

	s.refreshLFXProjects()
	if f.pagesServed() != 3 {
		t.Fatalf("pages served = %d, want the bound 3", f.pagesServed())
	}
	if !strings.Contains(logs.String(), "hit its page bound") || !strings.Contains(logs.String(), lfxListMaxPagesEnv) {
		t.Fatalf("truncation not logged:\n%s", logs.String())
	}
	rep := s.lfxProjectsStatus()
	if !rep.Map.Truncated || rep.Map.Pages != 3 || rep.Map.MaxPages != 3 {
		t.Fatalf("map = %+v", rep.Map)
	}
	raw, _ := json.Marshal(rep)
	if !strings.Contains(string(raw), "stopped at 3 pages") {
		t.Fatalf("report carries no truncation warning: %s", raw)
	}
}

// TestLFXFirstWalkWarnsWhileReading: until the first walk ends the report
// says the listing is still being read, with the pages so far.
func TestLFXFirstWalkWarnsWhileReading(t *testing.T) {
	clearLFXEnv(t)
	clk := newLFXTestClock()
	var listing []lfxinsights.ProjectRepositories
	for i := range 4 {
		listing = append(listing, lfxListing(fmt.Sprintf("p%d", i), fmt.Sprintf("https://github.com/o/r%d", i))...)
	}
	f := &fakeLFXClient{listing: listing, listPageSize: 1}
	a := &lfxAffiliator{now: clk.now}
	cfg := lfxInsightsConfig{AutoProjects: true, ProjectMapTTL: lfxProjectMapTTLDefault, MaxProjects: lfxMaxProjectsDefault, HourlyLimit: 2}
	_ = a.refreshProjects(t.Context(), f, cfg, nil)
	st := a.projectState()
	st.mu.Lock()
	warnings := lfxProjectsWarnings(cfg, st)
	st.mu.Unlock()
	if len(warnings) != 1 || !strings.Contains(warnings[0], "still being read (1 pages so far") {
		t.Fatalf("warnings = %v", warnings)
	}
	if lfxProjectsWarnings(lfxInsightsConfig{}, st) != nil {
		t.Fatal("warnings with the derivation off")
	}
}

// TestDibsVerifyUnknownFailingRepoDoesNotStarve: a repo GitHub always fails
// on is retried behind never-checked repos, so it cannot stop the others
// from being verified on every pass.
func TestDibsVerifyUnknownFailingRepoDoesNotStarve(t *testing.T) {
	var mu sync.Mutex
	asked := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimPrefix(r.URL.Path, "/repos/")
		mu.Lock()
		asked = append(asked, repo)
		mu.Unlock()
		if repo == "o/broken" {
			w.WriteHeader(http.StatusUnavailableForLegalReasons)
			return
		}
		fmt.Fprint(w, `{"private":false}`)
	}))
	defer srv.Close()
	c := newTestDibsChecker(srv.URL)
	clk := newLFXTestClock()
	c.now = clk.now

	_ = c.verifyUnknown(t.Context(), []string{"o/broken", "o/a"}, 1)
	clk.advance(dibsPublicCheckErrTTL)
	// o/broken is due a retry, o/b and o/c were never checked: they go first.
	if n := c.verifyUnknown(t.Context(), []string{"o/broken", "o/b", "o/c"}, 2); n != 2 {
		t.Fatalf("checked %d, want 2", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"o/broken", "o/b", "o/c"}; !reflect.DeepEqual(asked, want) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
}

// TestLFXListingWalkEndsWhenBoundLowered: lowering the page bound below a
// walk in progress ends the walk as truncated instead of stalling it.
func TestLFXListingWalkEndsWhenBoundLowered(t *testing.T) {
	clearLFXEnv(t)
	clk := newLFXTestClock()
	var listing []lfxinsights.ProjectRepositories
	for i := range 6 {
		listing = append(listing, lfxListing(fmt.Sprintf("p%d", i), fmt.Sprintf("https://github.com/o/r%d", i))...)
	}
	f := &fakeLFXClient{listing: listing, listPageSize: 1}
	a := &lfxAffiliator{now: clk.now}
	cfg := lfxInsightsConfig{AutoProjects: true, ProjectMapTTL: lfxProjectMapTTLDefault, MaxProjects: lfxMaxProjectsDefault,
		HourlyLimit: 6, ListMaxPages: lfxListMaxPagesDefault}
	_ = a.refreshProjects(t.Context(), f, cfg, nil)
	cfg.ListMaxPages = 2
	clk.advance(time.Hour)
	step, err := a.advanceListing(t.Context(), f, cfg)
	if err != nil || !step.completed || !step.truncated {
		t.Fatalf("step = %+v, err %v; want a truncated finish", step, err)
	}
	if f.pagesServed() != 3 {
		t.Fatalf("pages served = %d, want no read past the bound", f.pagesServed())
	}
}
