package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
)

func routeHive(id, org, charter string, repos ...string) RegistryEntry {
	h := RegistryEntry{
		ID:            id,
		Name:          id,
		Org:           org,
		Repos:         repos,
		GitHubHost:    "github.com",
		LastHeartbeat: time.Now().UTC().Format(time.RFC3339),
		CharterSpoke:  charter,
	}
	h.refreshEffectiveCharter()
	return h
}

func routeFor(t *testing.T, hives []RegistryEntry, req RouteRequest) RouteRecommendation {
	t.Helper()
	host, owner, repo, errMsg := normalizeRouteRequest(req)
	if errMsg != "" {
		t.Fatalf("normalize(%+v): %s", req, errMsg)
	}
	return computeRouteRecommendation(hives, req, host, owner, repo, time.Now().UTC())
}

func routeCandidate(rec RouteRecommendation, id string) *RouteCandidate {
	for i := range rec.Candidates {
		if rec.Candidates[i].HiveID == id {
			return &rec.Candidates[i]
		}
	}
	return nil
}

func TestNormalizeRouteRequest(t *testing.T) {
	cases := []struct {
		name              string
		req               RouteRequest
		host, owner, repo string
		wantErr           bool
	}{
		{name: "bare name with org", req: RouteRequest{Org: "tuna", Repo: "images"}, host: "github.com", owner: "tuna", repo: "tuna/images"},
		{name: "owner path", req: RouteRequest{Repo: "tuna/images"}, host: "github.com", owner: "tuna", repo: "tuna/images"},
		{name: "url carries host", req: RouteRequest{Repo: "https://github.ibm.com/acme/ui"}, host: "github.ibm.com", owner: "acme", repo: "acme/ui"},
		{name: "explicit host lower-cased", req: RouteRequest{GitHubHost: "GitHub.IBM.com", Repo: "acme/ui"}, host: "github.ibm.com", owner: "acme", repo: "acme/ui"},
		{name: "bare name without org", req: RouteRequest{Repo: "images"}, wantErr: true},
		{name: "org disagrees with owner", req: RouteRequest{Org: "other", Repo: "tuna/images"}, wantErr: true},
		{name: "url host disagrees", req: RouteRequest{GitHubHost: "github.com", Repo: "https://github.ibm.com/acme/ui"}, wantErr: true},
		{name: "bad characters", req: RouteRequest{Org: "tuna", Repo: "im ages"}, wantErr: true},
		{name: "too deep", req: RouteRequest{Repo: "a/b/c"}, wantErr: true},
		{name: "placeholder", req: RouteRequest{Org: "placeholder", Repo: "placeholder"}, wantErr: true},
		{name: "empty", req: RouteRequest{}, wantErr: true},
		{name: "bad host", req: RouteRequest{GitHubHost: "evil host/x", Repo: "a/b"}, wantErr: true},
		{name: "long description", req: RouteRequest{Repo: "a/b", Description: strings.Repeat("x", routeMaxDescriptionRunes+1)}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host, owner, repo, errMsg := normalizeRouteRequest(tc.req)
			if tc.wantErr {
				if errMsg == "" {
					t.Fatalf("want an error, got %q %q %q", host, owner, repo)
				}
				return
			}
			if errMsg != "" {
				t.Fatalf("unexpected error %q", errMsg)
			}
			if host != tc.host || owner != tc.owner || repo != tc.repo {
				t.Errorf("got (%q, %q, %q), want (%q, %q, %q)", host, owner, repo, tc.host, tc.owner, tc.repo)
			}
		})
	}
}

func TestRouteTokens(t *testing.T) {
	got := routeTokens("OS, images, installers, and packaging")
	for _, want := range []string{"image", "installer", "packaging"} {
		if !got[want] {
			t.Errorf("tokens %v missing %q", got, want)
		}
	}
	for _, drop := range []string{"os", "and"} {
		if got[drop] {
			t.Errorf("tokens %v kept %q (short word or stopword)", got, drop)
		}
	}
}

// The charter is what tells two otherwise-equal spokes apart.
func TestRouteRecommendsCharterMatch(t *testing.T) {
	hives := []RegistryEntry{
		routeHive("os-spoke", "tuna", "OS, images, installers, and packaging", "tuna/bootc"),
		routeHive("docs-spoke", "tuna", "Website and documentation", "tuna/website"),
	}
	rec := routeFor(t, hives, RouteRequest{Repo: "tuna/image-builder"})
	if rec.Status != routeStatusRecommended || rec.Recommended != "os-spoke" {
		t.Fatalf("status %q recommended %q, want os-spoke: %+v", rec.Status, rec.Recommended, rec)
	}
	if !rec.RecommendationOnly {
		t.Error("recommendation_only must be true")
	}
	os := routeCandidate(rec, "os-spoke")
	docs := routeCandidate(rec, "docs-spoke")
	if os == nil || docs == nil || os.Score <= docs.Score {
		t.Fatalf("os-spoke must outscore docs-spoke: %+v", rec.Candidates)
	}
	signals := map[string]bool{}
	for _, r := range os.Reasons {
		signals[r.Signal] = true
	}
	for _, s := range []string{routeSignalCharter, routeSignalOrgCoverage, routeSignalRepoOverlap, routeSignalHeadroom, routeSignalAppBudget, routeSignalFreshness} {
		if !signals[s] {
			t.Errorf("candidate reasons lack %q: %+v", s, os.Reasons)
		}
	}
	if rec.Candidates[0].HiveID != "os-spoke" {
		t.Errorf("candidates not ranked best-first: %+v", rec.Candidates)
	}
}

// Router-chosen overlap is a refusal; an explicit shared request is allowed
// and never re-recommends the spoke that already has the repo.
func TestRouteRefusesClaimedRepoUnlessShared(t *testing.T) {
	hives := []RegistryEntry{
		routeHive("os-spoke", "tuna", "OS images", "tuna/images"),
		routeHive("other", "tuna", "OS images and packaging", "tuna/packages"),
	}
	rec := routeFor(t, hives, RouteRequest{Org: "tuna", Repo: "Images"})
	if rec.Status != routeStatusRefused || rec.Recommended != "" {
		t.Fatalf("claimed repo: status %q recommended %q, want refused", rec.Status, rec.Recommended)
	}
	if len(rec.ClaimedBy) != 1 || rec.ClaimedBy[0].ID != "os-spoke" {
		t.Errorf("claimed_by = %+v", rec.ClaimedBy)
	}
	if len(rec.Candidates) != 0 {
		t.Errorf("a refusal ranks nobody: %+v", rec.Candidates)
	}

	rec = routeFor(t, hives, RouteRequest{Org: "tuna", Repo: "images", AllowShared: true})
	if rec.Status != routeStatusRecommended || rec.Recommended != "other" {
		t.Fatalf("shared: status %q recommended %q, want other", rec.Status, rec.Recommended)
	}
	if routeCandidate(rec, "os-spoke") != nil {
		t.Error("the spoke already managing the repo must not be a candidate")
	}
	if !strings.Contains(rec.Reason, "shared assignment") {
		t.Errorf("shared recommendation must say so: %q", rec.Reason)
	}
}

func TestRouteUnassignedWhenNoFitOrTie(t *testing.T) {
	// No charter or org signal anywhere: unassigned, not a guess.
	hives := []RegistryEntry{
		routeHive("a", "alpha", "Payments services", "alpha/pay"),
		routeHive("b", "beta", "", "beta/web"),
	}
	rec := routeFor(t, hives, RouteRequest{Repo: "gamma/kernel"})
	if rec.Status != routeStatusUnassigned || rec.Recommended != "" {
		t.Fatalf("no fit: status %q recommended %q", rec.Status, rec.Recommended)
	}
	if len(rec.Candidates) != 2 {
		t.Errorf("candidates still listed for the operator: %+v", rec.Candidates)
	}

	// Two spokes with identical fit: a tie is unassigned.
	hives = []RegistryEntry{
		routeHive("a", "tuna", "", "tuna/one"),
		routeHive("b", "tuna", "", "tuna/two"),
	}
	rec = routeFor(t, hives, RouteRequest{Repo: "tuna/three"})
	if rec.Status != routeStatusUnassigned {
		t.Fatalf("tie: status %q, want unassigned: %+v", rec.Status, rec)
	}
}

func TestRouteStaleSpokeIsNotEligible(t *testing.T) {
	stale := routeHive("stale", "tuna", "images", "tuna/one")
	stale.LastHeartbeat = time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	rec := routeFor(t, []RegistryEntry{stale}, RouteRequest{Repo: "tuna/images"})
	if rec.Status != routeStatusUnassigned {
		t.Fatalf("stale only spoke: status %q, want unassigned", rec.Status)
	}
	c := routeCandidate(rec, "stale")
	if c == nil || c.Eligible {
		t.Fatalf("stale spoke must be listed ineligible: %+v", rec.Candidates)
	}

	fresh := routeHive("fresh", "tuna", "", "tuna/two")
	rec = routeFor(t, []RegistryEntry{stale, fresh}, RouteRequest{Repo: "tuna/images"})
	if rec.Recommended != "fresh" {
		t.Errorf("a fresh spoke beats a better-fitting stale one: %+v", rec)
	}
	if rec.Candidates[0].HiveID != "fresh" {
		t.Errorf("eligible candidates sort first: %+v", rec.Candidates)
	}
}

func TestRouteCapacityPenalties(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	busy := routeHive("busy", "tuna", "", "tuna/one")
	busy.ProviderHeadroom = []spoke.FleetProviderHeadroom{{Provider: "anthropic", PoolKey: "/creds/busy", PoolSource: spoke.FleetPoolSourceCredential, Available: false, CapturedAt: now}}
	idle := routeHive("idle", "tuna", "", "tuna/two")
	idle.ProviderHeadroom = []spoke.FleetProviderHeadroom{{Provider: "anthropic", PoolKey: "/creds/idle", PoolSource: spoke.FleetPoolSourceCredential, Available: true, CapturedAt: now}}
	rec := routeFor(t, []RegistryEntry{busy, idle}, RouteRequest{Repo: "tuna/three"})
	if rec.Recommended != "idle" {
		t.Fatalf("exhausted headroom must lose to available headroom: %+v", rec)
	}
	b := routeCandidate(rec, "busy")
	if b == nil || b.Score >= routeCandidate(rec, "idle").Score {
		t.Fatalf("scores: %+v", rec.Candidates)
	}

	// App budget: an exhausted installation loses to an unreported one.
	drained := routeHive("drained", "tuna", "", "tuna/one")
	drained.GitHubAppBudget = &spoke.GitHubAppBudgetReport{AppID: 7, InstallationID: 70, Remaining: 0, Limit: 15000, CapturedAt: now}
	quiet := routeHive("quiet", "tuna", "", "tuna/two")
	rec = routeFor(t, []RegistryEntry{drained, quiet}, RouteRequest{Repo: "tuna/three"})
	if rec.Recommended != "quiet" {
		t.Fatalf("exhausted App budget must lose: %+v", rec)
	}
	found := false
	for _, r := range routeCandidate(rec, "drained").Reasons {
		if r.Signal == routeSignalAppBudget && r.Effect == routeWeightExhausted {
			found = true
		}
	}
	if !found {
		t.Errorf("drained spoke lacks the App-budget penalty: %+v", routeCandidate(rec, "drained").Reasons)
	}
}

func TestRouteExcludesOtherHostsAndPlaceholders(t *testing.T) {
	ghe := routeHive("ghe", "tuna", "images", "tuna/one")
	ghe.GitHubHost = "github.ibm.com"
	slot := routeHive("hosted-available-1", "available-1", "", "placeholder")
	slot.ProvStatus = statusAvailable
	pub := routeHive("pub", "tuna", "", "tuna/two")
	rec := routeFor(t, []RegistryEntry{ghe, slot, pub}, RouteRequest{Repo: "tuna/images"})
	var ids []string
	for _, c := range rec.Candidates {
		ids = append(ids, c.HiveID)
	}
	if !reflect.DeepEqual(ids, []string{"pub"}) {
		t.Errorf("candidates = %v, want only pub (other-host spoke and pool slot excluded)", ids)
	}
	// A claim on another host is not a claim on this one.
	other := routeHive("ghe2", "tuna", "", "tuna/images")
	other.GitHubHost = "github.ibm.com"
	rec = routeFor(t, []RegistryEntry{other, pub}, RouteRequest{Repo: "tuna/images"})
	if rec.Status == routeStatusRefused {
		t.Errorf("a same-named repo on another host must not refuse: %+v", rec)
	}
}

// The handler is admin-gated, validates its body, and changes nothing.
func TestRouteHandler(t *testing.T) {
	t.Setenv(hubAdminsEnv, "")
	origUsers := saasUsersDir
	saasUsersDir = filepath.Join(t.TempDir(), "users")
	t.Cleanup(func() { saasUsersDir = origUsers })
	srv := newHubServerForTest(t)
	mkUser(t, hubAdminUsername)
	mkUser(t, "somebody")

	srv.mu.Lock()
	srv.registry.Hives = append(srv.registry.Hives,
		routeHive("os-spoke", "tuna", "OS images and installers", "tuna/bootc"),
		routeHive("docs-spoke", "tuna", "Documentation", "tuna/website"),
	)
	srv.mu.Unlock()
	// What the router must never touch: each spoke's repo list and charter.
	repoState := func() string {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		var b strings.Builder
		for _, h := range srv.registry.Hives {
			b.WriteString(h.ID + "=" + strings.Join(h.Repos, ",") + "|" + h.Charter + ";")
		}
		return b.String()
	}
	before := repoState()

	post := func(user, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := reqWithUser(http.MethodPost, "/api/route", body, user)
		req.Header.Set("Origin", "http://localhost")
		rec := httptest.NewRecorder()
		serveWithSessionKey(srv, rec, req)
		return rec
	}

	rec := post(hubAdminUsername, `{"github_host":"github.com","org":"tuna","repo":"installer-iso"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var got RouteRecommendation
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Status != routeStatusRecommended || got.Recommended != "os-spoke" || got.Target.Repo != "tuna/installer-iso" {
		t.Errorf("response = %+v", got)
	}

	if after := repoState(); before != after {
		t.Error("POST /api/route mutated the registry; the router is recommendation-only")
	}

	if rec := post(hubAdminUsername, `{"repo":"images"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("bare repo without org: status %d, want 400", rec.Code)
	}
	if rec := post(hubAdminUsername, `not json`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad body: status %d, want 400", rec.Code)
	}
	if rec := post("somebody", `{"repo":"tuna/x"}`); rec.Code != http.StatusForbidden {
		t.Errorf("non-admin: status %d, want 403", rec.Code)
	}
}
