package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// openGateProbeServing is the probe stub every /open handler test uses unless
// it is exercising the gate itself: the spoke answers, so /open redirects.
func openGateProbeServing(context.Context, string) int { return http.StatusOK }

// countingProbe returns a probe stub answering status and a counter of how
// many times it was called, so a test can assert the probe never ran.
func countingProbe(status int) (func(context.Context, string) int, *int32) {
	var calls int32
	return func(context.Context, string) int {
		atomic.AddInt32(&calls, 1)
		return status
	}, &calls
}

const (
	gateTestHive    = "hosted-gate"
	gateTestBase    = "https://hosted-gate.hive.hivecommons.dev"
	gateTestTarget  = "v5.9.1-gatetest"
	gateTestViewer  = "gate-viewer"
	gateTestOutside = "gate-outsider"
)

// gateHub is a handler hub with one registered hive and a viewer who holds a
// read grant on it, plus an outsider who holds none.
func gateHub(t *testing.T, probe func(context.Context, string) int, entry RegistryEntry) *HubServer {
	t.Helper()
	s := newHandlerHub()
	s.openGateProbe = probe
	entry.ID = gateTestHive
	entry.DashboardURL = gateTestBase
	s.registry.Hives = []RegistryEntry{entry}
	if err := saveSaaSHive(&SaaSHive{ID: gateTestHive, Owner: "gate-owner"}); err != nil {
		t.Fatalf("saveSaaSHive: %v", err)
	}
	if err := saveSaaSUser(&SaaSUser{GitHubUsername: gateTestViewer, Hives: map[string]string{gateTestHive: saasRoleRead}}); err != nil {
		t.Fatalf("saveSaaSUser: %v", err)
	}
	mkUser(t, gateTestOutside)
	return s
}

func openAs(s *HubServer, user, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := setPathValue(reqWithUser(http.MethodGet, target, "", user), "id", gateTestHive)
	s.handleOpenHive(rec, req)
	return rec
}

func gateStatusAs(s *HubServer, user, id string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	var req *http.Request
	if user == "" {
		req = httptest.NewRequest(http.MethodGet, "/open-status", nil)
	} else {
		req = reqWithUser(http.MethodGet, "/open-status", "", user)
	}
	s.handleOpenGateStatus(rec, setPathValue(req, "id", id))
	return rec
}

// A serving spoke: /open goes straight through the SSO handoff, unchanged.
func TestOpenGateHealthySpokeRedirects(t *testing.T) {
	defer helperSetupTempDirs(t)()
	probe, calls := countingProbe(http.StatusOK)
	s := gateHub(t, probe, RegistryEntry{})
	rec := openAs(s, gateTestViewer, "/open")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("healthy open: status = %d, want 303 (body %q)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, gateTestBase+"/sso?token=") {
		t.Errorf("healthy open must hand off to the spoke's /sso, got %q", loc)
	}
	if atomic.LoadInt32(calls) != 1 {
		t.Errorf("probe calls = %d, want exactly 1", *calls)
	}
}

// Each status a router or ingress answers for a hive with no serving pod gets
// the hub's branded page, never a redirect into that error.
func TestOpenGateUnavailableSpokeGetsBrandedPage(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			defer helperSetupTempDirs(t)()
			probe, _ := countingProbe(status)
			s := gateHub(t, probe, RegistryEntry{})
			rec := openAs(s, gateTestViewer, "/open?from=email")
			// 200, not 503: the hub's own Ingress would swap a 5xx for the
			// generic error backend's page.
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Fatalf("a down spoke must not be redirected to, got Location %q", loc)
			}
			// html/template escapes "/" and "&" inside script strings; undo
			// just those so the assertions read as the browser sees them.
			body := strings.NewReplacer(`\/`, "/", `\u0026`, "&").Replace(rec.Body.String())
			for _, want := range []string{
				"Your hive is starting",
				"&#128029;",
				// The retry keeps the original query, and the escape hatch adds
				// only the bypass to it.
				`"/api/saas/hives/hosted-gate/open?from=email"`,
				`/api/saas/hives/hosted-gate/open?from=email&amp;open_anyway=1`,
				`"/api/saas/hives/hosted-gate/open-status"`,
				"Contact the operator",
				openGateDefaultSupportURL,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("gate page missing %q", want)
				}
			}
			if strings.Contains(body, "/sso?token=") {
				t.Error("the gate page must not embed an SSO token; the retry mints a fresh one through /open")
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

// Mid-upgrade, a spoke that is not serving gets the page naming the target
// version.
func TestOpenGateMidUpgradeShowsTargetVersion(t *testing.T) {
	defer helperSetupTempDirs(t)()
	probe, calls := countingProbe(http.StatusServiceUnavailable)
	s := gateHub(t, probe, RegistryEntry{Upgrading: true, UpgradeTarget: gateTestTarget, UpgradeStartedAt: time.Now().Add(-time.Minute)})
	rec := openAs(s, gateTestViewer, "/open")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 gate page", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Your hive is upgrading") {
		t.Error("mid-upgrade page does not say the hive is upgrading")
	}
	if !strings.Contains(body, "<code>"+gateTestTarget+"</code>") {
		t.Errorf("mid-upgrade page does not name the target version %q", gateTestTarget)
	}
	if atomic.LoadInt32(calls) != 1 {
		t.Errorf("probe calls = %d, want 1", *calls)
	}

	// The status endpoint reports the same state to an authorized poller.
	st := gateStatusAs(s, gateTestViewer, gateTestHive)
	var got openGateState
	if err := json.Unmarshal(st.Body.Bytes(), &got); err != nil || st.Code != http.StatusOK {
		t.Fatalf("status endpoint: code %d body %q err %v", st.Code, st.Body.String(), err)
	}
	if got.Ready || !got.Upgrading || got.TargetVersion != gateTestTarget {
		t.Errorf("status = %+v, want not ready, upgrading to %s", got, gateTestTarget)
	}
}

// The upgrade flag never gates on its own: an armed upgrade waits for the next
// heartbeat and a drain while the old pod keeps serving. A stale flag, or one
// with no start time, does not even change the wording.
func TestOpenGateUpgradeFlagOnlyChangesWording(t *testing.T) {
	t.Run("serving while upgrading", func(t *testing.T) {
		defer helperSetupTempDirs(t)()
		s := gateHub(t, openGateProbeServing, RegistryEntry{Upgrading: true, UpgradeTarget: gateTestTarget, UpgradeStartedAt: time.Now()})
		rec := openAs(s, gateTestViewer, "/open")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), gateTestBase+"/sso?token=") {
			t.Errorf("status = %d, Location = %q; a serving hive must be opened even mid-upgrade", rec.Code, rec.Header().Get("Location"))
		}
	})
	for name, entry := range map[string]RegistryEntry{
		"stale flag":         {Upgrading: true, UpgradeTarget: gateTestTarget, UpgradeStartedAt: time.Now().Add(-2 * staleUpgradeTimeout)},
		"flag without start": {Upgrading: true, UpgradeTarget: gateTestTarget},
	} {
		t.Run(name, func(t *testing.T) {
			defer helperSetupTempDirs(t)()
			s := gateHub(t, func(context.Context, string) int { return http.StatusServiceUnavailable }, entry)
			body := openAs(s, gateTestViewer, "/open").Body.String()
			if !strings.Contains(body, "Your hive is starting") || strings.Contains(body, gateTestTarget) {
				t.Error("a stale or start-less upgrade flag must not be reported as an upgrade in flight")
			}
		})
	}
}

// A user without access to the hive learns nothing about it: /open answers the
// same 403 as before the gate existed, the probe never runs, and the status
// endpoint answers identically for this hive and for one that does not exist.
func TestOpenGateUnauthorizedLeaksNothing(t *testing.T) {
	defer helperSetupTempDirs(t)()
	probe, calls := countingProbe(http.StatusServiceUnavailable)
	s := gateHub(t, probe, RegistryEntry{Upgrading: true, UpgradeTarget: gateTestTarget, UpgradeStartedAt: time.Now()})

	rec := openAs(s, gateTestOutside, "/open")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("outsider open: status = %d, want 403", rec.Code)
	}
	if strings.Contains(rec.Body.String(), gateTestTarget) || strings.Contains(rec.Body.String(), "upgrading") {
		t.Errorf("outsider open leaked upgrade state: %q", rec.Body.String())
	}

	known := gateStatusAs(s, gateTestOutside, gateTestHive)
	missing := gateStatusAs(s, gateTestOutside, "hosted-does-not-exist")
	if known.Code != http.StatusForbidden || missing.Code != http.StatusForbidden {
		t.Fatalf("outsider status codes = %d / %d, want 403 / 403", known.Code, missing.Code)
	}
	if known.Body.String() != missing.Body.String() {
		t.Errorf("outsider can tell a real hive from a missing one: %q vs %q", known.Body.String(), missing.Body.String())
	}
	if strings.Contains(known.Body.String(), gateTestTarget) {
		t.Errorf("outsider status leaked the target version: %q", known.Body.String())
	}

	anon := gateStatusAs(s, "", gateTestHive)
	if anon.Code != http.StatusUnauthorized || strings.Contains(anon.Body.String(), gateTestTarget) {
		t.Errorf("anonymous status: code %d body %q, want a bare 401", anon.Code, anon.Body.String())
	}
	if atomic.LoadInt32(calls) != 0 {
		t.Errorf("probe ran %d times for unauthorized callers, want 0", *calls)
	}
}

// The gate only ever delays a navigation; it must not lock anyone out of a
// working hive.
func TestOpenGateFailsOpen(t *testing.T) {
	cases := []struct {
		name   string
		status int
		entry  RegistryEntry
		target string
	}{
		// A spoke the hub cannot reach (heartbeat-only clusters are firewalled
		// from it) is not evidence the spoke is down.
		{name: "probe could not complete", status: 0, target: "/open"},
		// Anything other than 502/503/504 is something answering.
		{name: "spoke answered 404", status: http.StatusNotFound, target: "/open"},
		{name: "spoke answered 500", status: http.StatusInternalServerError, target: "/open"},
		// The page's escape hatch.
		{name: "open anyway", status: http.StatusServiceUnavailable, target: "/open?" + openGateBypassParam + "=1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer helperSetupTempDirs(t)()
			probe, _ := countingProbe(tc.status)
			s := gateHub(t, probe, tc.entry)
			rec := openAs(s, gateTestViewer, tc.target)
			if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), gateTestBase+"/sso?token=") {
				t.Errorf("status = %d, Location = %q; want the SSO redirect", rec.Code, rec.Header().Get("Location"))
			}
		})
	}
}

// The status endpoint flips to ready when the spoke answers again, which is
// what lets the page continue on its own.
func TestOpenGateStatusTracksProbe(t *testing.T) {
	defer helperSetupTempDirs(t)()
	var status int32 = http.StatusServiceUnavailable
	s := gateHub(t, func(context.Context, string) int { return int(atomic.LoadInt32(&status)) }, RegistryEntry{})
	read := func() openGateState {
		t.Helper()
		rec := gateStatusAs(s, gateTestViewer, gateTestHive)
		var st openGateState
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("status endpoint: code %d body %q err %v", rec.Code, rec.Body.String(), err)
		}
		return st
	}
	if st := read(); st.Ready || st.Upgrading {
		t.Errorf("down spoke: %+v, want not ready and not upgrading", st)
	}
	atomic.StoreInt32(&status, http.StatusOK)
	if st := read(); !st.Ready {
		t.Errorf("serving spoke: %+v, want ready", st)
	}
}

// html/template escapes registry-sourced text, so a hostile version string
// cannot inject markup into the hub's origin.
func TestOpenGatePageEscapesTargetVersion(t *testing.T) {
	defer helperSetupTempDirs(t)()
	s := gateHub(t, func(context.Context, string) int { return http.StatusServiceUnavailable },
		RegistryEntry{Upgrading: true, UpgradeTarget: `<script>alert(1)</script>`, UpgradeStartedAt: time.Now()})
	rec := openAs(s, gateTestViewer, "/open")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want the 200 gate page", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>alert(1)") {
		t.Fatal("target version rendered unescaped")
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("escaped target version not found on the page")
	}
}

// The support link is configurable and defaults to the project tracker.
func TestOpenGateSupportURLFromEnv(t *testing.T) {
	defer helperSetupTempDirs(t)()
	t.Setenv(openGateSupportURLEnv, "https://support.example.test/hive")
	s := gateHub(t, func(context.Context, string) int { return http.StatusServiceUnavailable }, RegistryEntry{})
	body := openAs(s, gateTestViewer, "/open").Body.String()
	if !strings.Contains(body, `href="https://support.example.test/hive"`) {
		t.Error("gate page ignores " + openGateSupportURLEnv)
	}
}

// probeSpokeServing asks the unauthenticated, pre-auth path and reports the
// status as answered, without following a redirect away from the spoke.
func TestProbeSpokeServing(t *testing.T) {
	// httptest listens on loopback, which the SSRF guard refuses; this test
	// is about the probe's request and answer handling, so use a plain one.
	saved := openGateTransport
	openGateTransport = &http.Transport{}
	t.Cleanup(func() { openGateTransport = saved })

	var gotPath atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath.Store(r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	if got := probeSpokeServing(context.Background(), srv.URL); got != http.StatusServiceUnavailable {
		t.Errorf("probe status = %d, want 503", got)
	}
	if p, _ := gotPath.Load().(string); p != openGateProbePath {
		t.Errorf("probe path = %q, want %q", p, openGateProbePath)
	}
	// A redirect is reported as such, not followed.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.invalid/", http.StatusFound)
	}))
	defer redirectSrv.Close()
	if got := probeSpokeServing(context.Background(), redirectSrv.URL); got != http.StatusFound {
		t.Errorf("redirect probe status = %d, want 302 (not followed)", got)
	}
	// An unreachable spoke reports 0.
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	if got := probeSpokeServing(context.Background(), deadURL); got != 0 {
		t.Errorf("unreachable probe status = %d, want 0", got)
	}
	if got := probeSpokeServing(context.Background(), "://bad url"); got != 0 {
		t.Errorf("malformed base probe status = %d, want 0", got)
	}
}

// ingressAnnotations returns the annotations of the rendered Ingress named
// name, or nil when the manifest has no such Ingress.
func ingressAnnotations(t *testing.T, manifest, name string) map[string]string {
	t.Helper()
	for _, block := range docBlocks(manifest) {
		if !strings.Contains(block, "kind: Ingress") || !strings.Contains(block, "\n  name: "+name+"\n") {
			continue
		}
		out := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			trimmed := strings.TrimSpace(line)
			if !strings.HasPrefix(trimmed, "nginx.ingress.kubernetes.io/") {
				continue
			}
			key, value, ok := strings.Cut(trimmed, ": ")
			if !ok {
				continue
			}
			out[key] = strings.Trim(value, `"`)
		}
		return out
	}
	return nil
}

// The rendered hosted-hive Ingresses intercept exactly what each one should
// (#20912): the page Ingress hands 502/503/504 to the branded starting page,
// the JSON Ingresses keep their narrower lists so a spoke's own 504 JSON body
// reaches the client, and the terminal intercepts nothing.
func TestHostedIngressErrorInterception(t *testing.T) {
	manifest := renderManifestForTest(t, true)
	cases := []struct {
		ingress string
		errors  string // "" means no interception at all
	}{
		{ingress: "hive", errors: "502,503,504"},
		{ingress: "hive-api-xhr", errors: "401,502,503"},
		{ingress: "hive-contribute", errors: contributeIngressCustomHTTPErrors},
		{ingress: "hive-widget", errors: "502,503"},
		{ingress: "hive-terminal", errors: ""},
	}
	for _, tc := range cases {
		t.Run(tc.ingress, func(t *testing.T) {
			ann := ingressAnnotations(t, manifest, tc.ingress)
			if ann == nil {
				t.Fatalf("rendered manifest has no Ingress named %s", tc.ingress)
			}
			if got := ann[ingressCustomHTTPErrorsAnnotation]; got != tc.errors {
				t.Errorf("custom-http-errors = %q, want %q", got, tc.errors)
			}
			wantBackend := ""
			if tc.errors != "" {
				wantBackend = contributeIngressDefaultBackend
			}
			if got := ann[ingressDefaultBackendAnnotation]; got != wantBackend {
				t.Errorf("default-backend = %q, want %q", got, wantBackend)
			}
		})
	}
	// No hive Ingress may intercept 500 or any 4xx other than the XHR 401:
	// those are real answers from a running hive.
	for _, name := range []string{"hive", "hive-api-xhr", "hive-contribute", "hive-widget", "hive-terminal", "hive-api"} {
		ann := ingressAnnotations(t, manifest, name)
		for _, code := range strings.Split(ann[ingressCustomHTTPErrorsAnnotation], ",") {
			switch code {
			case "", "502", "503", "504":
			case "401":
				if name != "hive-api-xhr" {
					t.Errorf("%s intercepts 401", name)
				}
			default:
				t.Errorf("%s intercepts %s, a real application answer", name, code)
			}
		}
	}
	// OpenShift renders Routes, not Ingresses; the router is left alone.
	if strings.Contains(renderManifestForTest(t, false), "custom-http-errors") {
		t.Error("the OpenShift manifest carries nginx error interception")
	}
}

// The probe goes through the SSRF guard: a spoke-reported URL on a private
// address is never fetched, and that reads as "could not ask" (fail open).
func TestProbeSpokeServingRefusesPrivateAddress(t *testing.T) {
	if _, replaced := replacedDefaultTransport(); replaced {
		t.Skip("http.DefaultTransport replaced; the pinned transport is not in use")
	}
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	if got := probeSpokeServing(context.Background(), srv.URL); got != 0 {
		t.Errorf("probe of a loopback URL = %d, want 0 (refused)", got)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Errorf("loopback server was reached %d times", n)
	}
}

// Probe answers are reused briefly, and an unreachable spoke is remembered
// longer, so polling tabs and repeated clicks do not each cost a probe.
func TestOpenGateProbeCache(t *testing.T) {
	var c openGateProbeCache
	probe, calls := countingProbe(http.StatusServiceUnavailable)
	for i := 0; i < 3; i++ {
		if got := c.probe(context.Background(), "https://a.example", probe); got != http.StatusServiceUnavailable {
			t.Fatalf("cached probe = %d, want 503", got)
		}
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Errorf("probe ran %d times within the TTL, want 1", n)
	}
	// Another base is its own entry.
	c.probe(context.Background(), "https://b.example", probe)
	if n := atomic.LoadInt32(calls); n != 2 {
		t.Errorf("probe ran %d times for two bases, want 2", n)
	}
	// An unreachable answer is kept for the longer window, a normal one is not.
	unreachable, _ := countingProbe(0)
	c.probe(context.Background(), "https://c.example", unreachable)
	c.mu.Lock()
	unreachableLeft := time.Until(c.entries["https://c.example"].expires)
	normalLeft := time.Until(c.entries["https://a.example"].expires)
	c.mu.Unlock()
	if unreachableLeft <= openGateResultTTL || unreachableLeft > openGateUnreachableTTL {
		t.Errorf("unreachable entry expires in %v, want within (%v, %v]", unreachableLeft, openGateResultTTL, openGateUnreachableTTL)
	}
	if normalLeft > openGateResultTTL {
		t.Errorf("normal entry expires in %v, want <= %v", normalLeft, openGateResultTTL)
	}
	// An expired entry is probed again.
	c.mu.Lock()
	c.entries["https://a.example"] = openGateProbeEntry{status: http.StatusOK, expires: time.Now().Add(-time.Second)}
	c.mu.Unlock()
	if got := c.probe(context.Background(), "https://a.example", probe); got != http.StatusServiceUnavailable {
		t.Errorf("expired entry served %d, want a fresh probe (503)", got)
	}
}

// Only "nothing is serving" answers gate; real answers from a hive never do.
func TestSpokeUnavailableStatus(t *testing.T) {
	for _, status := range []int{502, 503, 504, 520, 521, 522, 523, 524} {
		if !spokeUnavailableStatus(status) {
			t.Errorf("%d must read as not serving", status)
		}
	}
	for _, status := range []int{0, 200, 302, 401, 403, 404, 429, 500, 501, 505, 519, 525} {
		if spokeUnavailableStatus(status) {
			t.Errorf("%d must read as serving (or unknown)", status)
		}
	}
}
